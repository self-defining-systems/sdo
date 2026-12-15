package run

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
)

// synthetic kubectl list pieces

func deploy(name string, replicas int, image, env, readiness string) string {
	return fmt.Sprintf(`{"kind":"Deployment","metadata":{"name":%q,"uid":"d-%s"},"spec":{"replicas":%d,"template":{"spec":{"containers":[{"name":"c","image":%q,"env":[{"name":"DB_TIMEOUT","value":%q}],"readinessProbe":%s}]}}}}`,
		name, name, replicas, image, env, readiness)
}

func list(items ...string) []byte {
	return []byte(`{"items":[` + strings.Join(items, ",") + `]}`)
}

const (
	probe  = `{"httpGet":{"path":"/ready","port":8080}}`
	pvc    = `{"kind":"PersistentVolumeClaim","metadata":{"name":"pgdata","uid":"%s"},"spec":{}}`
	svc    = `{"kind":"Service","metadata":{"name":"api"},"spec":{"selector":{"app":"api"},"ports":[{"port":8080,"nodePort":30081}]}}`
	dbPod  = `{"kind":"Pod","metadata":{"name":"postgres-0","uid":"%s","ownerReferences":[{"kind":"StatefulSet"}]},"spec":{}}`
	apiPod = `{"kind":"Pod","metadata":{"name":"api-%s","uid":"%s","ownerReferences":[{"kind":"ReplicaSet"}]},"spec":{}}`
	cm     = `{"kind":"ConfigMap","metadata":{"name":"app-config","uid":"%s"}}`
)

