package template

import (
	"context"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// Residue is the read after an undo: any step still in place is leftover
// state, although Active (the repair rule: every step in effect) reads false.
func TestRunnerResidueActiveOneImmediateStepLeft(t *testing.T) {
	fresh := liveEntry(t, "x-residue")
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	r := fresh()
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := r.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	for who, x := range map[string]*Runner{"the undoing process": r, "a separate process": fresh()} {
		if on, err := fault.Residue(ctx, x, e); err != nil || on {
			t.Fatalf("%s after a complete undo: residue=%v err=%v, want false", who, on, err)
		}
	}
	// an undo that silently left one immediate step in place
	if err := rec.Inject(ctx, e, action.Call{Args: action.Args{"name": "x-residue-job"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.drop("x-residue-job") })
	for who, x := range map[string]*Runner{"the undoing process": r, "a separate process": fresh()} {
		if on, _ := x.Active(ctx, e); on {
			t.Fatalf("%s: Active (the repair rule) reads one of two steps as active", who)
		}
		if on, err := fault.Residue(ctx, x, e); err != nil || !on {
			t.Errorf("%s with one step left after undo: residue=%v err=%v, want true", who, on, err)
		}
	}
}

// inProc is a fake in-process action (a traffic surge): its state lives in the
// process that injected it, so another process always reads it as off.
type inProc struct{ on map[string]bool }

func (p *inProc) Spec() action.Spec {
	return action.Spec{Name: "test-inproc", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod,
		Persistence: action.PerInstance, InProcess: true}
}
func (p *inProc) Inject(_ context.Context, e env.Env, _ action.Call) error {
	p.on[e.StateDir] = true
	return nil
}
func (p *inProc) Active(_ context.Context, e env.Env, _ action.Call) (bool, error) {
	return p.on[e.StateDir], nil
}
func (p *inProc) Undo(_ context.Context, e env.Env, _ action.Call) error {
	delete(p.on, e.StateDir)
	return nil
}

var inproc = &inProc{on: map[string]bool{}}

func init() { action.Register(inproc) }

// A cross-process read cannot see an in-process step: it is skipped, not read
// as off, so the cluster state decides.
func TestRunnerLiveActiveSkipsInProcessSteps(t *testing.T) {
	en := valid()
	en.Name, en.Params, en.Action, en.Args = "x-live-inproc", nil, "", nil
	en.Persistence = PerInstance
	en.Steps = []Step{
		{Action: "test-recorder", Args: map[string]any{"name": "x-live-inproc-config"}},
		{Action: "test-inproc", Args: map[string]any{}},
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	if err := rec.Inject(ctx, e, action.Call{Args: action.Args{"name": "x-live-inproc-config"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.drop("x-live-inproc-config") })
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	// the in-process step is off here (another process injected it)
	if on, err := r.Active(ctx, e); err != nil || !on {
		t.Fatalf("cluster step in place, in-process step unknown: active=%v err=%v, want true", on, err)
	}
	rec.drop("x-live-inproc-config")
	if on, err := r.Active(ctx, e); err != nil || on {
		t.Fatalf("cluster step gone: active=%v err=%v, want false", on, err)
	}
}
