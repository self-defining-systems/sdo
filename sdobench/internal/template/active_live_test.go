package template

import (
	"context"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// liveEntry registers a four-step entry: two immediate state steps, a delayed
// state step and a pulse; it returns a factory for fresh runners (one per
// process).
func liveEntry(t *testing.T, name string) func() *Runner {
	t.Helper()
	en := valid()
	en.Name, en.Params, en.Action, en.Args = name, nil, "", nil
	en.Persistence = PerInstance
	en.Steps = []Step{
		{Action: "test-recorder", Args: map[string]any{"name": name + "-config"}},
		{Action: "test-recorder", Args: map[string]any{"name": name + "-job"}},
		{Action: "test-recorder", Args: map[string]any{"name": name + "-late"}, After: "60s"},
		{Action: "test-recorder", Args: map[string]any{"name": name + "-pulse"}, For: "30s"},
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return func() *Runner {
		r, err := AsFault(in, action.App{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
}

// Active reads the cluster, not this process's inject history: a separate
// process (`sdobench active-instance`, the lane safety check) sees a fault that
// another process injected, and a fault whose undo left its state in place
// still reads active after Undo (the reuse check, `undo-instance`).
func TestRunnerActiveWithoutInjectHistoryReadsLiveState(t *testing.T) {
	fresh := liveEntry(t, "x-live")
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	injector := fresh()
	if err := injector.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	// the delayed step has not arrived yet: not in place, not a repair
	if on, err := fresh().Active(ctx, e); err != nil || !on {
		t.Fatalf("another process's inject: active=%v err=%v, want true", on, err)
	}
	// the pulse ended (undone on time): not a repair either
	rec.drop("x-live-pulse")
	if on, err := fresh().Active(ctx, e); err != nil || !on {
		t.Fatalf("pulse ended: active=%v err=%v, want true", on, err)
	}
	// a repair that removes one immediate step ends the fault, as in-process
	rec.drop("x-live-job")
	if on, err := fresh().Active(ctx, e); err != nil || on {
		t.Fatalf("one step repaired: active=%v err=%v, want false", on, err)
	}
	// after a complete undo nothing reads active; then both immediate steps are
	// put back, as an undo that left all of its state in place would
	if err := injector.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	if on, _ := injector.Active(ctx, e); on {
		t.Fatal("active after a complete undo")
	}
	if err := rec.Inject(ctx, e, action.Call{Args: action.Args{"name": "x-live-config"}}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Inject(ctx, e, action.Call{Args: action.Args{"name": "x-live-job"}}); err != nil {
		t.Fatal(err)
	}
	for who, r := range map[string]*Runner{"the undoing process": injector, "a separate process": fresh()} {
		if on, err := r.Active(ctx, e); err != nil || !on {
			t.Errorf("%s after an incomplete undo: active=%v err=%v, want true", who, on, err)
		}
	}
	rec.drop("x-live-config")
	rec.drop("x-live-job")
}

// Nothing in place reads inactive from a fresh process.
func TestRunnerActiveWithoutInjectHistoryNothingInPlace(t *testing.T) {
	fresh := liveEntry(t, "x-live-none")
	if on, err := fresh().Active(context.Background(), env.Env{StateDir: t.TempDir()}); err != nil || on {
		t.Fatalf("active=%v err=%v, want false", on, err)
	}
}
