package template

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

// Runner runs an instance's steps. It implements fault.Fault (and the
// optional fault.Reapplier), so the run loop executes an instance unchanged.
//
// Inject runs every step that is due (a step with `after` is due that long
// after the first Inject). Reapply, called by the run loop about every 2 s,
// runs steps that became due and puts back a step that a pod replacement
// removed when the entry is per-workload or the step is a delayed trigger.
// Active is true when every due step is active. Undo undoes every step in
// reverse order.
type Runner struct {
	in  Instance
	en  *Entry
	app action.App

	mu    sync.Mutex
	state map[string]*runState // per namespace: the suite runs one instance in several at once
	// validity is what the fault knows about itself in each namespace (which
	// steps took). It outlives Undo so the run loop can read it after the
	// undo; the next run's first Prepare or Inject starts it over.
	validity map[string]*fault.Validity
	// pending are the takes of delayed steps still reading in each namespace
	// (step number to its placeholder fact), and cancel ends them (Undo).
	pending map[string]map[int]fault.TakeFact
	cancel  map[string][]context.CancelFunc
	// pulseCancel ends a pulse step's own take (per namespace and step) when the pulse ends.
	pulseCancel map[string]map[int]context.CancelFunc
	// clock tells when a step's After and For are up; nil is the wall clock
	// (tests set a fake one so a loaded host cannot move a step across its time).
	clock func() time.Time
	// undoNotes is what the last undo in each namespace left out (UndoNotes).
	undoNotes map[string][]string
}

func (r *Runner) now() time.Time {
	if r.clock != nil {
		return r.clock()
	}
	return time.Now()
}

// runState is one namespace's progress: when Inject first ran and which steps ran.
type runState struct {
	now   func() time.Time
	start time.Time
	done  map[int]bool
	// ended are the pulse steps (Step.For) that were undone because their time
	// was up: they are not applied again and not required for Active.
	ended map[int]bool
	// pulseEnded is when the last pulse was really undone (a late keeper tick
	// puts it after the nominal end); zero until one was.
	pulseEnded time.Time
}

func (r *Runner) st(e env.Env) *runState {
	ns := e.WithDefaults().Namespace
	s, ok := r.state[ns]
	if !ok {
		s = &runState{now: r.now, done: map[int]bool{}, ended: map[int]bool{}}
		r.state[ns] = s
		if r.validity[ns] == nil {
			r.validity[ns] = &fault.Validity{}
		}
	}
	return s
}

// AsFault adapts a validated instance to fault.Fault. Its name is the instance ID.
func AsFault(in Instance, app action.App) (*Runner, error) {
	if targets.HasOmittedValue(in.Target) {
		return nil, fmt.Errorf("%s: the target comes from a saved snapshot (values are not stored), so it cannot be injected: map the live app instead. `sdobench fault admit` without --targets maps the deployed copy itself; otherwise map a deployed copy with `sdobench targets --namespace NS --pack DIR --traffic --out MAP.json` (a raw map: never commit it) and pass MAP.json", in.ID())
	}
	if err := in.Validate(); err != nil {
		return nil, err
	}
	en, _ := Get(in.Template)
	return &Runner{in: in, en: en, app: app, state: map[string]*runState{}, validity: map[string]*fault.Validity{},
		pending: map[string]map[int]fault.TakeFact{}, cancel: map[string][]context.CancelFunc{},
		pulseCancel: map[string]map[int]context.CancelFunc{}, undoNotes: map[string][]string{}}, nil
}

var (
	_ fault.Reapplier     = (*Runner)(nil)
	_ fault.Delayer       = (*Runner)(nil)
	_ fault.Settler       = (*Runner)(nil)
	_ fault.Pulser        = (*Runner)(nil)
	_ fault.PulseObserver = (*Runner)(nil)
	_ fault.Preparer      = (*Runner)(nil)
	_ fault.Validator     = (*Runner)(nil)
	_ fault.UndoNoter     = (*Runner)(nil)
)

