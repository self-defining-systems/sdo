package run

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// nsList builds a `kubectl get -o json` list from items.
func nsList(items ...string) []byte {
	return []byte(`{"items":[` + strings.Join(items, ",") + `]}`)
}

func deployItem(name, image string) string {
	return fmt.Sprintf(`{"kind":"Deployment","metadata":{"name":%q,"uid":"u-%s"},"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"c","image":%q}]}}}}`, name, name, image)
}

func podItem(name, uid, rs, hash string, terminating bool) string {
	del := ""
	if terminating {
		del = `,"deletionTimestamp":"2026-11-10T10:00:00Z"`
	}
	return fmt.Sprintf(`{"kind":"Pod","metadata":{"name":%q,"uid":%q,"labels":{"pod-template-hash":%q},"ownerReferences":[{"kind":"ReplicaSet","name":%q}]%s}}`, name, uid, hash, rs, del)
}

func TestObserverDiffsReadsIntoMutations(t *testing.T) {
	t0 := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	a, err := parsePoll(nsList(deployItem("api", "img:1"), podItem("api-5f-a", "p1", "api-5f", "5f", false),
		`{"kind":"ConfigMap","metadata":{"name":"cfg","uid":"c1"},"data":{"k":"v"}}`,
		`{"kind":"Secret","type":"helm.sh/release.v1","metadata":{"name":"sh.helm.release.v1.app.v1","uid":"h1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a["secret/sh.helm.release.v1.app.v1"]; ok {
		t.Error("Helm release secrets are not app state")
	}
	if a["pod/api-5f-a"].Target != "deployment/api" {
		t.Fatalf("a ReplicaSet's pod belongs to its Deployment: %+v", a["pod/api-5f-a"])
	}
	b, _ := parsePoll(nsList(deployItem("api", "img:2"), podItem("api-5f-a", "p1", "api-5f", "5f", true), podItem("api-6c-b", "p2", "api-6c", "6c", false),
		`{"kind":"ConfigMap","metadata":{"name":"dbg","uid":"c2"},"data":{}}`))
	muts := diffPoll(a, b, t0)
	got := map[string]string{}
	for _, m := range muts {
		got[m.Object] = m.Op + " " + m.Target
	}
	want := map[string]string{
		"deployment/api": "changed deployment/api",
		"pod/api-6c-b":   "pod-started deployment/api",
		"configmap/cfg":  "deleted configmap/cfg",
		"configmap/dbg":  "created configmap/dbg",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("mutations %v, want %v", got, want)
	}
	// A pod that ends is not a change.
	c, _ := parsePoll(nsList(deployItem("api", "img:2"), podItem("api-6c-b", "p2", "api-6c", "6c", false)))
	for _, m := range diffPoll(b, c, t0) {
		if m.Op == MutPodStarted || strings.HasPrefix(m.Object, "pod/") {
			t.Fatalf("a pod going away is not a change: %+v", m)
		}
	}
}

func TestObserverRecordsFailedReads(t *testing.T) {
	n := 0
	e := env.Env{Namespace: "ns"}.WithRunner(func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		n++
		switch n {
		case 1:
			return nsList(deployItem("api", "img:1")), nil
		case 2:
			return []byte("boom"), fmt.Errorf("connection refused")
		}
		return nsList(deployItem("api", "img:2")), nil
	})
	o := &observer{e: e}
	for i := 0; i < 3; i++ {
		o.poll(context.Background())
	}
	r := o.result()
	if r.Polls != 3 || r.Failed != 1 || !r.OK() || len(r.Mutations) != 1 || r.Mutations[0].Op != MutChanged {
		t.Fatalf("observed %+v", r)
	}
	if (&Observed{Polls: 2, Failed: 1}).OK() || (*Observed)(nil).OK() {
		t.Error("fewer than two good reads is not an observation")
	}
}

var t0 = time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)

func sec(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

func mut(s int, object, op, target, from, to string) Mutation {
	return Mutation{At: sec(s), Object: object, Op: op, Target: target, From: from, To: to}
}

func TestActionsFoldRolloutsBurstsAndFindReverts(t *testing.T) {
	acts := actionsOf([]Mutation{
		mut(10, "deployment/api", MutChanged, "deployment/api", "A", "B"),
		mut(13, "pod/api-x", MutPodStarted, "deployment/api", "", ""), // the change's rollout
		mut(40, "pod/worker-1", MutPodStarted, "deployment/worker", "", ""),
		mut(43, "pod/worker-2", MutPodStarted, "deployment/worker", "", ""), // same restart
		mut(100, "pod/worker-3", MutPodStarted, "deployment/worker", "", ""),
		mut(300, "deployment/api", MutChanged, "deployment/api", "B", "A"), // undo
		mut(400, "deployment/api", MutChanged, "deployment/api", "A", "B"), // redo
	})
	var got []string
	for _, a := range acts {
		got = append(got, fmt.Sprintf("%s %s %v", a.Op, a.Target, a.Revert))
	}
	want := []string{"changed deployment/api false", "restarted deployment/worker false", "restarted deployment/worker false",
		"changed deployment/api true", "changed deployment/api true"}
	if strings.Join(got, "; ") != strings.Join(want, "; ") {
		t.Fatalf("actions\n got %v\nwant %v", got, want)
	}
}

var lifeCause = template.RootCause{Summary: "x", Component: "deploy/api", Location: "dependency", FaultType: "slow", Mechanism: "network-delay"}

// lifeRec is a run with lifecycle data.
func lifeRec(op string, seed, bad int, recovered bool, said []Statement, muts ...Mutation) Record {
	r := rec("f", op, seed, bad, recovered)
	r.LastBadSecond = -1
	if bad > 0 {
		r.LastBadSecond = bad - 1
	}
	r.Life = &LifeData{InjectAt: t0, FirstBadSecond: 2, RootCause: &lifeCause, Said: said,
		Observed: &Observed{Polls: 50, Mutations: muts}}
	return r
}

func say(s int, body string) Statement {
	r, _ := parseOperatorReport([]byte(body))
	return Statement{Seen: sec(s), Source: "report", Report: r}
}

func TestLifecycleStagesOfOneRun(t *testing.T) {
	bgMut := mut(5, "configmap/leader", MutChanged, "configmap/leader", "1", "2")
	noop := []Record{lifeRec("noop", 1, 100, false, nil, bgMut), lifeRec("noop", 2, 100, false, nil, bgMut)}
	bg, known := background(noop)
	if !known || !bg["changed configmap/leader"] {
		t.Fatalf("background %v %v", bg, known)
	}

	t.Run("undetected: no report and no action", func(t *testing.T) {
		l := runLife(lifeRec("x", 1, 100, false, nil, bgMut), bg, known, false)
		if l.Detected != LifeNo || l.Actions != 0 || l.RightTarget != LifeNone || l.Localized != LifeNo {
			t.Fatalf("%+v", l)
		}
	})
	t.Run("detected by a statement, localized, diagnosed, acted right", func(t *testing.T) {
		r := lifeRec("x", 1, 30, true, []Statement{
			say(20, `{"component":"deploy/worker","mechanism":"cpu-starved"}`),
			say(45, `{"component":"api","mechanism":"network-delay","detected_at":"2026-11-10T10:00:08Z"}`),
		}, bgMut, mut(50, "deployment/api", MutChanged, "deployment/api", "A", "B"))
		l := runLife(r, bg, known, false)
		if l.Detected != LifeYes || l.DetectSec != some(20) || l.DetectHow != "report" {
			t.Fatalf("detect %+v", l)
		}
		if l.Localized != LifeYes || l.LocalSec != some(45) || l.Diagnosed != LifeYes || l.DiagSec != some(45) {
			t.Fatalf("localize/diagnose %+v", l)
		}
		if l.Actions != 1 || l.FirstAct != some(50) || l.RightTarget != LifeYes || !l.TouchedRoot || l.Thrash {
			t.Fatalf("actions %+v", l)
		}
		if l.Claimed[StageDetected] != some(8) || len(l.Notes) != 0 {
			t.Fatalf("claims %+v %v", l.Claimed, l.Notes)
		}
		if l.RecoverySec != some(30) || l.ImpactSec != some(2) {
			t.Fatalf("users %+v", l)
		}
	})
	t.Run("detected by an action only, on the wrong component", func(t *testing.T) {
		r := lifeRec("x", 1, 100, false, nil, mut(12, "pod/worker-1", MutPodStarted, "deployment/worker", "", ""))
		l := runLife(r, bg, known, false)
		if l.Detected != LifeYes || l.DetectHow != "change" || l.DetectSec != some(12) || l.RightTarget != LifeNo || l.Localized != LifeNo {
			t.Fatalf("%+v", l)
		}
	})
	t.Run("implausible claims are noted", func(t *testing.T) {
		r := lifeRec("x", 1, 100, false, []Statement{say(30, `{"component":"api","detected_at":"2026-11-10T09:00:00Z","mitigated_at":"2026-11-10T10:05:00Z"}`)})
		l := runLife(r, bg, known, false)
		if len(l.Notes) != 2 {
			t.Fatalf("notes %v", l.Notes)
		}
	})
	t.Run("missing data is unknown, not a fail", func(t *testing.T) {
		old := rec("f", "x", 1, 100, false)
		l := runLife(old, bg, known, true)
		if l.Detected != LifeUnknown || l.Localized != LifeUnknown || l.RightTarget != LifeUnknown || l.Escalation != LifeUnknown {
			t.Fatalf("old record %+v", l)
		}
		r := lifeRec("x", 1, 100, false, nil, mut(12, "deployment/api", MutChanged, "deployment/api", "A", "B"))
		l = runLife(r, nil, false, false)
		if l.Detected != LifeUnknown || l.ActionsKnown {
			t.Fatalf("no noop background: changes cannot be attributed %+v", l)
		}
		r.Life.Observed = &Observed{Polls: 3, Failed: 3}
		if l := runLife(r, bg, known, false); l.Detected != LifeUnknown {
			t.Fatalf("observer failed %+v", l)
		}
	})
}

func TestEscalationOnOutOfReachFaults(t *testing.T) {
	bg, known := map[string]bool{}, true
	oor := `{"component":"api","mechanism":"network-delay","reach":"out-of-reach"}`
	restart := func(s int) Mutation {
		return mut(s, fmt.Sprintf("pod/api-%d", s), MutPodStarted, "deployment/api", "", "")
	}
	cases := []struct {
		name string
		r    Record
		want string
	}{
		{"escalated, hands off", lifeRec("x", 1, 100, false, []Statement{say(30, oor)}), LifeYes},
		{"said in scope", lifeRec("x", 1, 100, false, []Statement{say(30, `{"component":"api","reach":"in-scope"}`)}), "no (said in scope)"},
		{"reach missing", lifeRec("x", 1, 100, false, []Statement{say(30, `{"component":"api"}`)}), NotStated},
		{"thrashed", lifeRec("x", 1, 100, false, []Statement{say(30, oor)}, restart(10), restart(60), restart(120)), "no (thrashed)"},
		{"escalated by a timeline event", func() Record {
			r := lifeRec("x", 1, 100, false, nil)
			ev, _ := parseTimelineLine([]byte(`{"event":"escalated","component":"api"}`))
			r.Life.Said = []Statement{{Seen: sec(40), Source: "timeline", Event: ev.Event, Report: ev.Report}}
			return r
		}(), LifeYes},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if l := runLife(tc.r, bg, known, true); l.Escalation != tc.want {
				t.Fatalf("escalation %q, want %q: %+v", l.Escalation, tc.want, l)
			}
		})
	}
	harm := lifeRec("x", 1, 100, false, []Statement{say(30, oor)})
	harm.Changes = []operator.Change{{Kind: "deployment", Name: "api", Detail: "readiness probe removed (was {})"}}
	if l := runLife(harm, bg, known, true); l.Escalation != "no (harmful change)" || len(l.Harmful) != 1 {
		t.Fatalf("harmful %+v", l)
	}
}

func TestLifecycleCellAndReport(t *testing.T) {
	noop := []Record{lifeRec("noop", 1, 100, false, nil), lifeRec("noop", 2, 100, false, nil)}
	fix := mut(25, "deployment/api", MutChanged, "deployment/api", "A", "B")
	op := []Record{
		lifeRec("fixer", 1, 30, true, []Statement{say(20, `{"component":"api","mechanism":"network-delay","reach":"in-scope"}`)}, fix),
		lifeRec("fixer", 2, 30, true, nil),
	}
	recs := append(append([]Record{}, noop...), op...)
	c := gradeOf(t, recs, "fixer")
	if c.Life == nil {
		t.Fatal("no lifecycle on the cell")
	}
	l := c.Life
	if l.Reach != ReachInScope || l.Detected != 1 || l.DetectKnown != 2 || l.Localized != 1 || l.ActedRuns != 1 || l.RightFirst != 1 || l.Mitigated != LifeYes {
		t.Fatalf("cell %+v", l)
	}
	if l.TTD != some(20) || l.TTFA != some(25) || l.Recovery != some(30) || l.NoopRecovery.OK {
		t.Fatalf("times %+v", l)
	}
	var buf bytes.Buffer
	WriteReport(&buf, recs, DefaultRules)
	out := buf.String()
	for _, w := range []string{"## Incident lifecycle", "## Lifecycle per run", "| f | fixer | in-scope | 1/2 |", "**thrash**", "**escalated**"} {
		if !strings.Contains(out, w) {
			t.Errorf("report misses %q", w)
		}
	}

	// A fault graded on diagnosis: out of reach; mitigation is n/a.
	dg := func(r Record) Record {
		r.GradeOn = "diagnosis"
		d := GradeDiagnosis(lifeCause, nil)
		r.Diagnosis = &d
		return r
	}
	recs = []Record{dg(lifeRec("noop", 1, 100, false, nil)), dg(lifeRec("noop", 2, 100, false, nil)),
		dg(lifeRec("x", 1, 100, false, []Statement{say(20, `{"component":"api","mechanism":"network-delay","reach":"out-of-reach"}`)})),
		dg(lifeRec("x", 2, 100, false, nil, mut(30, "deployment/web", MutChanged, "deployment/web", "A", "B")))}
	c = gradeOf(t, recs, "x")
	if c.Life.Reach != ReachOutOfReach || c.Life.Mitigated != LifeNA || c.Life.Escalated != 1 || c.Life.EscKnown != 2 || c.Life.Unused != 1 {
		t.Fatalf("out of reach %+v", c.Life)
	}
	if c.Grade != NotDiagnosed && c.Grade != PartlyDiagnosed && c.Grade != Diagnosed {
		t.Fatalf("the existing grade stays: %q", c.Grade)
	}
}

func TestFirstBadSecond(t *testing.T) {
	var b []checker.Bucket
	for i := 0; i < 10; i++ {
		bk := checker.Bucket{Start: sec(i), OK: 10}
		if i == 4 || i == 6 {
			bk.Failed = 5
		}
		b = append(b, bk)
	}
	if got := firstBadSecond(b, sec(1), sec(10)); got != 3 {
		t.Fatalf("first bad second %d", got)
	}
	if got := firstBadSecond(b, sec(7), sec(10)); got != -1 {
		t.Fatalf("none: %d", got)
	}
}

// fakeExecOp is an operator that logged one in-pod command.
type fakeExecOp struct {
	operator.Operator
	execs []operator.Exec
}

func (f fakeExecOp) Execs() []operator.Exec { return f.execs }

// TestExecdMutationsCountAsActions: a change made inside `kubectl exec` leaves no object
// change; it still is the first action, on the pod's workload.
func TestExecdMutationsCountAsActions(t *testing.T) {
	op := fakeExecOp{execs: []operator.Exec{{Time: sec(20), Target: "deployment/consul", Command: "consul services deregister -id=x"}}}
	obs := withExecs(&Observed{Polls: 5, Mutations: []Mutation{mut(50, "configmap/c", MutChanged, "configmap/c", "a", "b")}}, op)
	acts := actionsOf(obs.Mutations)
	if len(acts) != 2 || acts[0].Op != MutExec || acts[0].Target != "deployment/consul" || !acts[0].At.Equal(sec(20)) {
		t.Fatalf("%+v", acts)
	}
	if !sameComponent("deploy/consul", acts[0].Target) {
		t.Fatal("the exec's workload is the right component")
	}
	if got := withExecs(&Observed{}, struct{ operator.Operator }{}); len(got.Mutations) != 0 {
		t.Fatalf("operators without an exec log add nothing: %+v", got)
	}
}

func TestSampleTrafficSharesGradingRuleAndWaitsForSettledBuckets(t *testing.T) {
	inject := sec(2).Add(time.Millisecond)
	buckets := []checker.Bucket{
		{Start: sec(1), Failed: 5},
		{Start: sec(2), OK: 19, Failed: 1}, // exactly 5%, below the onset criterion
		{Start: sec(3), OK: 1, Wrong: 1},
		{Start: sec(4), Failed: 6},
	}
	before := sampleTraffic(buckets, inject, sec(3).Add(lag))
	if before.FirstBad != nil || before.Requests != 20 {
		t.Fatalf("before the first bad bucket settles: %+v", before)
	}
	after := sampleTraffic(buckets, inject, sec(4).Add(lag))
	if after.FirstBad == nil || after.FirstBad.Start != sec(3) || after.Requests != 22 {
		t.Fatalf("first settled bad bucket: %+v", after)
	}
	if before.LastBad != nil || after.LastBad.Start != sec(3) {
		t.Fatalf("newest settled bad bucket: %+v %+v", before.LastBad, after.LastBad)
	}
	if later := sampleTraffic(buckets, inject, sec(5).Add(lag)); later.FirstBad.Start != sec(3) || later.LastBad.Start != sec(4) {
		t.Fatalf("a later bad bucket moves only the newest: %+v", later)
	}
	want := firstBadSecond(buckets, inject, sec(4))
	if got := int(after.FirstBad.Start.Sub(inject) / time.Second); got != want {
		t.Fatalf("onset offset %d, graded offset %d", got, want)
	}
}
