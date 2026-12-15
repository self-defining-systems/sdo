package template

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// fieldWriter is a fake action whose steps write one field, the way two
// patch-field steps on one path behave: Inject keeps the prior value, Active is
// true while the field holds the step's own value, and Undo puts the prior
// value back only while the field still holds the step's value (a value
// someone else wrote is left alone).
type fieldWriter struct {
	mu      sync.Mutex
	field   map[string]string
	prior   map[string]string // field|value -> the value it replaced ("" = none)
	injects map[string]int    // field|value -> times injected
}

func (w *fieldWriter) Spec() action.Spec {
	return action.Spec{Name: "test-field-writer", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod, Persistence: action.PerArtifact,
		Args: []action.Arg{{Name: "field", Type: action.String, Help: "h", Required: true}, {Name: "value", Type: action.String, Help: "h", Required: true}}}
}
func (w *fieldWriter) Inject(_ context.Context, _ env.Env, c action.Call) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	f, v := c.Args.Str("field"), c.Args.Str("value")
	if _, have := w.prior[f+"|"+v]; !have {
		w.prior[f+"|"+v] = w.field[f]
	}
	w.field[f] = v
	w.injects[f+"|"+v]++
	return nil
}
func (w *fieldWriter) Active(_ context.Context, _ env.Env, c action.Call) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.field[c.Args.Str("field")] == c.Args.Str("value"), nil
}
func (w *fieldWriter) Undo(_ context.Context, _ env.Env, c action.Call) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	f, v := c.Args.Str("field"), c.Args.Str("value")
	if w.field[f] != v {
		return nil
	}
	if p := w.prior[f+"|"+v]; p != "" {
		w.field[f] = p
	} else {
		delete(w.field, f)
	}
	delete(w.prior, f+"|"+v)
	return nil
}
func (w *fieldWriter) SupersededBy(earlier, later action.Args) bool {
	return earlier.Str("field") == later.Str("field")
}

func (w *fieldWriter) get(f string) string { w.mu.Lock(); defer w.mu.Unlock(); return w.field[f] }
func (w *fieldWriter) set(f, v string)     { w.mu.Lock(); defer w.mu.Unlock(); w.field[f] = v }
func (w *fieldWriter) drop(f string)       { w.mu.Lock(); defer w.mu.Unlock(); delete(w.field, f) }
func (w *fieldWriter) injected(f, v string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.injects[f+"|"+v]
}
func (w *fieldWriter) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.field, w.prior, w.injects = map[string]string{}, map[string]string{}, map[string]int{}
}

var fw = &fieldWriter{field: map[string]string{}, prior: map[string]string{}, injects: map[string]int{}}

// fieldWriterWL is the same fake with a per-workload cause: Reapply checks its steps again.
type fieldWriterWL struct{ *fieldWriter }

func (fieldWriterWL) Spec() action.Spec {
	sp := fw.Spec()
	sp.Name, sp.Persistence = "test-field-writer-wl", action.PerWorkload
	return sp
}

func init() {
	action.Register(fw)
	action.Register(fieldWriterWL{fw})
}

type fstep struct{ field, value, after, for_ string }

func fieldEntry(name string, persistence Persistence, steps ...fstep) *Entry {
	en := valid()
	en.Name, en.Params, en.Action, en.Args = name, nil, "", nil
	en.Persistence = persistence
	for _, s := range steps {
		name := "test-field-writer"
		if persistence == PerWorkload {
			name += "-wl"
		}
		en.Steps = append(en.Steps, Step{Action: name, Args: map[string]any{"field": s.field, "value": s.value}, After: s.after, For: s.for_})
	}
	return en
}

func fieldRunner(t *testing.T, en *Entry) (*Runner, context.Context, env.Env) {
	t.Helper()
	fw.reset()
	return pulseInstance(t, en, nil), context.Background(), env.Env{StateDir: t.TempDir()}
}

// A later step that writes the same field owns it: the earlier step reads
// active while the later one does, so the entry reads active.
func TestLaterStepOwnsTheField(t *testing.T) {
	r, ctx, e := fieldRunner(t, fieldEntry("sup-same", PerArtifact, fstep{"env", "a", "", ""}, fstep{"env", "b", "", ""}))
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if on, err := r.Active(ctx, e); err != nil || !on {
		t.Fatalf("Active = %v, %v; the latest step owns the field", on, err)
	}
	// nothing owns the field any more: both steps read inactive
	fw.drop("env")
	if on, _ := r.Active(ctx, e); on {
		t.Fatal("active with the field gone")
	}
	_ = r.Undo(ctx, e)
}

func TestStepsOnDifferentFieldsAreEachChecked(t *testing.T) {
	r, ctx, e := fieldRunner(t, fieldEntry("sup-diff", PerArtifact, fstep{"a", "x", "", ""}, fstep{"b", "y", "", ""}))
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	fw.drop("a")
	if on, _ := r.Active(ctx, e); on {
		t.Fatal("step on field a lost its value, step on b must not make the entry read active")
	}
	_ = r.Undo(ctx, e)
}