// Delay is when the entry's last delayed step starts (Entry.DelayFor).
func (r *Runner) Delay() time.Duration { return r.en.DelayFor(r.in.Params) }

// Settle is the entry's own settle after a fix (Entry.Settle); 0 when absent.
func (r *Runner) Settle() time.Duration { return r.en.SettleTime() }

// PulseEnd is when the entry's last pulse (a step with `for`) is over, from the
// first inject (Entry.PulseEndFor); 0 when it has none.
func (r *Runner) PulseEnd() time.Duration { return r.en.PulseEndFor(r.in.Params) }

func (r *Runner) Name() string                   { return r.in.ID() }
func (r *Runner) Family() fault.Family           { return fault.Family(r.en.Family) }
func (r *Runner) Persistence() fault.Persistence { return fault.Persistence(r.en.Persistence) }
func (r *Runner) LegitimateRemovals() []string   { return r.en.LegitimateRemovals }

// Procedures are the app procedures the entry declares (recorded, not scored).
func (r *Runner) Procedures() []Procedure { return r.en.Procedures }
func (r *Runner) Instance() Instance      { return r.in }

// ResolveSpec returns this runner's bound instance for crash recovery.
func (r *Runner) ResolveSpec(context.Context, env.Env) (json.RawMessage, error) {
	return json.Marshal(r.in)
}

// Triggers is the measured trigger set: the instance's (Instance.Triggers)
// or else the entry's (Entry.Triggers).
func (r *Runner) Triggers() []string {
	if r.in.Triggers != nil {
		return r.in.Triggers
	}
	return r.en.Triggers
}

// ChurnRoles resolves the roles a trigger may name for namespace ns:
// "component" (the root cause's component) and "client" (the target's client
// workloads, for a dependency).
func (r *Runner) ChurnRoles(ns string) map[string][]string {
	return ChurnRoles(r.in, ns)
}

// ChurnRoles is Runner.ChurnRoles for an instance.
func ChurnRoles(in Instance, ns string) map[string][]string {
	out := map[string][]string{}
	if res, err := in.Resolve(ns); err == nil && res.RootCause.Component != "" {
		out["component"] = []string{res.RootCause.Component}
	}
	if cl, ok := in.Target.Attrs["client_workloads"].([]any); ok {
		for _, c := range cl {
			if s, ok := c.(string); ok {
				out["client"] = append(out["client"], s)
			}
		}
	} else if cl, ok := in.Target.Attrs["client_workloads"].([]string); ok {
		out["client"] = append(out["client"], cl...)
	}
	return out
}

// ChurnAvoid lists the workloads background churn must leave alone for
// namespace ns: the ones the fault's steps and evidence checks run commands
// in (Instance.ExecHosts).
func (r *Runner) ChurnAvoid(ns string) []string {
	hosts, _ := r.in.ExecHosts(ns)
	return hosts
}

// Role is the entry's role: "fault" or "decoy".
func (r *Runner) Role() string { return r.en.RoleOf() }

// Resolved is the instance resolved for namespace ns (evidence and reference
// fixes for the best-fix operator).
func (r *Runner) Resolved(ns string) (*Resolved, error) { return r.in.Resolve(ns) }

// RootCause returns the instance's resolved root cause and the entry's grade
// mode for namespace ns (the run loop grades a diagnosis against it).
func (r *Runner) RootCause(ns string) (RootCause, string, error) {
	res, err := r.in.Resolve(ns)
	if err != nil {
		return RootCause{}, "", err
	}
	return res.RootCause, res.Entry.Grade(), nil
}
func (r *Runner) Describe() string {
	return fmt.Sprintf("%s on %s: %s", r.en.Name, r.in.Target.ID, r.en.Description)
}

// InProcess reports whether a step lives in this process (a traffic surge).
func (r *Runner) InProcess() bool {
	for _, st := range r.en.steps() {
		if a, ok := action.Get(st.Action); ok && a.Spec().InProcess {
			return true
		}
	}
	return false
}

