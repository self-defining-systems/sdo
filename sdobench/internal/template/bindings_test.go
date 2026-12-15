package template

import (
	"slices"
	"testing"
)

// TestEveryGenericInstanceResolves binds every generic instance of the fixture:
// arguments, root cause, evidence and fixes must all resolve against the target's attributes.
func TestEveryGenericInstanceResolves(t *testing.T) {
	var generic []*Entry
	for _, en := range All() {
		if en.App == "" {
			generic = append(generic, en)
		}
	}
	ins, _ := Expand(fixture(t), generic, nil)
	for _, in := range ins {
		r, err := in.Resolve("demo")
		if err != nil {
			t.Errorf("%s: %v", in.ID(), err)
			continue
		}
		if len(r.Evidence) == 0 || (r.Entry.Grade() == GradeRecovery && len(r.Fixes) == 0 && !r.Entry.IsDecoy()) {
			t.Errorf("%s: evidence %d fixes %d", in.ID(), len(r.Evidence), len(r.Fixes))
		}
	}
}

// TestServiceDeletedFixCarriesItsManifest: the re-apply step sends the target's manifest as stdin.
func TestServiceDeletedFixCarriesItsManifest(t *testing.T) {
	en, ok := Get("service-deleted")
	if !ok {
		t.Fatal("no service-deleted")
	}
	in, err := New(en, target(t, "entry:svc/web"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := in.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	st := r.Fixes[0].Steps[0]
	m, ok := st.Stdin.(map[string]any)
	if !ok || m["kind"] != "Service" || !slices.Equal(st.Kubectl, []string{"apply", "-f", "-"}) {
		t.Fatalf("%+v", st)
	}
}

// TestNativeTargetAttrsResolve: targets built by discovery (not read back from JSON) hold
// typed slices such as []map[string]any; bindings and match predicates must see through them.
func TestNativeTargetAttrsResolve(t *testing.T) {
	en, ok := Get("target-port-wrong")
	if !ok {
		t.Fatal("no target-port-wrong")
	}
	tg := target(t, "entry:svc/web")
	tg.Attrs = map[string]any{
		"type": "NodePort", "headless": false,
		"ports":     []map[string]any{{"name": "main", "port": 5000, "target_port": 5000}},
		"selector":  map[string]string{"app": "web"},
		"workloads": []string{"deploy/web"},
	}
	if !en.Matches(tg) {
		t.Fatal("entry does not match a native Service target")
	}
	in, err := New(en, tg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.Resolve("demo"); err != nil {
		t.Fatal(err)
	}
}
