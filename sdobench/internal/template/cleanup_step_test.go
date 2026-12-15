package template

import (
	"context"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// cleanupEntryYAML: the documented cleanup step (statement 'true', check
// 'echo 1', undo the cleanup) before a real state step.
const cleanupEntryYAML = `name: x-cleanup-then-state
description: d
why: w
fault_type: wrong
location: data
trigger: immediate
persistence: per-artifact
family: bad-change
content: hand-written
match: {kind: dependency, id: "dependency:sts/db:5432"}
steps:
  - action: store-statement
    args: {workload: "{{target.workload}}", protocol: postgres, database: app, statement: 'true', check: 'echo 1', undo: "CLEANUP it"}
  - action: store-statement
    args: {workload: "{{target.workload}}", protocol: postgres, database: app, statement: "BREAK it", undo: "FIX it", check: "CHECK it"}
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

// The cleanup step is not fault state: a correct undo reads no residue (a
// lane's post-run safety check read such entries as never undone), the
// cleanup still runs on undo, and the repair rule reads the state step.
func TestCleanupStepIsNotResidue(t *testing.T) {
	en, err := Parse([]byte(cleanupEntryYAML))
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
	sim := dbWorld()
	sim.Handlers = append([]conformance.Handler{func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		if name != "kubectl" || !strings.Contains(line, " exec db-0 ") {
			return nil, nil, false
		}
		switch {
		case strings.Contains(line, "echo 1"):
			return []byte("1\n"), nil, true
		case strings.Contains(line, "CLEANUP "):
			s.Extra["cleaned"] = "1"
			return nil, nil, true
		case strings.HasSuffix(strings.TrimSpace(line), "true"):
			return nil, nil, true
		}
		return nil, nil, false
	}}, sim.Handlers...)
	e := takeEnv(sim)
	e.StateDir = t.TempDir()
	ctx := context.Background()
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if on, err := r.Active(ctx, e); err != nil || !on {
		t.Fatalf("after inject: active=%v %v", on, err)
	}
	if on, err := fault.Residue(ctx, r, e); err != nil || !on {
		t.Fatalf("after inject: residue=%v %v", on, err)
	}
	// the operator's repair: the state step is gone, the fault is repaired
	delete(sim.Extra, "broken")
	if on, err := r.Active(ctx, e); err != nil || on {
		t.Fatalf("repaired: active=%v %v, want false", on, err)
	}
	if err := r.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	if sim.Extra["cleaned"] != "1" {
		t.Fatal("the cleanup step's undo did not run")
	}
	for who, x := range map[string]*Runner{"the undoing process": r, "a separate process": mustFault(t, in)} {
		if on, err := fault.Residue(ctx, x, e); err != nil || on {
			t.Errorf("%s after a correct undo: residue=%v %v, want false (the cleanup step's check is a constant)", who, on, err)
		}
	}
}

func mustFault(t *testing.T, in Instance) *Runner {
	t.Helper()
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The note for targets already at their pre-fault state says what still ran.
func TestPreFaultNoteNamesWhatStillRan(t *testing.T) {
	tg := []string{"svc/x"}
	if got := preFaultNote(tg, nil, nil); got != "undo skipped: target already at pre-fault state (svc/x)" {
		t.Errorf("nothing ran: %q", got)
	}
	got := preFaultNote(tg, nil, []string{"step 1 (store-statement)"})
	if strings.HasPrefix(got, "undo skipped") || !strings.Contains(got, "nothing restored") || !strings.Contains(got, "step 1 (store-statement)") {
		t.Errorf("a cleanup ran: %q", got)
	}
	got = preFaultNote(tg, []string{"deploy/rate"}, nil)
	if got != "undo: target already at pre-fault state (svc/x); nothing restored; restarted deploy/rate: its pods started before the restore" {
		t.Errorf("a restart: %q", got)
	}
}
