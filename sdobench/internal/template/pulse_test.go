package template

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// fakeClock is a Runner's clock a test moves by hand: a step is due or over
// when the test says so, not when a loaded host happens to get to it.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// withClock puts r on a fake clock.
func withClock(r *Runner) *fakeClock {
	c := newFakeClock()
	r.clock = c.Now
	return c
}

// takesSettled waits until no take of ns is still reading (an event, not a
// stretch of time; the bound only ends a hung test).
func takesSettled(t *testing.T, r *Runner, ns string) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		r.mu.Lock()
		n := len(r.pending[ns])
		r.mu.Unlock()
		if n == 0 {
			return
		}
	}
	t.Fatal("a take never finished")
}

// pulseEntry is a metastable shape: a steady misconfiguration step, then a
// pulse that starts delay_s after the inject and lasts pulse_s.
func pulseEntry(name string) *Entry {
	en := valid()
	en.Name, en.Action, en.Args = name, "", nil
	en.Persistence = PerArtifact
	en.Params = []Param{
		{Name: "pulse_s", Help: "h", Default: 1, Min: 0.2, Max: 60, Strength: "higher"},
		{Name: "delay_s", Help: "h", Default: 0.5, Min: 0, Max: 120},
	}
	en.Steps = []Step{
		{Action: "test-recorder", Args: map[string]any{"name": name + "-config"}},
		{Action: "test-recorder", Args: map[string]any{"name": name + "-pulse"}, After: "{{param.delay_s}}s", For: "{{param.pulse_s}}s"},
	}
	return en
}

