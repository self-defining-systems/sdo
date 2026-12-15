package template

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// gate is a fake action whose Active blocks until released; appReader is one
// whose check reads the app.
type gate struct {
	mu      sync.Mutex
	entered chan struct{}
	release chan struct{}
}

func (g *gate) arm(entered, release chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.entered, g.release = entered, release
}

func (g *gate) Spec() action.Spec {
	return action.Spec{Name: "test-gate", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod, Persistence: action.PerInstance}
}
func (g *gate) Inject(context.Context, env.Env, action.Call) error { return nil }
func (g *gate) Active(context.Context, env.Env, action.Call) (bool, error) {
	g.mu.Lock()
	entered, release := g.entered, g.release
	g.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
		<-release
	}
	return true, nil
}
func (g *gate) Undo(context.Context, env.Env, action.Call) error { return nil }

type appReader struct{ gate }

func (*appReader) Spec() action.Spec {
	return action.Spec{Name: "test-app-reader", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod, Persistence: action.PerInstance, ActiveReadsApp: true}
}

var slow = &gate{}

func init() { action.Register(slow); action.Register(&appReader{}) }

func sampleRunner(t *testing.T, name string, steps []Step) *Runner {
	t.Helper()
	en := valid()
	en.Name, en.Params, en.Action, en.Args = name, nil, "", nil
	en.Persistence = PerInstance
	en.Steps = steps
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
	return r
}

// A sample makes Active's decision but reads without the runner's lock, so a
// slow read never holds up the run's own work on the fault; with the lock
// taken it skips instead of waiting.
func TestSampleActiveNeverHoldsTheLock(t *testing.T) {
	r := sampleRunner(t, "x-sample-slow", []Step{
		{Action: "test-recorder", Args: map[string]any{"name": "sampled"}},
		{Action: "test-gate", Args: map[string]any{}},
	})
	var _ fault.ActiveSampler = r
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	if _, err := r.SampleActive(ctx, e); !errors.Is(err, fault.ErrSampleBusy) {
		t.Fatalf("before inject: %v, want busy (no inject history)", err)
	}
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Undo(ctx, e) })
	if on, err := r.SampleActive(ctx, e); !on || err != nil {
		t.Fatalf("sample %v %v, want active", on, err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	slow.arm(entered, release)
	t.Cleanup(func() { slow.arm(nil, nil) })
	done := make(chan bool)
	go func() { on, _ := r.SampleActive(ctx, e); done <- on }()
	<-entered // the sample is mid-read
	locked := make(chan struct{})
	go func() { r.PulseEndedAt(e); close(locked) }() // takes r.mu, as Reapply does
	select {
	case <-locked:
	case <-time.After(5 * time.Second):
		close(release)
		<-done
		<-locked
		t.Fatal("the runner's lock was held through the sample's read")
	}
	close(release)
	if !<-done {
		t.Fatal("sample read inactive")
	}
	slow.arm(nil, nil)
	r.mu.Lock()
	_, err := r.SampleActive(ctx, e)
	r.mu.Unlock()
	if !errors.Is(err, fault.ErrSampleBusy) {
		t.Fatalf("with the lock taken: %v, want busy", err)
	}
	rec.drop("sampled")
	on, err := r.SampleActive(ctx, e)
	if want, _ := r.Active(ctx, e); on != want || err != nil || on {
		t.Fatalf("sample %v (%v), Active %v; want both inactive", on, err, want)
	}
}

// A fault with a step whose check reads the app is sampled, not skipped;
// ReadsApp names the step so the run can slow its cadence, and says the same
// for the bare instance (a composite member).
func TestReadsAppNamesAnAppReadingStep(t *testing.T) {
	r := sampleRunner(t, "x-sample-app", []Step{
		{Action: "test-recorder", Args: map[string]any{"name": "x"}},
		{Action: "test-app-reader", Args: map[string]any{}},
	})
	e := env.Env{Namespace: "n1"}
	if why := r.SampleSkip(e); why != "" {
		t.Fatalf("an app-reading fault is skipped: %q", why)
	}
	why := r.ReadsApp(e)
	if !strings.Contains(why, "step 2") || !strings.Contains(why, "test-app-reader") {
		t.Fatalf("reads app %q", why)
	}
	if got := ReadsApp(r.Instance(), "n1"); got != why {
		t.Fatalf("instance reads app %q, runner %q", got, why)
	}
	plain := sampleRunner(t, "x-sample-plain", []Step{{Action: "test-recorder", Args: map[string]any{"name": "y"}}})
	if why := plain.ReadsApp(e); why != "" {
		t.Fatalf("reads app %q for a cluster-only check", why)
	}
	if why := plain.SampleSkip(e); why != "" {
		t.Fatalf("skip %q for a cluster-only check", why)
	}
}
