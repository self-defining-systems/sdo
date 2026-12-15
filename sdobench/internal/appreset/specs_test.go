package appreset

import (
	"encoding/json"
	"testing"
)

func list(items ...string) []byte {
	return []byte(`{"items":[` + join(items) + `]}`)
}

func join(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return out
}

const deploy = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"n","uid":"u1","resourceVersion":"5","generation":3,"creationTimestamp":"t","managedFields":[{}],"annotations":{"deployment.kubernetes.io/revision":"2","note":"x"}},"spec":{"replicas":2},"status":{"readyReplicas":2}}`

func TestNormalizeIgnoresGeneratedFields(t *testing.T) {
	a := ParseOK(t, deploy)
	b := ParseOK(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"n","uid":"OTHER","resourceVersion":"99","generation":9,"annotations":{"deployment.kubernetes.io/revision":"7","note":"x"}},"spec":{"replicas":2},"status":{"readyReplicas":0}}`)
	if a.Hash != b.Hash {
		t.Fatalf("generated fields changed the hash")
	}
	c := ParseOK(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"n","annotations":{"note":"x"}},"spec":{"replicas":3}}`)
	if a.Hash == c.Hash {
		t.Fatalf("a spec change kept the hash")
	}
}

func ParseOK(t *testing.T, doc string) Object {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	o, ok := Normalize(m)
	if !ok {
		t.Fatalf("not normalized: %s", doc)
	}
	return o
}

func TestNormalizeSkipsObjectsThatAreNotDeclaredState(t *testing.T) {
	for name, doc := range map[string]string{
		"owned":  `{"kind":"ConfigMap","metadata":{"name":"a","ownerReferences":[{"name":"x"}]}}`,
		"token":  `{"kind":"Secret","type":"kubernetes.io/service-account-token","metadata":{"name":"a"}}`,
		"helm":   `{"kind":"Secret","type":"helm.sh/release.v1","metadata":{"name":"a"}}`,
		"golden": `{"kind":"PersistentVolumeClaim","metadata":{"name":"a","labels":{"sdobench.io/golden":"true"}}}`,
	} {
		var m map[string]any
		_ = json.Unmarshal([]byte(doc), &m)
		if _, ok := Normalize(m); ok {
			t.Errorf("%s was kept", name)
		}
	}
}

func TestVolumeClaimsAndJobsCompareByPresence(t *testing.T) {
	a := ParseOK(t, `{"kind":"PersistentVolumeClaim","metadata":{"name":"d","annotations":{"x":"1"}},"spec":{"volumeName":"pv-1"}}`)
	b := ParseOK(t, `{"kind":"PersistentVolumeClaim","metadata":{"name":"d"},"spec":{"volumeName":"pv-2"}}`)
	if a.Hash != b.Hash {
		t.Fatal("claim hash depends on the volume it bound")
	}
}

func TestParseListHonorsVolatile(t *testing.T) {
	s, err := ParseList(list(deploy, `{"kind":"ConfigMap","metadata":{"name":"churn-1"},"data":{"a":"1"}}`), []string{"configmap/churn-*"})
	if err != nil || len(s) != 1 {
		t.Fatalf("got %v %v", s, err)
	}
}

func TestDiffPlansCreateReplaceDelete(t *testing.T) {
	golden, _ := ParseList(list(deploy, `{"kind":"ConfigMap","metadata":{"name":"gone"},"data":{}}`, `{"kind":"Service","metadata":{"name":"s"},"spec":{"ports":[1]}}`), nil)
	live, _ := ParseList(list(deploy, `{"kind":"Service","metadata":{"name":"s"},"spec":{"ports":[2]}}`, `{"kind":"ConfigMap","metadata":{"name":"extra"},"data":{}}`), nil)
	p := Diff(golden, live)
	if len(p.Create) != 1 || p.Create[0].Key() != "ConfigMap/gone" ||
		len(p.Replace) != 1 || p.Replace[0].Key() != "Service/s" ||
		len(p.Delete) != 1 || p.Delete[0].Key() != "ConfigMap/extra" {
		t.Fatalf("plan: %+v", p)
	}
	if !Diff(golden, golden).Empty() {
		t.Fatal("equal sets differ")
	}
}

func TestMismatchNamesTheObjects(t *testing.T) {
	m := Mismatch(map[string]string{"A/x": "aaaaaaaaaaaaaaaa", "B/y": "b"}, map[string]string{"A/x": "cccccccccccccccc", "C/z": "c"})
	if len(m) != 3 {
		t.Fatalf("mismatch: %v", m)
	}
}