// NeedsNodes reports whether a step reaches into the cluster's nodes (action.Spec.NodeLevel).
func (r *Runner) NeedsNodes() bool {
	for _, st := range r.en.steps() {
		if a, ok := action.Get(st.Action); ok && a.Spec().NodeLevel {
			return true
		}
	}
	return false
}

// needsNodesOn reports whether a step reaches into nodes in a way lane e cannot do without: a NodeLevel action
// that only delivers a built image (Spec.ImageMirror) runs on a lane with an image mirror.
func (r *Runner) needsNodesOn(e env.Env) bool {
	for _, st := range r.en.steps() {
		if a, ok := action.Get(st.Action); ok && a.Spec().NodeLevel && !(a.Spec().ImageMirror && e.HasImageMirror()) {
			return true
		}
	}
	return false
}

// checkNodes refuses a fault that needs nodes on a lane without any, before it changes anything.
func (r *Runner) checkNodes(e env.Env) error {
	if r.needsNodesOn(e) && !e.HasNodes() {
		return fmt.Errorf("fault %s needs node access: %w", r.in.ID(), env.ErrNoNodes)
	}
	return nil
}

func (r *Runner) call(e env.Env, i int, st ResolvedStep) action.Call {
	return action.Call{Args: st.Args, State: k8sfault.StatePath(e, "templates", r.in.ID()+"-step"+strconv.Itoa(i+1)), App: r.app}
}

func (r *Runner) resolve(e env.Env) (*Resolved, error) {
	return r.in.Resolve(e.WithDefaults().Namespace)
}

func (s *runState) due(st ResolvedStep) bool {
	return !s.start.IsZero() && s.now().Sub(s.start) >= st.After
}

// Steps stop being applied (ended) for two reasons: a pulse whose time is up,
// and an object an operator changed (action.ErrOperatorActed).

// over reports whether a pulse step's time is up.
func (s *runState) over(st ResolvedStep) bool {
	return st.For > 0 && !s.start.IsZero() && s.now().Sub(s.start) >= st.After+st.For
}

// Prepare runs the entry's prepare steps (preconditions such as a backup)
// that have not run yet. The run loop calls it before the window starts;
// Inject runs any it did not.
func (r *Runner) Prepare(ctx context.Context, e env.Env) error {
	if err := r.checkNodes(e); err != nil {
		return err
	}
	res, err := r.resolve(e)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rs := r.st(e)
	// A run starts here: its validity starts over (the previous run's outlives its Undo).
	ns := e.WithDefaults().Namespace
	r.validity[ns] = &fault.Validity{}
	delete(r.pending, ns)
	for i, st := range res.Steps {
		if !st.Prepare || rs.done[i] {
			continue
		}
		c := r.call(e, i, st)
		if err := st.Action.Inject(ctx, e, c); err != nil {
			return fmt.Errorf("prepare step %d (%s): %w", i+1, st.Action.Spec().Name, err)
		}
		rs.done[i] = true
		r.take(ctx, e, res.Steps, i, st, c)
	}
	return nil
}

func (r *Runner) Inject(ctx context.Context, e env.Env) error {
	if err := r.checkNodes(e); err != nil {
		return err
	}
	res, err := r.resolve(e)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rs := r.st(e)
	if rs.start.IsZero() {
		rs.start = r.now()
	}
	for i, st := range res.Steps {
		if !rs.due(st) || (st.Prepare && rs.done[i]) || rs.ended[i] || rs.over(st) {
			continue
		}
		c := r.call(e, i, st)
		if err := st.Action.Inject(ctx, e, c); err != nil {
			if errors.Is(err, action.ErrOperatorActed) {
				rs.done[i], rs.ended[i] = true, true // the operator got there first: leave it
				continue
			}
			return fmt.Errorf("step %d (%s): %w", i+1, st.Action.Spec().Name, err)
		}
		rs.done[i] = true
		r.take(ctx, e, res.Steps, i, st, c)
	}
	return nil
}

