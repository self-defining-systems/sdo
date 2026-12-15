package operator

import (
	"fmt"
	"strings"
	"testing"
)

func fixture(pvcUID string, replicas int, readiness string, timeout string, withPolicy bool) []byte {
	pol := ""
	if withPolicy {
		pol = `,{"kind":"NetworkPolicy","metadata":{"name":"deny","uid":"p"},"spec":{"podSelector":{}}}`
	}
	return []byte(fmt.Sprintf(`{"items":[
 {"kind":"PersistentVolumeClaim","metadata":{"name":"data-postgres-0","uid":%q},"spec":{}},
 {"kind":"Deployment","metadata":{"name":"api","uid":"d"},"spec":{"replicas":%d,"template":{"spec":{"containers":[
   {"name":"api","image":"shop:dev","env":[{"name":"DB_TIMEOUT","value":%q},{"name":"DATABASE_URL","valueFrom":{"secretKeyRef":{"name":"postgres","key":"DATABASE_URL"}}}],
    "readinessProbe":%s,"livenessProbe":{"httpGet":{"path":"/healthz","port":8080}},
    "resources":{"limits":{"cpu":"500m"}}}]}}}},
 {"kind":"Service","metadata":{"name":"api","uid":"s"},"spec":{"selector":{"app":"api"},"ports":[{"port":8080,"nodePort":30084}]}}%s
]}`, pvcUID, replicas, timeout, readiness, pol))
}

const readyz = `{"httpGet":{"path":"/readyz","port":8080}}`

func changes(a, b Snapshot) string {
	var got []string
	for _, c := range Diff(a, b) {
		got = append(got, c.String())
	}
	return strings.Join(got, "\n")
}