// Reapply (a per-workload fault) must not inject a superseded step again while
// the later step holds the field: that would take the field back and the two
// steps would write over each other on every tick.
func TestReapplyLeavesASupersededStepAlone(t *testing.T) {
	r, ctx, e := fieldRunner(t, fieldEntry("sup-reapply", PerWorkload, fstep{"env", "a", "", ""}, fstep{"env", "b", "", ""}))
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if acted, err := r.Reapply(ctx, e); err != nil || acted {
			t.Fatalf("Reapply %d: acted=%v err=%v; nothing changed", i, acted, err)
		}
	}
	if fw.injected("env", "a") != 1 || fw.injected("env", "b") != 1 || fw.get("env") != "b" {
		t.Fatalf("injects a=%d b=%d, field=%q; each step runs once and the later one holds the field", fw.injected("env", "a"), fw.injected("env", "b"), fw.get("env"))
	}
	_ = r.Undo(ctx, e)
}

// When the operator removes the later value nothing owns the field: Reapply
// puts the earlier step back and then the later one, so the later value holds.
func TestOperatorRemovingTheLaterValueIsReapplied(t *testing.T) {
	r, ctx, e := fieldRunner(t, fieldEntry("sup-operator", PerWorkload, fstep{"env", "a", "", ""}, fstep{"env", "b", "", ""}))
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	fw.drop("env")
	if on, _ := r.Active(ctx, e); on {
		t.Fatal("active after the operator removed the field")
	}
	acted, err := r.Reapply(ctx, e)
	if err != nil || !acted {
		t.Fatalf("Reapply: acted=%v err=%v", acted, err)
	}
	if fw.get("env") != "b" {
		t.Fatalf("field = %q, want the later step's value after the re-apply", fw.get("env"))
	}
	if on, _ := r.Active(ctx, e); !on {
		t.Fatal("not active after the re-apply")
	}
	_ = r.Undo(ctx, e)
}

// The step that runs last owns the field, not the one declared last: a step
// declared first with a longer `after` overwrites the one declared second.
func TestOwnershipFollowsAfterBeforeDeclarationOrder(t *testing.T) {
	r, ctx, e := fieldRunner(t, fieldEntry("sup-after", PerArtifact, fstep{"env", "late", "300ms", ""}, fstep{"env", "early", "", ""}))
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if fw.get("env") != "early" {
		t.Fatalf("after inject the field holds %q", fw.get("env"))
	}
	time.Sleep(350 * time.Millisecond)
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	if fw.get("env") != "late" {
		t.Fatalf("the delayed step did not run: %q", fw.get("env"))
	}
	if on, err := r.Active(ctx, e); err != nil || !on {
		t.Fatalf("Active = %v, %v: the delayed step owns the field and the one declared after it is superseded", on, err)
	}
	for i := 0; i < 3; i++ { // no ping-pong
		if _, err := r.Reapply(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if fw.injected("env", "early") != 1 || fw.injected("env", "late") != 1 {
		t.Fatalf("injects early=%d late=%d: the steps write over each other", fw.injected("env", "early"), fw.injected("env", "late"))
	}
	for _, f := range r.Validity(e).Takes {
		if f.Unchecked || !f.OK {
			// the delayed step's take may still be reading: wait for it
			time.Sleep(300 * time.Millisecond)
			break
		}
	}
	for _, f := range r.Validity(e).Takes {
		if !f.OK {
			t.Errorf("take %+v: a step whose value a later step took over, or a delayed step already active, must take", f)
		}
	}
	_ = r.Undo(ctx, e)
}

// A pulse on the same field as a steady step: while the pulse holds the field
// the steady step reads active; when the pulse ends its undo puts the steady
// value back, and the steady step reads its own value again.
func TestPulseOnTheSameFieldEnds(t *testing.T) {
	r, ctx, e := fieldRunner(t, fieldEntry("sup-pulse", PerArtifact, fstep{"env", "steady", "", ""}, fstep{"env", "pulse", "100ms", "300ms"}))
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	if fw.get("env") != "pulse" {
		t.Fatalf("the pulse did not start: %q", fw.get("env"))
	}
	if on, _ := r.Active(ctx, e); !on {
		t.Fatal("not active during the pulse")
	}
	time.Sleep(350 * time.Millisecond)
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	if fw.get("env") != "steady" {
		t.Fatalf("after the pulse the field holds %q, want the steady value back", fw.get("env"))
	}
	if on, _ := r.Active(ctx, e); !on {
		t.Fatal("the steady step must read its own value after the pulse")
	}
	_ = r.Undo(ctx, e)
}

// The reverse: the pulse is the earlier step and a steady step takes the field
// meanwhile. The pulse's end leaves the field alone (it holds someone else's
// value), the entry stays active through the steady step.
func TestEarlierPulseEndingLeavesTheLaterValue(t *testing.T) {
	r, ctx, e := fieldRunner(t, fieldEntry("sup-pulse-early", PerArtifact, fstep{"env", "pulse", "", "250ms"}, fstep{"env", "steady", "50ms", ""}))
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	if fw.get("env") != "steady" {
		t.Fatalf("the steady step did not take the field: %q", fw.get("env"))
	}
	time.Sleep(250 * time.Millisecond)
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	if fw.get("env") != "steady" {
		t.Fatalf("the pulse's end changed the later value: %q", fw.get("env"))
	}
	if on, _ := r.Active(ctx, e); !on {
		t.Fatal("not active after the earlier pulse ended")
	}
	_ = r.Undo(ctx, e)
}