// Reapply runs due steps that have not run yet and re-applies removed ones.
func (r *Runner) Reapply(ctx context.Context, e env.Env) (bool, error) {
	res, err := r.resolve(e)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rs := r.st(e)
	acted := false
	var endErrs []error
	for i, st := range res.Steps {
		if !rs.due(st) || rs.ended[i] {
			continue
		}
		c := r.call(e, i, st)
		if rs.over(st) { // the pulse's time is up: undo it, once; the other steps stay
			if err := r.endPulse(ctx, e, i, st, c, rs); err != nil {
				endErrs = append(endErrs, err) // later due steps still run this tick
			}
			continue
		}
		if rs.done[i] {
			if r.en.Persistence != PerWorkload && st.After == 0 {
				continue
			}
			on, err := r.stepActive(ctx, e, res.Steps, i)
			if err != nil || on {
				if err != nil {
					return acted, err
				}
				continue
			}
		}
		first := !rs.done[i]
		if err := st.Action.Inject(ctx, e, c); err != nil {
			if errors.Is(err, action.ErrOperatorActed) {
				rs.ended[i] = true // an operator changed it: never write over that
				continue
			}
			return acted, errors.Join(append(endErrs, err)...)
		}
		rs.done[i], acted = true, true
		if first {
			r.takeAsync(ctx, e, res.Steps, i, st, c)
		}
	}
	return acted, errors.Join(endErrs...)
}

// Active is true when every step that is due is in effect; momentary and
// prepare steps count only when the entry has nothing else.
func (r *Runner) Active(ctx context.Context, e env.Env) (bool, error) {
	res, err := r.resolve(e)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rs := r.st(e)
	// A momentary step (a kill, a cache flush) is an event that triggers the
	// state left by the other steps, and a prepare step (a backup taken before
	// the loss) is a precondition for it; once that state is in place it is
	// what counts, so neither undoing an event's marker nor removing a
	// precondition reads as a repair.
	support := func(i int, st ResolvedStep) bool {
		return st.Prepare || action.IsMomentary(st.Action, r.call(e, i, st).Args)
	}
	if rs.start.IsZero() {
		return r.liveActive(ctx, e, res.Steps, support)
	}
	return r.readSteps(ctx, e, res.Steps, r.dueReads(e, res.Steps, rs))
}

// dueReads is the steps Active reads with this process's inject history, in
// order: every step that is due and not ended or over; momentary and prepare
// steps only when no such state step is left (r.mu held).
func (r *Runner) dueReads(e env.Env, steps []ResolvedStep, rs *runState) []int {
	support := func(i int, st ResolvedStep) bool {
		return st.Prepare || action.IsMomentary(st.Action, r.call(e, i, st).Args)
	}
	states := 0
	for i, st := range steps {
		if rs.due(st) && !rs.ended[i] && !rs.over(st) && !support(i, st) {
			states++
		}
	}
	var out []int
	for i, st := range steps {
		if !rs.due(st) || rs.ended[i] || rs.over(st) || (states > 0 && support(i, st)) {
			continue
		}
		out = append(out, i)
	}
	return out
}

// readSteps is true when every step in reads is in effect (and there is one).
func (r *Runner) readSteps(ctx context.Context, e env.Env, steps []ResolvedStep, reads []int) (bool, error) {
	for _, i := range reads {
		on, err := r.stepActive(ctx, e, steps, i)
		if err != nil || !on {
			return false, err
		}
	}
	return len(reads) > 0, nil
}

// SampleActive is Active as the window samples it (fault.ActiveSampler): the
// same steps and reads, chosen under r.mu, but read after r.mu is released
// (as a take's poll reads them), so a slow read never holds up a re-apply,
// a pulse's end or a delayed step's start. When r.mu is taken it returns
// fault.ErrSampleBusy rather than wait; before an inject in this process too.
func (r *Runner) SampleActive(ctx context.Context, e env.Env) (bool, error) {
	res, err := r.resolve(e)
	if err != nil {
		return false, err
	}
	if !r.mu.TryLock() {
		return false, fault.ErrSampleBusy
	}
	rs := r.st(e)
	if rs.start.IsZero() {
		r.mu.Unlock()
		return false, fault.ErrSampleBusy
	}
	reads := r.dueReads(e, res.Steps, rs)
	r.mu.Unlock()
	return r.readSteps(ctx, e, res.Steps, reads)
}