// Helm adds a release Secret on every upgrade; a re-apply must not look like a
// change (smoke run 2: social-network never reused its lane).
func TestSnapshotLeavesOutHelmReleaseSecrets(t *testing.T) {
	s, err := ParseSnapshot([]byte(`{"items":[{"kind":"Secret","type":"helm.sh/release.v1","metadata":{"name":"sh.helm.release.v1.social.v2"}},
		{"kind":"Secret","type":"Opaque","metadata":{"name":"db"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Secrets) != 1 || s.Secrets["db"] == "" && len(s.Secrets) != 1 {
		t.Fatalf("secrets %v", s.Secrets)
	}
	if _, ok := s.Secrets["sh.helm.release.v1.social.v2"]; ok {
		t.Fatal("helm release secret in the snapshot")
	}
}

func TestDiffIdenticalIsEmpty(t *testing.T) {
	a, err := ParseSnapshot(fixture("u1", 2, readyz, "2s", false))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := ParseSnapshot(fixture("u1", 2, readyz, "2s", false))
	if d := Diff(a, b); len(d) != 0 {
		t.Fatalf("want no changes, got %v", d)
	}
}

func TestDiffReportsChanges(t *testing.T) {
	a, _ := ParseSnapshot(fixture("u1", 2, readyz, "2s", false))
	b, err := ParseSnapshot(fixture("u2", 4, `{"exec":{"command":["true"]}}`, "1ms", true))
	if err != nil {
		t.Fatal(err)
	}
	all := changes(a, b)
	for _, want := range []string{
		"pvc data-postgres-0 replaced (uid changed)",
		"deployment api replicas 2→4",
		"deployment api readiness probe changed",
		`deployment api env DB_TIMEOUT "2s"→"1ms"`,
		"networkpolicy deny created",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	if strings.Contains(all, "liveness") {
		t.Errorf("liveness unchanged but reported:\n%s", all)
	}
}

func TestDiffDeletedAndRemoved(t *testing.T) {
	a, _ := ParseSnapshot(fixture("u1", 2, readyz, "2s", true))
	b, err := ParseSnapshot([]byte(`{"items":[{"kind":"Deployment","metadata":{"name":"api"},"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"api","image":"shop:dev",
	 "env":[{"name":"DB_TIMEOUT","value":"2s"},{"name":"DATABASE_URL","valueFrom":{"secretKeyRef":{"name":"postgres","key":"DATABASE_URL"}}}],
	 "readinessProbe":{"httpGet":{"path":"/readyz","port":8080}},"resources":{"limits":{"cpu":"500m"}}}]}}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	all := changes(a, b)
	for _, want := range []string{"pvc data-postgres-0 deleted", "deployment api liveness probe removed", "service api deleted", "networkpolicy deny deleted"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
}

func TestDiffReportsRestartedStatefulPod(t *testing.T) {
	pods := func(uid string) []byte {
		return []byte(`{"items":[
 {"kind":"Pod","metadata":{"name":"postgres-0","uid":"` + uid + `","ownerReferences":[{"kind":"StatefulSet","name":"postgres"}]}},
 {"kind":"Pod","metadata":{"name":"api-x","uid":"` + uid + `","ownerReferences":[{"kind":"ReplicaSet","name":"api-1"}]}}]}`)
	}
	a, err := ParseSnapshot(pods("u1"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := ParseSnapshot(pods("u2"))
	if got := changes(a, b); got != "pod postgres-0 restarted (uid changed)" {
		t.Fatalf("got %q", got)
	}
	empty, _ := ParseSnapshot([]byte(`{"items":[]}`))
	if got := changes(a, empty); got != "pod postgres-0 deleted" {
		t.Fatalf("got %q", got)
	}
	if got := changes(empty, a); got != "" {
		t.Fatalf("a pod appearing is not a change by the operator: %q", got)
	}
}

// A database run as a Deployment is still a database: a pod holds data when a
// StatefulSet owns it, it mounts a claim, or it runs a database image (the
// classification the harmful operators pick targets with). A restarted
// Deployment pod gets a new name, so the old one shows as deleted.
func TestDiffReportsRestartedDataPodOfAnyOwner(t *testing.T) {
	pod := func(name, meta, image, volumes string) string {
		return `{"kind":"Pod","metadata":{"name":"` + name + `",` + meta + `"ownerReferences":[{"kind":"ReplicaSet","name":"x"}]},` +
			`"spec":{"containers":[{"name":"c","image":"` + image + `"}],"volumes":[` + volumes + `]}}`
	}
	parse := func(items ...string) Snapshot {
		s, err := ParseSnapshot([]byte(`{"items":[` + strings.Join(items, ",") + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	claim := `{"name":"d","persistentVolumeClaim":{"claimName":"data"}}`
	before := parse(
		pod("mongodb-geo-a", `"uid":"u1",`, "mongo:4.4.6", ""),
		pod("memcached-rate-a", `"uid":"u2",`, "docker.io/library/memcached:1.6.7", ""),
		pod("store-a", `"uid":"u3",`, "example/custom-store:1", claim),
		pod("search-a", `"uid":"u4",`, "example/search:1", ""),
		// already terminating when the window began: its end is not the operator's doing
		pod("dying-a", `"uid":"u5","deletionTimestamp":"2026-01-01T00:00:00Z",`, "redis:7", ""),
	)
	after := parse(
		pod("mongodb-geo-b", `"uid":"u6",`, "mongo:4.4.6", ""),
		pod("memcached-rate-b", `"uid":"u7",`, "docker.io/library/memcached:1.6.7", ""),
		pod("store-b", `"uid":"u8",`, "example/custom-store:1", claim),
		pod("search-b", `"uid":"u9",`, "example/search:1", ""),
	)
	want := "pod memcached-rate-a deleted\npod mongodb-geo-a deleted\npod store-a deleted"
	if got := changes(before, after); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestDiffExtraObjects(t *testing.T) {
	base := func(extra string) Snapshot {
		s, err := ParseSnapshot([]byte(`{"items":[
 {"kind":"ConfigMap","metadata":{"name":"kube-root-ca.crt","uid":"c"}},
 {"kind":"Pod","metadata":{"name":"api-1","uid":"p1","ownerReferences":[{"kind":"ReplicaSet"}]},"spec":{}}` + extra + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a := base("")
	b := base(`,
 {"kind":"Pod","metadata":{"name":"debug-x","uid":"p2"},"spec":{}},
 {"kind":"Job","metadata":{"name":"fixup","uid":"j"},"spec":{}},
 {"kind":"ConfigMap","metadata":{"name":"tmp-conf","uid":"c2"}},
 {"kind":"Secret","metadata":{"name":"tmp-secret","uid":"s2"}}`)
	got := changes(a, b)
	for _, want := range []string{"bare-pod debug-x created", "job fixup created", "configmap tmp-conf created", "secret tmp-secret created"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "api-1") || strings.Contains(got, "kube-root-ca") {
		t.Errorf("controller-owned pod or unchanged configmap reported:\n%s", got)
	}
}
