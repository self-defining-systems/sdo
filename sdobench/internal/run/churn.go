package run

import (
	"context"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/churn"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
)

// Churn turns on background churn: every measured run (noop, control and
// operator runs alike; not screening or warm-up runs) gets one or two
// ordinary operations (internal/churn) at random times inside the window,
// drawn from the seed and the fault's ID, so an operator run and its noop run
// or control with the same seed churn alike.
type Churn struct {
	Kinds  []churn.Kind // default: every kind
	Policy churn.Policy
}

// churnSpan is where in the window churn may fire, as shares of the window:
// late enough that the fault is in place, early enough that its effect is
// seen before the window ends.
const churnFrom, churnTo = 0.1, 0.6

// churnFold: changes of a churned workload up to this long after its action
// ended are the action's (a rollout's last pods, a scale-back).
const churnFold = 15 * time.Second

// ChurnRecord is the churn of one run.
type ChurnRecord struct {
	Kinds     []churn.Kind   `json:"kinds"`
	Workloads []string       `json:"workloads,omitempty"` // churnable workloads
	Skipped   []string       `json:"skipped,omitempty"`   // workloads left out, and why
	Planned   []churn.Action `json:"planned"`
	Events    []churn.Event  `json:"events,omitempty"`
	Error     string         `json:"error,omitempty"` // the namespace could not be read: no churn
	// Triggers is the fault's measured trigger set (template `triggers:`);
	// Triggered: an action that ran is one of them.
	Triggers  []string `json:"triggers"`
	Triggered bool     `json:"triggered,omitempty"`
}

// Fired lists the actions that ran.
func (c *ChurnRecord) Fired() []churn.Event {
	if c == nil {
		return nil
	}
	var out []churn.Event
	for _, e := range c.Events {
		if e.Fired() {
			out = append(out, e)
		}
	}
	return out
}

// stepGate tells churn when a fault step (a delayed inject, a re-apply) is
// executing: churn waits for it to end before it fires an action. A nil gate
// is never busy.
type stepGate struct {
	mu   sync.Mutex
	n    int
	idle chan struct{} // closed when n drops to 0
}

// begin marks a step as executing; end marks it over.
func (g *stepGate) begin() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n == 0 {
		g.idle = make(chan struct{})
	}
	g.n++
}

func (g *stepGate) end() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n--; g.n == 0 {
		close(g.idle)
	}
}

// wait returns when no step is executing; false when ctx ended first.
func (g *stepGate) wait(ctx context.Context) bool {
	if g == nil {
		return true
	}
	for {
		g.mu.Lock()
		n, idle := g.n, g.idle
		g.mu.Unlock()
		if n == 0 {
			return true
		}
		select {
		case <-idle:
		case <-ctx.Done():
			return false
		}
	}
}

// churnRun fires a plan during one window.
type churnRun struct {
	rec    ChurnRecord
	firer  churn.Firer
	steps  *stepGate // fault steps executing now (nil: no gate)
	mu     sync.Mutex
	done   bool
	lastAt time.Time // when the last action ended
}

// planChurn reads the namespace and draws the run's plan (before the
// inject, so the fault cannot hide a workload).
func planChurn(ctx context.Context, cfg Config, f fault.Fault, e env.Env) *churnRun {
	c := cfg.Churn
	kinds := c.Kinds
	if len(kinds) == 0 {
		kinds = churn.Kinds
	}
	cr := &churnRun{rec: ChurnRecord{Kinds: kinds, Planned: []churn.Action{}}}
	inv, err := churn.Discover(ctx, e, c.Policy)
	if err != nil {
		cr.rec.Error = err.Error()
		return cr
	}
	if a, ok := f.(interface{ ChurnAvoid(string) []string }); ok {
		inv = inv.Without(a.ChurnAvoid(e.Namespace), "the fault runs commands in it")
	}
	for _, w := range inv.Workloads {
		cr.rec.Workloads = append(cr.rec.Workloads, w.Ref)
	}
	cr.rec.Skipped = inv.Skipped
	from := time.Duration(churnFrom * float64(cfg.Window)).Round(time.Second)
	to := time.Duration(churnTo * float64(cfg.Window)).Round(time.Second)
	cr.rec.Planned = churn.Plan(cfg.Seed, cfg.Fault, inv, kinds, from, to)
	cr.firer = churn.Firer{Env: e, Inv: inv, Load: LoadStepper(cfg, e)}
	return cr
}