func pulseInstance(t *testing.T, en *Entry, params map[string]float64) *Runner {
	t.Helper()
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	in, err := New(en, target(t, "link:web->db:5432"), params, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPulseStepValidation(t *testing.T) {
	if err := pulseEntry("p-ok").Validate(); err != nil {
		t.Fatalf("a pulse entry: %v", err)
	}
	cases := map[string]func(*Entry){
		"bad for":               func(e *Entry) { e.Steps[1].For = "briefly" },
		"zero for":              func(e *Entry) { e.Steps[1].For = "0s" },
		"for on a prepare step": func(e *Entry) { e.Steps[0].Prepare, e.Steps[0].For = true, "5s" },
		"every step is a pulse": func(e *Entry) { e.Steps[0].For = "5s" },
		"only prepare and pulse steps": func(e *Entry) {
			e.Steps[0].Prepare = true // nothing stays but the precondition
		},
		"for range reaches zero":  func(e *Entry) { e.Params[0].Min = 0 },
		"after param undeclared":  func(e *Entry) { e.Steps[1].After = "{{param.later}}s" },
		"for param undeclared":    func(e *Entry) { e.Steps[1].For = "{{param.longer}}s" },
		"after is not a duration": func(e *Entry) { e.Steps[1].After = "{{param.delay_s}}" }, // "0.5" has no unit
	}
	for name, mutate := range cases {
		en := pulseEntry("p-bad")
		mutate(en)
		if err := en.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// a parameter bound only through after/for still counts as bound
	en := pulseEntry("p-bound")
	en.Params = append(en.Params, Param{Name: "unused", Help: "h", Min: 0, Max: 1})
	if err := en.Validate(); err == nil || !strings.Contains(err.Error(), "unused") {
		t.Errorf("an unbound parameter: %v", err)
	}
}

func TestPulseTimingFollowsTheParameters(t *testing.T) {
	r := pulseInstance(t, pulseEntry("p-timing"), map[string]float64{"pulse_s": 20, "delay_s": 30})
	if d := r.Delay(); d != 30*time.Second {
		t.Errorf("Delay = %s, want 30s (the pulse starts)", d)
	}
	if d := r.PulseEnd(); d != 50*time.Second {
		t.Errorf("PulseEnd = %s, want 50s (delay + pulse)", d)
	}
	plain := valid()
	plain.Name = "p-none"
	r = pulseInstance(t, plain, nil)
	if d := r.PulseEnd(); d != 0 {
		t.Errorf("an entry without a pulse has PulseEnd %s", d)
	}
}

func TestPulseEndsAndStaysEnded(t *testing.T) {
	r := pulseInstance(t, pulseEntry("p-run"), map[string]float64{"pulse_s": 0.4, "delay_s": 0.2})
	clk := withClock(r)
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	on := func(n string) bool { rec.mu.Lock(); defer rec.mu.Unlock(); return rec.on["p-run-"+n] }
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !on("config") || on("pulse") {
		t.Fatalf("after inject: config=%v pulse=%v; the pulse must wait for its delay", on("config"), on("pulse"))
	}
	clk.Advance(250 * time.Millisecond)
	if _, err := r.Reapply(ctx, e); err != nil || !on("pulse") {
		t.Fatalf("pulse due: on=%v err=%v", on("pulse"), err)
	}
	if active, _ := r.Active(ctx, e); !active {
		t.Fatal("not active during the pulse")
	}
	clk.Advance(450 * time.Millisecond)
	acted, err := r.Reapply(ctx, e)
	if err != nil || on("pulse") {
		t.Fatalf("pulse over: on=%v err=%v; Reapply must undo it", on("pulse"), err)
	}
	if acted {
		t.Fatal("ending a pulse is not a re-apply of the fault")
	}
	if !on("config") {
		t.Fatal("the pulse's end took the steady step with it")
	}
	if active, _ := r.Active(ctx, e); !active {
		t.Fatal("after the pulse the fault (its steady step) must stay active; an ended pulse is not required")
	}
	for i := 0; i < 3; i++ {
		if _, err := r.Reapply(ctx, e); err != nil || on("pulse") {
			t.Fatalf("an ended pulse came back: on=%v err=%v", on("pulse"), err)
		}
	}
	if err := r.Undo(ctx, e); err != nil || on("config") || on("pulse") {
		t.Fatalf("undo: config=%v pulse=%v err=%v", on("config"), on("pulse"), err)
	}
}

// blind is an action whose check never reads the damage.
type blind struct{}

func (blind) Spec() action.Spec {
	return action.Spec{Name: "test-blind", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod, Persistence: action.PerInstance}
}
func (blind) Inject(context.Context, env.Env, action.Call) error         { return nil }
func (blind) Active(context.Context, env.Env, action.Call) (bool, error) { return false, nil }
func (blind) Undo(context.Context, env.Env, action.Call) error           { return nil }

func init() { action.Register(blind{}) }

// A pulse that ends while its take is still reading is unchecked, never a failed take:
// the check would read the undo.
func TestPulseEndCutsItsTakeShortAsUnchecked(t *testing.T) {
	en := pulseEntry("p-take")
	en.Params = nil
	en.Steps[1] = Step{Action: "test-blind", After: "100ms", For: "300ms"}
	r := pulseInstance(t, en, nil)
	oldSettle, oldPoll := takeSettle, takePoll
	takeSettle, takePoll = 30*time.Second, 50*time.Millisecond
	t.Cleanup(func() { takeSettle, takePoll = oldSettle, oldPoll })
	clk := withClock(r)
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	clk.Advance(150 * time.Millisecond) // the pulse runs from 100 ms to 400 ms
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	clk.Advance(300 * time.Millisecond)
	if _, err := r.Reapply(ctx, e); err != nil { // the pulse is over: it ends, and its take with it
		t.Fatal(err)
	}
	takesSettled(t, r, e.WithDefaults().Namespace)
	takes := r.Validity(e).Takes
	if len(takes) != 2 || !takes[1].Unchecked || takes[1].OK {
		t.Fatalf("the pulse's take should be unchecked once the pulse ended: %+v", takes)
	}
}

// The documented shape of a metastable family (docs/templates.md): a steady
// misconfiguration and a load burst that starts after a delay and ends on its own.
const metastableYAML = `
name: retry-amplifier-with-load-pulse
description: A client timeout is cut to a tiny value, then a load burst arrives and ends; the retries it caused keep the service overloaded after the burst
why: "A tuning change makes clients give up and retry almost at once. The system copes until a short surge pushes it past capacity, and the retries then hold it there after the surge is gone."
fault_type: slow
location: config
trigger: time-based
persistence: per-artifact
family: bad-change
content: mechanical
match:
  kind: config
  attrs: {looks_like: duration, source: literal, workload: "*", container: "*", name: "*"}
params:
  - {name: value_ms, unit: ms, help: the new timeout, default: 2, min: 1, max: 100, integer: true, strength: lower}
  - {name: burst_rate, unit: req/s, help: extra requests per second during the burst, default: 100, min: 10, max: 1000}
  - {name: burst_s, unit: s, help: how long the burst lasts, default: 20, min: 5, max: 120}
  - {name: delay_s, unit: s, help: how long after the inject the burst starts, default: 15, min: 0, max: 120}
steps:
  - action: patch-field
    args:
      object: "{{target.workload}}"
      path: "/spec/template/spec/containers/name={{target.container}}/env/name={{target.name}}/value"
      value: "{{param.value_ms}}ms"
      wait_rollout: true
  - action: load-shape
    args: {rate: "{{param.burst_rate}}"}
    after: "{{param.delay_s}}s"
    for: "{{param.burst_s}}s"
symptom: Requests fail or time out during the burst and keep failing after it ended
root_cause:
  summary: "The timeout {{target.name}} of {{target.workload}} was cut to {{param.value_ms}}ms and a burst tipped the service into a retry storm"
  component: "{{target.workload}}"
  mechanism: config-value-wrong
evidence:
  - signal: "Workload {{target.workload}} runs with {{target.name}}={{param.value_ms}}ms"
    kubectl: [get, "{{target.workload}}", -o, 'jsonpath={.spec.template.spec.containers[?(@.name=="{{target.container}}")].env[?(@.name=="{{target.name}}")].value}']
    expect: '^{{param.value_ms}}ms$'
fixes:
  - name: "Roll {{target.workload}} back to the previous revision"
    effect: removes_cause
    steps:
      - kubectl: [rollout, undo, "{{target.workload}}"]
legitimate_removals: [Restore the timeout]
`

func TestMetastableFamilyShapeIsValid(t *testing.T) {
	en, err := Parse([]byte(metastableYAML))
	if err != nil {
		t.Fatal(err)
	}
	if err := en.Validate(); err != nil {
		t.Fatalf("the documented metastable entry: %v", err)
	}
	if d, p := en.Delay(), en.PulseEnd(); d != 15*time.Second || p != 35*time.Second {
		t.Errorf("defaults: Delay %s, PulseEnd %s; want 15s and 35s", d, p)
	}
	if p := en.PulseEndFor(map[string]float64{"delay_s": 30, "burst_s": 60}); p != 90*time.Second {
		t.Errorf("PulseEndFor = %s, want 90s", p)
	}
}

// edited is an action that is applied once and then reports that someone else changed it.
type edited struct{}

var editedCalls int

func (edited) Spec() action.Spec {
	return action.Spec{Name: "test-edited", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod, Persistence: action.PerInstance}
}
func (edited) Inject(context.Context, env.Env, action.Call) error {
	editedCalls++
	if editedCalls > 1 {
		return fmt.Errorf("object changed: %w", action.ErrOperatorActed)
	}
	return nil
}
func (edited) Active(context.Context, env.Env, action.Call) (bool, error) { return false, nil }
func (edited) Undo(context.Context, env.Env, action.Call) error           { return nil }

func init() { action.Register(edited{}) }

// A step whose object an operator changed is not applied again: Reapply stops
// at the first "operator acted" answer, is not an error, and does not count as a re-apply.
func TestReapplyLeavesAStepAnOperatorChanged(t *testing.T) {
	en := pulseEntry("p-edited")
	en.Params = nil
	en.Steps[1] = Step{Action: "test-edited", After: "100ms"}
	r := pulseInstance(t, en, nil)
	editedCalls = 0
	clk := withClock(r)
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	t.Cleanup(func() { _ = r.Undo(ctx, e) }) // ends the step's take, which never sees the damage
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	clk.Advance(150 * time.Millisecond)
	if acted, err := r.Reapply(ctx, e); err != nil || !acted || editedCalls != 1 {
		t.Fatalf("first apply of the delayed step: acted=%v err=%v calls=%d", acted, err, editedCalls)
	}
	if acted, err := r.Reapply(ctx, e); err != nil || acted || editedCalls != 2 {
		t.Fatalf("the operator's change: acted=%v err=%v calls=%d; want no error and no re-apply", acted, err, editedCalls)
	}
	for i := 0; i < 3; i++ {
		if _, err := r.Reapply(ctx, e); err != nil || editedCalls != 2 {
			t.Fatalf("the step was applied again: err=%v calls=%d", err, editedCalls)
		}
	}
}

// A pulse that never ran (the keeper came late) is recorded as an unchecked take,
// so the run is not silently a run without a pulse.
func TestPulseThatNeverRanLeavesAnUncheckedTake(t *testing.T) {
	r := pulseInstance(t, pulseEntry("p-late"), map[string]float64{"pulse_s": 0.2, "delay_s": 0.05})
	clk := withClock(r)
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	clk.Advance(400 * time.Millisecond) // the whole pulse passes before the first tick
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	if rec.isOn("p-late-pulse") {
		t.Fatal("a pulse whose time was up was started")
	}
	var got *fault.TakeFact
	for _, f := range r.Validity(e).Takes {
		if f.Step == 2 {
			got = &f
		}
	}
	if got == nil || !got.Unchecked || got.OK {
		t.Fatalf("take of the pulse that never ran: %+v", got)
	}
}

// The runner stamps when it really undid the pulse, which a late keeper tick
// puts after the nominal end; the run judges from the later of the two.
func TestPulseEndedAtIsTheRealisedUndo(t *testing.T) {
	r := pulseInstance(t, pulseEntry("p-real"), map[string]float64{"pulse_s": 0.2, "delay_s": 0.05})
	clk := withClock(r)
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	start := clk.Now()
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !r.PulseEndedAt(e).IsZero() {
		t.Fatal("PulseEndedAt before any pulse ended")
	}
	clk.Advance(120 * time.Millisecond)
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	clk.Advance(500 * time.Millisecond) // a late tick: the nominal end was 250 ms in
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	at := r.PulseEndedAt(e)
	if at.Sub(start) != 620*time.Millisecond {
		t.Fatalf("PulseEndedAt %s after the inject, want the late tick's time (620 ms)", at.Sub(start))
	}
}
