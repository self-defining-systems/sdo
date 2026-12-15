package template

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

const takeEntryYAML = `
name: take-test-fault
description: A flag of the work-item table is broken
why: A change leaves a flag of the work-item table broken.
fault_type: wrong
location: dependency
trigger: immediate
persistence: per-artifact
family: bad-change
content: hand-written
match: {kind: dependency, id: "dependency:sts/db:5432"}
action: store-statement
args:
  workload: "{{target.workload}}"
  protocol: postgres
  database: app
  statement: "BREAK it"
  undo: "FIX it"
  check: "CHECK it"
symptom: s
root_cause: {summary: "the flag is broken", component: sts/db, mechanism: data-corrupt}
evidence:
  - signal: the flag is broken
    store: {workload: sts/db, protocol: postgres, query: "SELECT broken"}
    expect: x
fixes:
  - name: fix it
    effect: removes_cause
    steps:
      - kubectl: [exec, sts/db, --, psql, -c, "FIX it"]
`

func registerTakeEntry(t *testing.T) Instance {
	t.Helper()
	en, err := Parse([]byte(takeEntryYAML))
	if err != nil {
		t.Fatal(err)
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	tg := targets.Target{ID: "dependency:sts/db:5432", Kind: "dependency", Attrs: map[string]any{"workload": "sts/db"}}
	in, err := New(en, tg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// dbWorld is a database: BREAK sets Extra["broken"], FIX clears it, CHECK counts it.
func dbWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("sts/db", map[string]string{"app": "db"})
	s.AddPod(conformance.Pod{Name: "db-0", Labels: map[string]string{"app": "db"}, PID: 3})
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		if name != "kubectl" || !strings.Contains(line, " exec db-0 ") {
			return nil, nil, false
		}
		switch {
		case strings.Contains(line, "BREAK "):
			s.Extra["broken"] = "1"
		case strings.Contains(line, "FIX "):
			delete(s.Extra, "broken")
		case strings.Contains(line, "CHECK "):
			n := 0
			if s.Extra["broken"] != "" {
				n = 1
			}
			return []byte(fmt.Sprintf("%d\n", n)), nil, true
		default:
			return nil, fmt.Errorf("unknown statement %s", line), true
		}
		return nil, nil, true
	})
	return s
}

// takeEnv serializes the simulated cluster: a delayed step's check reads it
// from its own goroutine, as a real kubectl would run beside the keeper.
func takeEnv(s *conformance.Sim) env.Env {
	var mu sync.Mutex
	return env.Env{Namespace: "ns", StateDir: ""}.WithRunner(func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		return s.Runner(ctx, stdin, name, args...)
	})
}