// LoadStepper returns the traffic of a load step: the app's own journeys
// (or the built-in checker) at (LoadFactor-1) times the run's rate, from
// this process, for d.
func LoadStepper(cfg Config, e env.Env) func(context.Context, time.Duration) error {
	return func(ctx context.Context, d time.Duration) error {
		lctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		var r interface{ Run(context.Context) error }
		if cfg.Pack != nil {
			spec, err := journey.LoadSpec(cfg.Pack.JourneysPath)
			if err != nil {
				return err
			}
			base, err := cfg.Pack.BaseURL(lctx, e)
			if err != nil {
				return err
			}
			rate := cfg.Rate
			if rate <= 0 {
				rate = spec.Rate
			}
			if r, err = journey.New(spec, journey.Config{BaseURL: base, Rate: (churn.LoadFactor - 1) * rate, Seed: uint64(max(cfg.Seed, 0)) + 7919}); err != nil {
				return err
			}
		} else {
			ch, err := checker.New(checker.Config{BaseURL: e.BaseURL(), Rate: (churn.LoadFactor - 1) * cfg.Rate})
			if err != nil {
				return err
			}
			r = ch
		}
		err := r.Run(lctx)
		if lctx.Err() != nil {
			return nil // the step ran its course (or the window ended)
		}
		return err
	}
}

// run fires the plan's actions at their times after injectAt until ctx ends;
// actions not reached are recorded as skipped.
func (cr *churnRun) run(ctx context.Context, injectAt time.Time, log func(string, ...any)) {
	defer func() {
		cr.mu.Lock()
		cr.done = true
		cr.mu.Unlock()
	}()
	var wg sync.WaitGroup
	for _, a := range cr.rec.Planned {
		at := injectAt.Add(time.Duration(a.At * float64(time.Second)))
		if !sleep(ctx, time.Until(at)) {
			cr.add(churn.Event{Action: a, Skipped: "the window ended first"})
			continue
		}
		if !cr.steps.wait(ctx) {
			cr.add(churn.Event{Action: a, Skipped: "the window ended first"})
			continue
		}
		log("churn: %s", a)
		// Actions may overlap (a scale-up holds for a while): each runs on its own.
		wg.Add(1)
		go func() {
			defer wg.Done()
			ev := cr.firer.Fire(ctx, a)
			if ev.Error != "" {
				log("churn: %s: %s", a, ev.Error)
			}
			cr.add(ev)
		}()
	}
	wg.Wait()
}

func (cr *churnRun) add(ev churn.Event) {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	cr.rec.Events = append(cr.rec.Events, ev)
	if ev.End.After(cr.lastAt) {
		cr.lastAt = ev.End
	}
}

// settled is how long after the inject the churn is over; until then it
// returns full (a healthy early stop must see the churn's effect first, as
// with a delayed trigger).
func (cr *churnRun) settled(injectAt time.Time, full time.Duration) time.Duration {
	if cr == nil {
		return 0
	}
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if len(cr.rec.Planned) == 0 {
		return 0
	}
	if !cr.done {
		return full
	}
	return max(cr.lastAt.Sub(injectAt), 0)
}

// record returns the run's churn record, with the triggers of fault f
// matched against what ran.
func (cr *churnRun) record(f fault.Fault, ns string) *ChurnRecord {
	if cr == nil {
		return nil
	}
	cr.mu.Lock()
	rec := cr.rec
	rec.Events = append([]churn.Event(nil), cr.rec.Events...)
	cr.mu.Unlock()
	if t, ok := f.(interface {
		Triggers() []string
		ChurnRoles(string) map[string][]string
	}); ok {
		rec.Triggers = t.Triggers()
		roles := t.ChurnRoles(ns)
		for _, ev := range rec.Events {
			if ev.Fired() && ev.Matches(rec.Triggers, roles) {
				rec.Triggered = true
			}
		}
	}
	return &rec
}

// markChurn flags the observed changes that churn made (a churned workload's
// changes and pod starts between the action's start and churnFold after its
// end), so the lifecycle does not count them as the operator's actions.
func markChurn(obs *Observed, c *ChurnRecord) {
	if obs == nil || c == nil {
		return
	}
	for _, ev := range c.Fired() {
		from, to := ev.Start.Add(-time.Second), ev.End.Add(churnFold)
		for i := range obs.Mutations {
			m := &obs.Mutations[i]
			if m.At.Before(from) || m.At.After(to) {
				continue
			}
			for _, o := range ev.Objects {
				if churn.Ref(m.Target) == churn.Ref(o) {
					m.Churn = true
				}
			}
		}
	}
}