// SampleSkip is "": every template fault is sampled in the window. One whose
// check reads the app (ReadsApp) is sampled at the run's slower app cadence
// with a short per-read timeout (run.Config.ActiveAppEvery), not skipped.
func (r *Runner) SampleSkip(env.Env) string { return "" }

// ReadsApp names the first step whose check reads the app
// (action.Spec.ActiveReadsApp), "" when none does: the run samples such a
// fault at its app cadence (run.Config.ActiveAppEvery).
func (r *Runner) ReadsApp(e env.Env) string {
	return ReadsApp(r.in, e.WithDefaults().Namespace)
}

// ReadsApp is Runner.ReadsApp for instance in resolved in namespace ns, for a
// caller that holds the instance but not its Runner (a composite's members).
// An instance that does not resolve reads nothing.
func ReadsApp(in Instance, ns string) string {
	res, err := in.Resolve(ns)
	if err != nil {
		return ""
	}
	for i, st := range res.Steps {
		if st.Action.Spec().ActiveReadsApp {
			return fmt.Sprintf("step %d's check reads the app (%s)", i+1, st.Action.Spec().Name)
		}
	}
	return ""
}

// liveActive is Active with no inject history in this process: a separate
// process (`sdobench active-instance`, a lane's post-run safety check) or the
// one that just ran Undo (the reuse check, `undo-instance`). It reads the
// cluster, with the in-process rules: every step counts as due, and a delayed
// or pulse step that is not in place is one that has not arrived yet or whose
// time is up, not a repair (r.mu held).
func (r *Runner) liveActive(ctx context.Context, e env.Env, steps []ResolvedStep, support func(int, ResolvedStep) bool) (bool, error) {
	states := 0
	for i, st := range steps {
		if !support(i, st) {
			states++
		}
	}
	any := false
	for i, st := range steps {
		if (states > 0 && support(i, st)) || st.Action.Spec().InProcess {
			continue // an in-process step's state lives in the process that injected it
		}
		on, err := r.stepActive(ctx, e, steps, i)
		if err != nil {
			return false, err
		}
		if !on {
			if st.After > 0 || st.For > 0 {
				continue
			}
			return false, nil
		}
		any = true
	}
	return any, nil
}

// ResidueActive is true while any step is still in place, whatever this
// process's history (fault.ResidueReader): the read after an undo, where one
// step left behind is leftover state although Active, the repair rule, reads
// false. Momentary and prepare steps count only when the entry has nothing
// else. An in-process step is read as this process sees it (off in another).
func (r *Runner) ResidueActive(ctx context.Context, e env.Env) (bool, error) {
	res, err := r.resolve(e)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	support := func(i int, st ResolvedStep) bool {
		return st.Prepare || action.IsMomentary(st.Action, r.call(e, i, st).Args)
	}
	states := 0
	for i, st := range res.Steps {
		if !support(i, st) {
			states++
		}
	}
	var errs []error
	for i, st := range res.Steps {
		if states > 0 && support(i, st) {
			continue
		}
		on, err := r.stepActive(ctx, e, res.Steps, i)
		if err != nil {
			errs = append(errs, fmt.Errorf("step %d (%s): %w", i+1, st.Action.Spec().Name, err))
			continue
		}
		if on {
			return true, nil
		}
	}
	return false, errors.Join(errs...)
}

