package run

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// fakeFault is a fault whose state the test controls.
type fakeFault struct {
	mu        sync.Mutex
	persist   fault.Persistence
	active    bool
	injectErr error
	injects   int
}

func (f *fakeFault) Name() string                        { return "fake" }
func (f *fakeFault) Family() fault.Family                { return fault.Environment }
func (f *fakeFault) Describe() string                    { return "" }
func (f *fakeFault) Persistence() fault.Persistence      { return f.persist }
func (f *fakeFault) LegitimateRemovals() []string        { return nil }
func (f *fakeFault) Undo(context.Context, env.Env) error { return nil }
func (f *fakeFault) Active(context.Context, env.Env) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active, nil
}
func (f *fakeFault) Inject(context.Context, env.Env) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.injects++
	if f.injectErr == nil {
		f.active = true
	}
	return f.injectErr
}

func newKeeper(f fault.Fault) *keeper {
	return &keeper{f: f, log: func(string, ...any) {}}
}

func TestKeeperReappliesPerWorkloadFaultAndRecordsIt(t *testing.T) {
	f := &fakeFault{persist: fault.PerWorkload}
	k := newKeeper(f)
	k.tick(context.Background()) // inactive: put back
	k.tick(context.Background()) // active: nothing
	if f.injects != 1 || len(k.list) != 1 || k.list[0].At.IsZero() || k.list[0].Error != "" {
		t.Fatalf("injects=%d list=%+v", f.injects, k.list)
	}
}

func TestKeeperLeavesOtherPersistenceAlone(t *testing.T) {
	for _, p := range []fault.Persistence{fault.PerInstance, fault.PerArtifact} {
		f := &fakeFault{persist: p}
		k := newKeeper(f)
		k.tick(context.Background())
		if f.injects != 0 || len(k.list) != 0 {
			t.Errorf("%s: injects=%d", p, f.injects)
		}
	}
}

func TestKeeperRecordsFailuresButNotMissingTargets(t *testing.T) {
	f := &fakeFault{persist: fault.PerWorkload, injectErr: fault.ErrNoTarget}
	k := newKeeper(f)
	k.tick(context.Background())
	if len(k.list) != 0 {
		t.Fatalf("a pod that is not up yet is retried silently: %+v", k.list)
	}
	f.injectErr = errors.New("boom")
	k.tick(context.Background())
	if len(k.list) != 1 || k.list[0].Error == "" {
		t.Fatalf("%+v", k.list)
	}
}

// downFault is a per-workload fault whose target never runs (crash-looping).
type downFault struct{ fakeFault }

func (d *downFault) Inject(context.Context, env.Env) error { return fault.ErrNoTarget }

// A per-workload fault whose target is down at the end of the window cannot
// be read: that is not "vanished" (smoke run 1, hotel dependency-unreachable).
func TestFinalActiveTargetDownIsUnknownNotVanished(t *testing.T) {
	old := settleMax
	settleMax = 3 * time.Second
	defer func() { settleMax = old }()
	k := newKeeper(&downFault{fakeFault{persist: fault.PerWorkload}})
	if on, err := k.finalActive(context.Background(), settleMax); on || !errors.Is(err, errTargetDown) {
		t.Fatalf("on=%v err=%v, want errTargetDown", on, err)
	}
}

func TestFinalActiveGivesPerWorkloadFaultTimeToComeBack(t *testing.T) {
	f := &fakeFault{persist: fault.PerWorkload}
	k := newKeeper(f)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if on, err := k.finalActive(ctx, settleMax); err != nil || !on {
		t.Fatalf("on=%v err=%v", on, err)
	}
	// A per-artifact fault that is gone is simply gone (a rollback).
	g := &fakeFault{persist: fault.PerArtifact}
	if on, err := newKeeper(g).finalActive(ctx, settleMax); err != nil || on || g.injects != 0 {
		t.Fatalf("on=%v err=%v injects=%d", on, err, g.injects)
	}
}
