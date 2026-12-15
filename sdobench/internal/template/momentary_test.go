package template

import (
	"context"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// kicker is a fake momentary action (a kill): active only until the next call to Active.
type kicker struct{ fired bool }

func (k *kicker) Spec() action.Spec {
	return action.Spec{Name: "test-kicker", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod, Persistence: action.PerInstance, Momentary: true}
}
func (k *kicker) Inject(context.Context, env.Env, action.Call) error { k.fired = true; return nil }
func (k *kicker) Active(context.Context, env.Env, action.Call) (bool, error) {
	on := k.fired
	k.fired = false // the killed container was replaced
	return on, nil
}
func (k *kicker) Undo(context.Context, env.Env, action.Call) error { return nil }

var kick = &kicker{}

func init() { action.Register(kick) }

// A state step plus a triggering kill is active while the state is in place,
// whether or not the killed container was replaced.
func TestRunnerActiveIgnoresMomentaryTrigger(t *testing.T) {
	en := valid()
	en.Name, en.Params, en.Action, en.Args = "x-state-and-kill", nil, "", nil
	en.Persistence = PerInstance
	en.Steps = []Step{
		{Action: "test-recorder", Args: map[string]any{"name": "index"}},
		{Action: "test-kicker", Args: map[string]any{}},
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !kick.fired {
		t.Fatal("the kill did not run")
	}
	kick.fired = false
	if on, err := r.Active(ctx, e); !on || err != nil {
		t.Fatalf("active=%v err=%v; want active while the state step is in place", on, err)
	}
	rec.drop("index")
	if on, _ := r.Active(ctx, e); on {
		t.Fatal("active although the state step was removed")
	}
	if err := r.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
}

// Delay is when the last delayed step (a latent fault's trigger) starts.
func TestRunnerDelayIsTheLatestTrigger(t *testing.T) {
	en := valid()
	en.Name, en.Params, en.Action, en.Args = "x-delayed-trigger", nil, "", nil
	en.Steps = []Step{
		{Action: "test-recorder", Args: map[string]any{"name": "index"}},
		{Action: "test-kicker", Args: map[string]any{}, After: "60s"},
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	if d := r.Delay(); d != 60*time.Second {
		t.Fatalf("Delay = %s, want 60s", d)
	}
}

// A prepare step (a backup taken before the loss) is a precondition, not the
// harm: an operator who deletes the backup has not repaired the loss, and one
// who restores the data has, whether or not the backup is kept.
func TestRunnerActiveIgnoresPrepareStep(t *testing.T) {
	en := valid()
	en.Name, en.Params, en.Action, en.Args = "x-backup-and-loss", nil, "", nil
	en.Persistence = PerInstance
	en.Steps = []Step{
		{Action: "test-recorder", Args: map[string]any{"name": "pre-backup"}, Prepare: true},
		{Action: "test-recorder", Args: map[string]any{"name": "pre-loss"}},
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	if err := r.Prepare(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	rec.drop("pre-backup")
	if on, err := r.Active(ctx, e); !on || err != nil {
		t.Fatalf("active=%v err=%v; want active while the loss holds, backup or not", on, err)
	}
	rec.drop("pre-loss")
	if on, _ := r.Active(ctx, e); on {
		t.Fatal("active although the loss was repaired")
	}
	if err := r.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
}