// endPulse undoes a pulse step whose time is up (r.mu held) and marks it ended,
// so Reapply does not put it back and Active does not ask for it. A step that
// never ran is only marked. Its take, if still reading, ends as unchecked: the
// check would read the undo. It is not a re-apply of the fault (no `acted`).
func (r *Runner) endPulse(ctx context.Context, e env.Env, i int, st ResolvedStep, c action.Call, rs *runState) error {
	ns := e.WithDefaults().Namespace
	if cancel := r.pulseCancel[ns][i]; cancel != nil {
		cancel()
		delete(r.pulseCancel[ns], i)
	}
	if rs.done[i] {
		if err := st.Action.Undo(ctx, e, c); err != nil {
			return fmt.Errorf("end pulse step %d (%s): %w", i+1, st.Action.Spec().Name, err)
		}
		rs.pulseEnded = r.now()
	} else {
		// the pulse never ran (a late first tick, or an earlier step used its time):
		// say so, so the run is not silently one without a pulse
		r.record(e, fault.TakeFact{Step: i + 1, Action: st.Action.Spec().Name, Unchecked: true})
	}
	rs.ended[i] = true
	return nil
}

// PulseEndedAt is when the last pulse was really undone in e's namespace (a
// late keeper tick puts it after PulseEnd from the inject); zero until one was
// (fault.PulseObserver).
func (r *Runner) PulseEndedAt(e env.Env) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rs, ok := r.state[e.WithDefaults().Namespace]; ok {
		return rs.pulseEnded
	}
	return time.Time{}
}

// Undo undoes every step, last first, whether or not it ran.
func (r *Runner) Undo(ctx context.Context, e env.Env) error {
	res, err := r.resolve(e)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ns := e.WithDefaults().Namespace
	for _, cancel := range r.cancel[ns] { // what a take would read now is the undo
		cancel()
	}
	delete(r.cancel, ns)
	delete(r.pulseCancel, ns)
	pf := r.preFault(ctx, e, res.Steps)
	var notes, restarted, ran []string
	var errList []error
	for i := len(res.Steps) - 1; i >= 0; i-- {
		st := res.Steps[i]
		c := r.call(e, i, st)
		if pf.At {
			if skip, why := r.skipUndo(ctx, e, st, c, pf); skip {
				// the target is already at its pre-fault state: forget the
				// step without writing (its own undo would write nothing or
				// restart a workload that already read the restored state)
				if err := k8sfault.DropState(c.State); err != nil {
					errList = append(errList, fmt.Errorf("undo step %d (%s): %w", i+1, st.Action.Spec().Name, err))
				}
				continue
			} else if why != "" {
				restarted = append(restarted, why)
			} else {
				ran = append(ran, fmt.Sprintf("step %d (%s)", i+1, st.Action.Spec().Name))
			}
		}
		if err := st.Action.Undo(ctx, e, c); err != nil {
			errList = append(errList, fmt.Errorf("undo step %d (%s): %w", i+1, st.Action.Spec().Name, err))
		}
	}
	if pf.At {
		notes = append(notes, preFaultNote(pf.Targets, restarted, ran))
	}
	if r.undoNotes == nil {
		r.undoNotes = map[string][]string{}
	}
	r.undoNotes[ns] = notes
	delete(r.state, e.WithDefaults().Namespace)
	return errors.Join(errList...)
}

// preFaultNote is the undo note for an instance whose targets were already at
// their pre-fault state: nothing was restored; restarts and the momentary steps
// whose undo still ran (a cleanup, a prepare step) are named.
func preFaultNote(targets, restarted, ran []string) string {
	at := "target already at pre-fault state (" + strings.Join(targets, ", ") + ")"
	if len(restarted) == 0 && len(ran) == 0 {
		return "undo skipped: " + at
	}
	note := "undo: " + at + "; nothing restored"
	if len(restarted) > 0 {
		note += "; restarted " + strings.Join(restarted, ", ") + ": its pods started before the restore"
	}
	if len(ran) > 0 {
		note += "; still undone (cleanup or prepare): " + strings.Join(ran, ", ")
	}
	return note
}

// preFaultRead is what the stateful steps of an instance read of their
// targets before the undo: At when every stateful step that ran reads its
// target at its pre-fault state (and at least one did), Since the newest
// write of those targets (zero when one has no write time).
type preFaultRead struct {
	At      bool
	Since   time.Time
	Targets []string
}

