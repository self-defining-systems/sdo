package appreset

import (
	"strings"
	"testing"
)

const pvcs = `{"items":[
 {"metadata":{"name":"data-db-0"},"spec":{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"4Gi"}},"storageClassName":"standard"}},
 {"metadata":{"name":"fz-golden-data-db-0","labels":{"sdobench.io/golden":"true"}},"spec":{}},
 {"metadata":{"name":"cache"},"spec":{"resources":{"requests":{"storage":"1Gi"}}}}]}`
const pods = `{"items":[
 {"metadata":{"name":"db-0","ownerReferences":[{"kind":"StatefulSet","name":"db"}]},"spec":{"containers":[{"image":"pg:1"}],"volumes":[{"persistentVolumeClaim":{"claimName":"data-db-0"}}]}},
 {"metadata":{"name":"web-abc-x1","ownerReferences":[{"kind":"ReplicaSet","name":"web-abc"}]},"spec":{"containers":[{"image":"web:1"}],"volumes":[{"persistentVolumeClaim":{"claimName":"cache"}},{"emptyDir":{}}]}}]}`
const rs = `{"items":[{"metadata":{"name":"web-abc","ownerReferences":[{"kind":"Deployment","name":"web"}]}}]}`

func TestFindVolumesResolvesOwners(t *testing.T) {
	v, err := FindVolumes([]byte(pvcs), []byte(pods), []byte(rs))
	if err != nil || len(v) != 2 {
		t.Fatalf("%v %v", v, err)
	}
	if v[0].Claim != "cache" || v[0].Owners[0] != "deployment/web" || v[0].Image != "web:1" {
		t.Errorf("cache: %+v", v[0])
	}
	if v[1].Claim != "data-db-0" || v[1].Owners[0] != "statefulset/db" || v[1].Size != "4Gi" {
		t.Errorf("data: %+v", v[1])
	}
	if q := Quiesce(v); len(q) != 2 || q[0] != "deployment/web" {
		t.Errorf("quiesce: %v", q)
	}
}

func TestMountedBy(t *testing.T) {
	m, _ := MountedBy([]byte(pods), map[string]bool{"data-db-0": true})
	if len(m) != 1 || m[0] != "db-0" {
		t.Fatalf("%v", m)
	}
}

func TestHelperPodMountsTheClaimAndIdles(t *testing.T) {
	p := HelperPod("h", Volume{Claim: "data", Image: "pg:1"})
	spec := p["spec"].(map[string]any)
	c := spec["containers"].([]any)[0].(map[string]any)
	if c["image"] != "pg:1" || spec["volumes"].([]any)[0].(map[string]any)["persistentVolumeClaim"].(map[string]any)["claimName"] != "data" {
		t.Fatalf("%v", p)
	}
	if p["metadata"].(map[string]any)["labels"].(map[string]any)[GoldenLabel] == nil {
		t.Fatal("helper pods must carry the harness label")
	}
}

func TestParseTreeTakesTheLastDigest(t *testing.T) {
	d := strings.Repeat("a", 64)
	if got, err := ParseTree("noise\n" + d + "\n"); err != nil || got != d {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := ParseTree("tar: error"); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestPodSignatureSeesRestartsAndUnreadyPods(t *testing.T) {
	pod := func(name, ready string, restarts int) string {
		return `{"metadata":{"name":"` + name + `"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"` + ready + `"}],"containerStatuses":[{"restartCount":` + string(rune('0'+restarts)) + `}]}}`
	}
	list := func(items ...string) []byte { return []byte(`{"items":[` + strings.Join(items, ",") + `]}`) }
	a, ok := PodSignature(list(pod("a", "True", 0), pod("b", "True", 1)))
	if !ok {
		t.Fatal("all ready reported not ready")
	}
	b, _ := PodSignature(list(pod("a", "True", 0), pod("b", "True", 2)))
	if a == b {
		t.Fatal("a restart did not change the signature")
	}
	if _, ok := PodSignature(list(pod("a", "False", 0))); ok {
		t.Fatal("unready pod reported ready")
	}
	if _, ok := PodSignature(list(`{"metadata":{"name":"j"},"status":{"phase":"Succeeded"}}`)); !ok {
		t.Fatal("finished pod blocked readiness")
	}
}

func TestNotReadyNamesTheFirstUnreadyWorkload(t *testing.T) {
	ok := `{"items":[{"kind":"Deployment","metadata":{"name":"a","generation":2},"spec":{"replicas":2},"status":{"readyReplicas":2,"updatedReplicas":2,"observedGeneration":2}}]}`
	if why := notReady([]byte(ok)); why != "" {
		t.Fatalf("ready workload reported: %s", why)
	}
	for name, doc := range map[string]string{
		"ready":     `{"items":[{"kind":"StatefulSet","metadata":{"name":"db"},"spec":{"replicas":1},"status":{"readyReplicas":0,"updatedReplicas":1}}]}`,
		"scaled":    `{"items":[{"kind":"Deployment","metadata":{"name":"a"},"spec":{"replicas":1},"status":{}}]}`,
		"observed":  `{"items":[{"kind":"Deployment","metadata":{"name":"a","generation":3},"spec":{"replicas":0},"status":{"observedGeneration":2}}]}`,
		"daemonset": `{"items":[{"kind":"DaemonSet","metadata":{"name":"d"},"status":{"desiredNumberScheduled":2,"numberReady":1,"updatedNumberScheduled":2}}]}`,
	} {
		if notReady([]byte(doc)) == "" {
			t.Errorf("%s: not noticed", name)
		}
	}
}