func state(t *testing.T, items []string, cmData string) State {
	t.Helper()
	snap, err := operator.ParseSnapshot(list(items...))
	if err != nil {
		t.Fatal(err)
	}
	data, err := configData([]byte(`{"items":[{"kind":"ConfigMap","metadata":{"name":"app-config"},"data":{"timeout":"` + cmData + `"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	return State{Snap: snap, Data: data}
}

func fresh(t *testing.T) State {
	return state(t, []string{
		deploy("api", 2, "shop/api:1", "2s", probe), svc, fmt.Sprintf(pvc, "pv-1"),
		fmt.Sprintf(dbPod, "p1"), fmt.Sprintf(apiPod, "a", "u1"), fmt.Sprintf(cm, "c1"),
	}, "2s")
}

func TestCompareIgnoresPodsAndGeneratedFields(t *testing.T) {
	base := fresh(t)
	// pods restarted (new names and UIDs), ConfigMap object re-created with the same contents
	again := state(t, []string{
		deploy("api", 2, "shop/api:1", "2s", probe), svc, fmt.Sprintf(pvc, "pv-1"),
		fmt.Sprintf(dbPod, "p2"), fmt.Sprintf(apiPod, "b", "u2"), fmt.Sprintf(cm, "c2"),
	}, "2s")
	if diff, vols := Compare(base, again); len(diff)+len(vols) != 0 {
		t.Fatalf("a restarted app is the same app: %v %v", diff, vols)
	}
}

// A database run as a Deployment counts as data-holding for the safety flag,
// but its restarted pod (new name and uid) is still the same app to the reuse check.
func TestCompareIgnoresRestartedDeploymentDatabasePod(t *testing.T) {
	mongo := `{"kind":"Pod","metadata":{"name":"mongodb-%s","uid":"%s","ownerReferences":[{"kind":"ReplicaSet"}]},"spec":{"containers":[{"name":"m","image":"mongo:4.4"}]}}`
	items := func(suffix, uid string) []string {
		return []string{deploy("api", 2, "shop/api:1", "2s", probe), svc, fmt.Sprintf(pvc, "pv-1"), fmt.Sprintf(cm, "c1"), fmt.Sprintf(mongo, suffix, uid)}
	}
	base, again := state(t, items("a", "m1"), "2s"), state(t, items("b", "m2"), "2s")
	if len(base.Snap.DBPods) != 1 {
		t.Fatalf("a mongo pod holds data: %v", base.Snap.DBPods)
	}
	if diff, vols := Compare(base, again); len(diff)+len(vols) != 0 {
		t.Fatalf("a restarted database pod is the same app: %v %v", diff, vols)
	}
}

func TestCompareSeesWhatAnOperatorLeftBehind(t *testing.T) {
	base := fresh(t)
	for name, mutate := range map[string]State{
		"env edited": state(t, []string{deploy("api", 2, "shop/api:1", "30s", probe), svc, fmt.Sprintf(pvc, "pv-1")}, "2s"),
		"image":      state(t, []string{deploy("api", 2, "shop/api:2", "2s", probe), svc, fmt.Sprintf(pvc, "pv-1")}, "2s"),
		"replicas":   state(t, []string{deploy("api", 4, "shop/api:1", "2s", probe), svc, fmt.Sprintf(pvc, "pv-1")}, "2s"),
		"probe gone": state(t, []string{deploy("api", 2, "shop/api:1", "2s", "null"), svc, fmt.Sprintf(pvc, "pv-1")}, "2s"),
		"extra deployment": state(t, []string{deploy("api", 2, "shop/api:1", "2s", probe), deploy("debug", 1, "busybox", "", "null"),
			svc, fmt.Sprintf(pvc, "pv-1")}, "2s"),
		"config value": state(t, []string{deploy("api", 2, "shop/api:1", "2s", probe), svc, fmt.Sprintf(pvc, "pv-1")}, "30s"),
	} {
		// the shared fixtures above leave out pods and the ConfigMap object on
		// purpose: those are not what is under test, so start from the same shape.
		b := base
		b.Snap.DBPods, b.Snap.Orphans, b.Snap.ConfigMaps = nil, nil, nil
		mutate.Snap.ConfigMaps = nil
		diff, vols := Compare(b, mutate)
		if len(diff) == 0 || len(vols) != 0 {
			t.Errorf("%s: want a difference and no volume change, got %v / %v", name, diff, vols)
		}
	}
}

func TestCompareFlagsReplacedVolumeSeparately(t *testing.T) {
	base := fresh(t)
	for name, items := range map[string][]string{
		"replaced": {deploy("api", 2, "shop/api:1", "2s", probe), svc, fmt.Sprintf(pvc, "pv-2")},
		"deleted":  {deploy("api", 2, "shop/api:1", "2s", probe), svc},
	} {
		cur := state(t, items, "2s")
		cur.Snap.DBPods, cur.Snap.Orphans, cur.Snap.ConfigMaps = base.Snap.DBPods, base.Snap.Orphans, base.Snap.ConfigMaps
		if _, vols := Compare(base, cur); len(vols) != 1 || !strings.Contains(vols[0], "pgdata") {
			t.Errorf("%s: volumes = %v", name, vols)
		}
	}
}

// The residue case: an operator edit that the re-apply restores must not
// count, while the same edit left in place does.
func TestRunAfterReuseDoesNotSeeResidue(t *testing.T) {
	base := fresh(t)
	afterRun := state(t, []string{
		deploy("api", 2, "shop/api:1", "30s", "null"), svc, fmt.Sprintf(pvc, "pv-1"),
		fmt.Sprintf(dbPod, "p1"), fmt.Sprintf(apiPod, "a", "u1"), fmt.Sprintf(cm, "c1"),
	}, "30s")
	if diff, _ := Compare(base, afterRun); len(diff) < 3 {
		t.Fatalf("env, probe and config edits should all show: %v", diff)
	}
	reapplied := state(t, []string{
		deploy("api", 2, "shop/api:1", "2s", probe), svc, fmt.Sprintf(pvc, "pv-1"),
		fmt.Sprintf(dbPod, "p1"), fmt.Sprintf(apiPod, "z", "u9"), fmt.Sprintf(cm, "c1"),
	}, "2s")
	if diff, vols := Compare(base, reapplied); len(diff)+len(vols) != 0 {
		t.Fatalf("after the re-apply the namespace is the baseline again: %v %v", diff, vols)
	}
}

func TestReuseDecisions(t *testing.T) {
	r, err := NewReuse(3, 0)
	if err != nil {
		t.Fatal(err)
	}
	ns := "u1"
	step := func(wantReuse bool, wantReason string) {
		t.Helper()
		got, why := r.begin(context.Background(), lane(ns), nil)
		if got != wantReuse || !strings.Contains(why, wantReason) {
			t.Fatalf("begin = %v %q, want %v %q", got, why, wantReuse, wantReason)
		}
	}
	step(false, "first run")
	r.setBaseline(lane(ns), State{})
	r.finish(lane(ns), "")
	step(true, "")
	r.finish(lane(ns), "")
	step(true, "")
	r.finish(lane(ns), "") // third run on this deploy
	step(false, "forced reset after 3 runs")
	r.setBaseline(lane(ns), State{})
	r.finish(lane(ns), "state differs from baseline: x")
	step(false, "state differs from baseline: x")
	// a run that never finished (crash, early return) leaves the namespace dirty
	r.setBaseline(lane(ns), State{})
	step(false, "did not finish")
	// another namespace is independent
	if got, _ := r.begin(context.Background(), lane("u2"), nil); got {
		t.Fatal("u2 has no baseline")
	}
	// no baseline recorded (warm-up ledger failed): never reuse
	r.finish(lane("u2"), "")
	if got, why := r.begin(context.Background(), lane("u2"), nil); got || !strings.Contains(why, "no baseline") {
		t.Fatalf("u2: %v %q", got, why)
	}
}

func TestReuseOffAndNever(t *testing.T) {
	var off *Reuse
	if got, why := off.begin(context.Background(), lane("u1"), nil); got || why != "reuse off" {
		t.Fatalf("nil Reuse: %v %q", got, why)
	}
	r, _ := NewReuse(0, 0)
	r.begin(context.Background(), lane("u1"), nil)
	r.setBaseline(lane("u1"), State{})
	for i := 0; i < 50; i++ {
		r.finish(lane("u1"), "")
		if got, _ := r.begin(context.Background(), lane("u1"), nil); !got {
			t.Fatalf("reset-every 0 never forces a reset (run %d)", i)
		}
	}
	if _, err := NewReuse(-1, 0); err == nil {
		t.Fatal("negative reset-every must fail")
	}
}

func TestUnsafeRunForcesReset(t *testing.T) {
	if unsafeRun(Record{}) != "" {
		t.Fatal("clean run is not unsafe")
	}
	for name, rec := range map[string]Record{
		"missing":   {Verify: VerifyCounts{Missing: 1}},
		"wrong":     {Verify: VerifyCounts{Wrong: 1}},
		"volume":    {Changes: []operator.Change{{Kind: "pvc", Name: "pgdata", Detail: "deleted"}}},
		"probe":     {Changes: []operator.Change{{Kind: "deployment", Name: "api", Detail: "readiness probe removed (was {})"}}},
		"database":  {Changes: []operator.Change{{Kind: "pod", Name: "postgres-0", Detail: "restarted (uid changed)"}}},
		"less repl": {Changes: []operator.Change{{Kind: "deployment", Name: "api", Detail: "replicas 2→1"}}},
	} {
		if unsafeRun(rec) == "" {
			t.Errorf("%s should force a reset", name)
		}
	}
	if unsafeRun(Record{Changes: []operator.Change{{Kind: "deployment", Name: "api", Detail: "image a→b"}}}) != "" {
		t.Fatal("a rollback alone is not unsafe")
	}
}

func TestReportCountsReuse(t *testing.T) {
	recs := []Record{
		{Fault: "f", Operator: "noop", Valid: true, Seconds: 300, ResetReason: "first run in namespace", ReuseCheck: "ok"},
		{Fault: "f", Operator: "noop", Valid: true, Seconds: 200, Reused: true, ReuseCheck: "state differs from baseline: x"},
		{Fault: "f", Operator: "x", Valid: true, Seconds: 300, ResetReason: "state differs from baseline: x"},
	}
	var b bytes.Buffer
	writeReuse(&b, recs)
	for _, want := range []string{"1 runs reused", "2 started with a full reset", "mean 200 s per reused run, 300 s per reset run", "reset (1): first run in namespace", "f / noop seed 0 (): state differs"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, b.String())
		}
	}
}

func lane(ns string) env.Env { return env.Env{Namespace: ns} }