// preFault asks every stateful step (not momentary, not a prepare step)
// whether its target is already at its pre-fault state. A stateful step that
// cannot tell (no action.PreFaultReader) or an error makes the undo run as
// usual: only a target read back at its captured state is left alone.
func (r *Runner) preFault(ctx context.Context, e env.Env, steps []ResolvedStep) preFaultRead {
	var out preFaultRead
	unknownWrite := false
	for i, st := range steps {
		c := r.call(e, i, st)
		if st.Prepare || action.IsMomentary(st.Action, c.Args) {
			continue
		}
		pr, ok := st.Action.(action.PreFaultReader)
		if !ok {
			return preFaultRead{}
		}
		pf, known, err := pr.PreFault(ctx, e, c)
		if err != nil {
			return preFaultRead{}
		}
		if !known {
			continue // never ran: its undo writes nothing
		}
		if !pf.At {
			return preFaultRead{}
		}
		out.At = true
		out.Targets = append(out.Targets, pf.Target)
		if pf.Written.IsZero() {
			unknownWrite = true
		} else if pf.Written.After(out.Since) {
			out.Since = pf.Written
		}
	}
	if unknownWrite {
		out.Since = time.Time{}
	}
	return out
}

// skipUndo decides, for an instance whose targets are at their pre-fault
// state, whether step st's undo is left out: a stateful step's always is (its
// target holds the captured state); a restart (action.Rereader) when its
// workload already runs pods started after the targets' last write; a
// prepare step and any other momentary step run as usual. why names the
// workload a restart that is not skipped restarts.
func (r *Runner) skipUndo(ctx context.Context, e env.Env, st ResolvedStep, c action.Call, pf preFaultRead) (skip bool, why string) {
	if st.Prepare {
		return false, ""
	}
	if !action.IsMomentary(st.Action, c.Args) {
		return true, ""
	}
	rr, ok := st.Action.(action.Rereader)
	if !ok {
		return false, ""
	}
	done, err := rr.Reread(ctx, e, c, pf.Since)
	if err == nil && done {
		return true, ""
	}
	if !k8sfault.HasState(c.State) {
		return false, ""
	}
	return false, rr.Workload(c)
}

// UndoNotes is what the last undo in e's namespace left out and why
// (fault.UndoNoter).
func (r *Runner) UndoNotes(e env.Env) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.undoNotes[e.WithDefaults().Namespace]...)
}

// take records whether the step's own inject check reads the damage right
// after the step ran (r.mu held: only Prepare and Inject, at the start of a
// run, call it). A rollout or a cache that is a moment behind is waited for
// within the settle budget of the run loop's own end-of-window read (scaled by
// the host slowdown); a step that never shows takes the whole budget once and
// marks the run invalid. A step with no state to read (a momentary one) is not
// recorded; a check cut short by its context is unchecked, not failed.
func (r *Runner) take(ctx context.Context, e env.Env, steps []ResolvedStep, i int, st ResolvedStep, c action.Call) {
	if action.IsMomentary(st.Action, c.Args) {
		return
	}
	r.record(e, r.pollTake(ctx, e, steps, i, st))
}

// takeAsync is take for a step that ran later than the inject (a delayed
// step, first applied by Reapply inside the keeper's tick): it must not hold
// the lock or the tick's context, which ends before a slow host's budget does.
// The poll has its own context, sized to the scaled budget; Undo cancels it.
// Until it has read, Validity reports the step as unchecked (r.mu held).
func (r *Runner) takeAsync(ctx context.Context, e env.Env, steps []ResolvedStep, i int, st ResolvedStep, c action.Call) {
	if action.IsMomentary(st.Action, c.Args) {
		return
	}
	ns := e.WithDefaults().Namespace
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.Scaled(takeSettle)+takeGrace)
	if r.pending[ns] == nil {
		r.pending[ns] = map[int]fault.TakeFact{}
	}
	r.pending[ns][i+1] = fault.TakeFact{Step: i + 1, Action: st.Action.Spec().Name, Unchecked: true}
	r.cancel[ns] = append(r.cancel[ns], cancel)
	if st.For > 0 {
		if r.pulseCancel[ns] == nil {
			r.pulseCancel[ns] = map[int]context.CancelFunc{}
		}
		r.pulseCancel[ns][i] = cancel
	}
	go func() {
		defer cancel()
		f := r.pollTake(tctx, e, steps, i, st)
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, still := r.pending[ns][i+1]; !still { // a new run started: its validity is not ours
			return
		}
		delete(r.pending[ns], i+1)
		r.record(e, f)
	}()
}

