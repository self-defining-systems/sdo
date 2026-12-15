package storestatement

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func writes(calls []string) []string {
	var out []string
	for _, c := range calls {
		for _, w := range []string{" DEL ", " RESTORE ", " SET "} {
			if strings.Contains(c, w) {
				out = append(out, c)
			}
		}
	}
	return out
}

// A captured key an operator already put back reads at its pre-fault state,
// and the undo writes nothing to it; a key still damaged is restored.
func TestPreFaultOfCapturedKeys(t *testing.T) {
	for _, repaired := range []bool{false, true} {
		s := keyWorld()
		s.Extra["key:k"] = "original"
		dir := t.TempDir()
		e := env.Env{Namespace: "ns", StateDir: dir}.WithRunner(s.Runner)
		c := action.Call{State: filepath.Join(dir, "st.json"), Args: action.Args{
			"workload": "deploy/cache", "protocol": "redis", "captures": []any{"k"},
			"statement": []any{"SET", "k", "damaged"}, "undo": []any{"GET", "k"},
			"check": []any{"GET", "k"}, "check_match": "^damaged$"}}
		ctx := t.Context()
		if pf, known, err := (storeStatement{}).PreFault(ctx, e, c); err != nil || known || pf.At {
			t.Fatalf("before inject: %+v known=%v err=%v", pf, known, err)
		}
		if err := (storeStatement{}).Inject(ctx, e, c); err != nil {
			t.Fatal(err)
		}
		if pf, known, err := (storeStatement{}).PreFault(ctx, e, c); err != nil || !known || pf.At {
			t.Fatalf("faulted: %+v known=%v err=%v", pf, known, err)
		}
		if repaired {
			s.Extra["key:k"] = "original"
		}
		pf, known, err := (storeStatement{}).PreFault(ctx, e, c)
		if err != nil || !known || pf.At != repaired || !pf.Written.IsZero() {
			t.Fatalf("repaired=%v: %+v known=%v err=%v", repaired, pf, known, err)
		}
		n := len(s.Calls)
		if err := (storeStatement{}).Undo(ctx, e, c); err != nil {
			t.Fatal(err)
		}
		if s.Extra["key:k"] != "original" {
			t.Errorf("repaired=%v: key after undo %q", repaired, s.Extra["key:k"])
		}
		if w := writes(s.Calls[n:]); (len(w) == 0) != repaired {
			t.Errorf("repaired=%v: undo writes %v", repaired, w)
		}
	}
}

// A captured setting reads at its pre-fault state only when the capture
// statement reads the captured value again: a third value is not a restore.
func TestPreFaultOfACapturedValue(t *testing.T) {
	for _, tc := range []struct {
		name, live string
		at         bool
	}{{"faulted", "bad", false}, {"restored", "orig", true}, {"third value", "other", false}} {
		s := keyWorld()
		s.Extra["key:setting"] = "orig"
		dir := t.TempDir()
		e := env.Env{Namespace: "ns", StateDir: dir}.WithRunner(s.Runner)
		c := action.Call{State: filepath.Join(dir, "st.json"), Args: action.Args{
			"workload": "deploy/cache", "protocol": "redis", "capture": []any{"GET", "setting"},
			"statement": []any{"SET", "setting", "bad"}, "undo": []any{"SET", "setting", "{{captured}}"},
			"check": []any{"GET", "setting"}, "check_match": "^bad$"}}
		ctx := t.Context()
		if err := (storeStatement{}).Inject(ctx, e, c); err != nil {
			t.Fatal(err)
		}
		s.Extra["key:setting"] = tc.live
		pf, known, err := (storeStatement{}).PreFault(ctx, e, c)
		if err != nil || !known || pf.At != tc.at {
			t.Errorf("%s: %+v known=%v err=%v, want at=%v", tc.name, pf, known, err, tc.at)
		}
		if err := (storeStatement{}).Undo(ctx, e, c); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]string{true: tc.live, false: "orig"}[tc.live != "bad"]; s.Extra["key:setting"] != want {
			t.Errorf("%s: setting after undo %q, want %q", tc.name, s.Extra["key:setting"], want)
		}
	}
}