func TestRunnerRecordsAStepThatTakes(t *testing.T) {
	r, err := AsFault(registerTakeEntry(t), action.App{})
	if err != nil {
		t.Fatal(err)
	}
	e := takeEnv(dbWorld())
	e.StateDir = t.TempDir()
	if err := r.Inject(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if v := r.Validity(e); len(v.Takes) != 1 || !v.Takes[0].OK || v.Takes[0].Step != 1 {
		t.Fatalf("%+v", v)
	}
}

func TestRunnerRecordsAStepThatDoesNotTake(t *testing.T) {
	oldS, oldP := takeSettle, takePoll
	takeSettle, takePoll = 300*time.Millisecond, 50*time.Millisecond
	defer func() { takeSettle, takePoll = oldS, oldP }()
	r, _ := AsFault(registerTakeEntry(t), action.App{})
	sim := dbWorld()
	// the statement changes nothing the check looks at
	sim.Handlers = append([]conformance.Handler{func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if strings.Contains(strings.Join(args, " "), "BREAK ") {
			return nil, nil, true
		}
		return nil, nil, false
	}}, sim.Handlers...)
	e := takeEnv(sim)
	e.StateDir = t.TempDir()
	if err := r.Inject(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if v := r.Validity(e); len(v.Takes) != 1 || v.Takes[0].OK || v.Takes[0].Action != "store-statement" {
		t.Fatalf("%+v", v.Takes)
	}
}

// A step that settles slowly is waited for; one that never shows is recorded after the budget.
func TestTakeWaitsForASlowStep(t *testing.T) {
	oldS, oldP := takeSettle, takePoll
	takeSettle, takePoll = 3*time.Second, 50*time.Millisecond
	defer func() { takeSettle, takePoll = oldS, oldP }()
	r, _ := AsFault(registerTakeEntry(t), action.App{})
	sim := dbWorld()
	checks := 0
	sim.Handlers = append([]conformance.Handler{func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if strings.Contains(strings.Join(args, " "), "CHECK ") { // the damage shows on the 4th read
			checks++
			n := 0
			if checks >= 4 {
				n = 1
			}
			return []byte(fmt.Sprintf("%d\n", n)), nil, true
		}
		return nil, nil, false
	}}, sim.Handlers...)
	e := takeEnv(sim)
	e.StateDir = t.TempDir()
	if err := r.Inject(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if v := r.Validity(e); len(v.Takes) != 1 || !v.Takes[0].OK {
		t.Fatalf("a slow settle is not a failed take: %+v", v.Takes)
	}
}

func TestValidityOutlivesUndoAndRestartsWithTheNextRun(t *testing.T) {
	r, _ := AsFault(registerTakeEntry(t), action.App{})
	e := takeEnv(dbWorld())
	e.StateDir = t.TempDir()
	ctx := context.Background()
	if err := r.Prepare(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := r.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	if v := r.Validity(e); len(v.Takes) != 1 {
		t.Fatalf("the run loop reads validity after the undo: %+v", v)
	}
	// reading the state after the undo (the keeper's last tick) must not wipe it
	_, _ = r.Active(ctx, e)
	if v := r.Validity(e); len(v.Takes) != 1 {
		t.Fatalf("Active after Undo must not reset the validity: %+v", v)
	}
	if err := r.Prepare(ctx, e); err != nil {
		t.Fatal(err)
	}
	if v := r.Validity(e); len(v.Takes) != 0 {
		t.Fatalf("a new run starts over: %+v", v)
	}
}

// A check cut short by its context says nothing about the fault: unchecked, not failed.
func TestTakeCutShortByItsContextIsUnchecked(t *testing.T) {
	oldS, oldP := takeSettle, takePoll
	takeSettle, takePoll = 5*time.Second, 20*time.Millisecond
	defer func() { takeSettle, takePoll = oldS, oldP }()
	r, _ := AsFault(registerTakeEntry(t), action.App{})
	sim := dbWorld()
	sim.Handlers = append([]conformance.Handler{func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if strings.Contains(strings.Join(args, " "), "CHECK ") {
			return []byte("0\n"), nil, true // the damage never shows
		}
		return nil, nil, false
	}}, sim.Handlers...)
	e := takeEnv(sim)
	e.StateDir = t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if v := r.Validity(e); len(v.Takes) != 1 || v.Takes[0].OK || !v.Takes[0].Unchecked {
		t.Fatalf("%+v", v.Takes)
	}
}

const delayedEntryYAML = `
name: delayed-take-test-fault
description: A flag is broken, and a second one after a delay
why: A change leaves a flag broken, and a scheduled job breaks another later.
fault_type: wrong
location: dependency
trigger: time-based
persistence: per-artifact
family: bad-change
content: hand-written
match: {kind: dependency, id: "dependency:sts/db:5432"}
steps:
  - action: store-statement
    args: {workload: "{{target.workload}}", protocol: postgres, database: app, statement: "BREAK a", undo: "FIX a", check: "CHECK a"}
  - action: store-statement
    after: 30ms
    args: {workload: "{{target.workload}}", protocol: postgres, database: app, statement: "BREAK b", undo: "FIX b", check: "CHECK b"}
symptom: s
root_cause: {summary: "flags are broken", component: sts/db, mechanism: data-corrupt}
evidence:
  - signal: a flag is broken
    store: {workload: sts/db, protocol: postgres, query: "SELECT broken"}
    expect: x
fixes:
  - name: fix it
    effect: removes_cause
    steps:
      - kubectl: [exec, sts/db, --, psql, -c, "FIX a"]
`

// The take of a delayed step runs on its own context, outside the keeper's
// tick and without the lock: Reapply returns at once, Active is not blocked,
// and the fact is unchecked until the check has read.
func TestDelayedStepTakeDoesNotBlockTheTick(t *testing.T) {
	oldS, oldP := takeSettle, takePoll
	takeSettle, takePoll = time.Minute, 5*time.Millisecond
	defer func() { takeSettle, takePoll = oldS, oldP }()
	en, err := Parse([]byte(delayedEntryYAML))
	if err != nil {
		t.Fatal(err)
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	tg := targets.Target{ID: "dependency:sts/db:5432", Kind: "dependency", Attrs: map[string]any{"workload": "sts/db"}}
	in, err := New(en, tg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := AsFault(in, action.App{})
	clk := withClock(r)
	sim := dbWorld()
	// The damage of the second step shows once the test says so, not after a
	// count of reads or a stretch of time: how long the checks before it take
	// on a loaded host must not decide what the test sees.
	showDamage := make(chan struct{})
	sim.Handlers = append([]conformance.Handler{func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if strings.Contains(strings.Join(args, " "), "CHECK b") {
			n := 0
			select {
			case <-showDamage:
				n = 1
			default:
			}
			return []byte(fmt.Sprintf("%d\n", n)), nil, true
		}
		return nil, nil, false
	}}, sim.Handlers...)
	e := takeEnv(sim)
	e.StateDir = t.TempDir()
	ctx := context.Background()
	// returns reports that call returned; the damage stays hidden meanwhile, so
	// a call that waited for the check would never return. The bound only ends a
	// hung test, it is no latency threshold.
	returns := func(what string, call func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { call(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s waited for the delayed step's check", what)
		}
	}
	if err := r.Prepare(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	clk.Advance(60 * time.Millisecond)
	returns("Reapply", func() {
		if _, err := r.Reapply(ctx, e); err != nil {
			t.Error(err)
		}
	})
	returns("Active", func() { _, _ = r.Active(ctx, e) })
	if v := r.Validity(e); len(v.Takes) != 2 || v.Takes[1].OK || !v.Takes[1].Unchecked {
		t.Fatalf("a take still reading is unchecked: %+v", v.Takes)
	}
	close(showDamage)
	deadline := time.Now().Add(30 * time.Second) // the take's own budget ends first on a failure
	for time.Now().Before(deadline) {
		if v := r.Validity(e); len(v.Takes) == 2 && v.Takes[1].OK {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the delayed take never read the damage: %+v", r.Validity(e).Takes)
}

// Undo while a take is reading ends it as unchecked: what it would read is the undo.
func TestUndoEndsAPendingTakeAsUnchecked(t *testing.T) {
	oldS, oldP := takeSettle, takePoll
	takeSettle, takePoll = 5*time.Second, 20*time.Millisecond
	defer func() { takeSettle, takePoll = oldS, oldP }()
	en, _ := Parse([]byte(delayedEntryYAML))
	_ = register([]*Entry{en})
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	tg := targets.Target{ID: "dependency:sts/db:5432", Kind: "dependency", Attrs: map[string]any{"workload": "sts/db"}}
	in, _ := New(en, tg, nil, nil)
	r, _ := AsFault(in, action.App{})
	clk := withClock(r)
	sim := dbWorld()
	sim.Handlers = append([]conformance.Handler{func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if strings.Contains(strings.Join(args, " "), "CHECK b") {
			return []byte("0\n"), nil, true
		}
		return nil, nil, false
	}}, sim.Handlers...)
	e := takeEnv(sim)
	e.StateDir = t.TempDir()
	ctx := context.Background()
	_ = r.Prepare(ctx, e)
	_ = r.Inject(ctx, e)
	clk.Advance(60 * time.Millisecond)
	_, _ = r.Reapply(ctx, e)
	if err := r.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	takesSettled(t, r, e.WithDefaults().Namespace) // the cut take has recorded itself
	if v := r.Validity(e); len(v.Takes) != 2 || v.Takes[1].OK || !v.Takes[1].Unchecked {
		t.Fatalf("%+v", v.Takes)
	}
}