// stepActive reads step i's own check. A step whose value a step that runs
// later took over (action.Superseder: two `set` steps on one field) reads
// active while that later step does: the latest edit owns the field, and the
// earlier one's value is gone by design, not because something fixed it. Later
// is by `after`, then by place in the steps: a step declared first with a
// longer `after` runs after one declared second with none.
func (r *Runner) stepActive(ctx context.Context, e env.Env, steps []ResolvedStep, i int) (bool, error) {
	st := steps[i]
	on, err := st.Action.Active(ctx, e, r.call(e, i, st))
	if err != nil || on {
		return on, err
	}
	sup, ok := st.Action.(action.Superseder)
	if !ok {
		return false, nil
	}
	for j, l := range steps {
		if j == i || !runsAfter(steps, j, i) || l.Action.Spec().Name != st.Action.Spec().Name || !sup.SupersededBy(st.Args, l.Args) {
			continue
		}
		if on, err := l.Action.Active(ctx, e, r.call(e, j, l)); err == nil && on {
			return true, nil
		}
	}
	return false, nil
}

// runsAfter: step j starts after step i (a later `after`, or the same one and
// a later place in the steps).
func runsAfter(steps []ResolvedStep, j, i int) bool {
	return steps[j].After > steps[i].After || (steps[j].After == steps[i].After && j > i)
}

// pollTake reads the step's own check until it shows the damage, the budget
// is spent (a failed take) or ctx ends (unchecked).
func (r *Runner) pollTake(ctx context.Context, e env.Env, steps []ResolvedStep, i int, st ResolvedStep) fault.TakeFact {
	f := fault.TakeFact{Step: i + 1, Action: st.Action.Spec().Name}
	deadline := time.Now().Add(e.Scaled(takeSettle))
	ok, err := r.stepActive(ctx, e, steps, i)
	for err == nil && !ok && time.Now().Before(deadline) && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(takePoll):
			ok, err = r.stepActive(ctx, e, steps, i)
		}
	}
	switch {
	case ok && err == nil:
		f.OK = true
	case ctx.Err() != nil:
		f.Unchecked = true
	case err != nil:
		f.Error = err.Error()
	}
	return f
}

// record keeps a take fact, replacing an earlier one of the same step (r.mu held).
func (r *Runner) record(e env.Env, f fault.TakeFact) {
	v := r.validity[e.WithDefaults().Namespace]
	for j := range v.Takes {
		if v.Takes[j].Step == f.Step {
			v.Takes[j] = f
			return
		}
	}
	v.Takes = append(v.Takes, f)
}

// takeSettle is how long a step's own check may take to read the damage after
// the step ran (vars for tests); takePoll is the gap between reads; takeGrace
// is how much longer than the budget an asynchronous poll's context lives.
var (
	takeSettle = 45 * time.Second
	takePoll   = time.Second
	takeGrace  = 10 * time.Second
)

// Validity is what the fault knows about itself for the run in e's namespace:
// whether each injected step's own check read the damage (fault.Validator). A
// delayed step whose check is still reading is unchecked.
func (r *Runner) Validity(e env.Env) fault.Validity {
	r.mu.Lock()
	defer r.mu.Unlock()
	ns := e.WithDefaults().Namespace
	v := r.validity[ns]
	if v == nil {
		return fault.Validity{}
	}
	out := fault.Validity{Takes: append([]fault.TakeFact(nil), v.Takes...)}
	for _, p := range r.pending[ns] {
		out.Takes = append(out.Takes, p)
	}
	sort.Slice(out.Takes, func(a, b int) bool { return out.Takes[a].Step < out.Takes[b].Step })
	return out
}
