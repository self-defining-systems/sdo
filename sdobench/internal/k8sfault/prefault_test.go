package k8sfault

import (
	"path/filepath"
	"testing"
	"time"
)

// PatchPreFault reads a field at its pre-fault state only when it holds the
// captured value again (a value set, a key added where there was none, an
// inner config key, a substring), and reports the object's newest write.
func TestPatchPreFault(t *testing.T) {
	cm := func() *fakeKube {
		return &fakeKube{doc: map[string]any{"metadata": map[string]any{"managedFields": []any{
			map[string]any{"manager": "helm", "time": "2026-01-01T00:00:00Z"},
			map[string]any{"manager": "kubectl", "time": "2026-01-01T00:05:00Z"},
		}}, "data": map[string]any{"port": "8181", "app.ini": "[server]\nport = 8181\n", "url": "http://web:8181/"}}}
	}
	data := func(f *fakeKube) map[string]any { return f.doc["data"].(map[string]any) }
	for _, tc := range []struct {
		name   string
		edit   Edit
		repair func(map[string]any)
		third  func(map[string]any)
	}{
		{name: "value", edit: Edit{Path: "/data/port", Value: "8180"},
			repair: func(d map[string]any) { d["port"] = "8181" }, third: func(d map[string]any) { d["port"] = "9000" }},
		{name: "added key", edit: Edit{Path: "/data/extra", Value: "x"},
			repair: func(d map[string]any) { delete(d, "extra") }, third: func(d map[string]any) { d["extra"] = "y" }},
		{name: "substring", edit: Edit{Path: "/data/url", Sub: &Substring{Old: ":8181/", New: ":8180/"}},
			repair: func(d map[string]any) { d["url"] = "http://web:8181/" }, third: func(d map[string]any) { d["url"] = "http://web:8282/" }},
		{name: "inner key", edit: Edit{Path: "/data/app.ini", Inner: &InnerKey{Format: "ini", Path: "server.port", Literal: "8180"}},
			repair: func(d map[string]any) { d["app.ini"] = "[server]\nport = 8181\n" }, third: func(d map[string]any) { d["app.ini"] = "[server]\nport = 9000\n" }},
	} {
		for _, end := range []string{"faulted", "repaired", "third"} {
			f := cm()
			e := f.env(t)
			st := filepath.Join(t.TempDir(), "st.json")
			if _, _, known, err := PatchPreFault(t.Context(), e, st); known || err != nil {
				t.Fatalf("%s: known before inject (%v)", tc.name, err)
			}
			if err := PatchWithState(t.Context(), e, st, Object{Kind: "cm", Name: "web"}, []Edit{tc.edit}); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			switch end {
			case "repaired":
				tc.repair(data(f))
			case "third":
				tc.third(data(f))
			}
			at, written, known, err := PatchPreFault(t.Context(), e, st)
			if err != nil || !known || at != (end == "repaired") {
				t.Errorf("%s %s: at=%v known=%v err=%v", tc.name, end, at, known, err)
			}
			if want := time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC); !written.Equal(want) {
				t.Errorf("%s: written %v, want %v", tc.name, written, want)
			}
		}
	}
}
