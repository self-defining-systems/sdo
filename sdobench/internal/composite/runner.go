package composite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Family is the run loop's family of a composite.
const Family fault.Family = "composite"

// Runner runs a composite instance. It implements fault.Fault (with
// fault.Reapplier, fault.Delayer and fault.Composite), so the run loop runs a
// composite unchanged:
//
//   - Inject starts every member that is due: no timing (together), `after`
//     elapsed since the first inject (staggered), or `after_active` member in
//     effect (one after another's trigger);
//   - Reapply (every ~2 s) re-applies each started member the way the member
//     itself does, and starts members that became due (a start is an inject:
//     the run loop gives such a tick an inject's time, see fault.Stager);
//   - Active is true while any fault member is in effect (decoys do not count);
//   - Undo undoes every member, last first.
//
// Each inject is checked for knocking out a member already in effect, and
// once every member is in, each is checked to be in effect (Members: Live).
type Runner struct {
	in      Instance
	members []member

	now func() time.Time // the clock (time.Now; a fake one in tests)

	mu    sync.Mutex
	state map[string]*runState // per namespace

	// allIn says per namespace whether every member has started. It has its
	// own lock: Reapply holds mu while a member's inject rolls out, and the
	// run loop's window-end checks must not wait for that.
	inMu  sync.Mutex
	allIn map[string]bool
}

type member struct {
	name, role  string
	f           fault.Fault
	after       time.Duration
	afterActive string
}

type runState struct {
	start    time.Time
	injected map[string]time.Time
	started  map[string]time.Time // when each member's inject began (Inject can wait, e.g. for a rollout)
	live     map[string]bool
	knocked  map[string]string
	checked  bool
}

var (
	_ fault.Reapplier = (*Runner)(nil)
	_ fault.Delayer   = (*Runner)(nil)
	_ fault.Settler   = (*Runner)(nil)
	_ fault.Pulser    = (*Runner)(nil)
	_ fault.Composite = (*Runner)(nil)
	_ fault.Windower  = (*Runner)(nil)
	_ fault.Stager    = (*Runner)(nil)
)

// Window is the instance's window for base (Instance.Window).
func (r *Runner) Window(base time.Duration) time.Duration { return r.in.Window(base) }

// AsFault adapts a composite instance to fault.Fault; its name is the
// instance ID. The instance is checked first (Instance.Check).
func AsFault(in Instance, app action.App) (*Runner, error) {
	if err := in.Check(checkNS); err != nil {
		return nil, err
	}
	fs := make([]fault.Fault, len(in.Members))
	for i, m := range in.Members {
		f, err := template.AsFault(m.Instance, app)
		if err != nil {
			return nil, fmt.Errorf("member %s: %w", m.Name, err)
		}
		fs[i] = f
	}
	return NewRunner(in, fs, nil), nil
}

// NewRunner runs instance in with fs as its members' faults (one per member,
// in order) on clock now (nil: time.Now). AsFault builds the faults from the
// members' template instances.
func NewRunner(in Instance, fs []fault.Fault, now func() time.Time) *Runner {
	ms := make([]member, len(in.Members))
	for i, m := range in.Members {
		var after time.Duration
		if m.After != "" {
			after, _ = time.ParseDuration(m.After)
		}
		ms[i] = member{name: m.Name, role: m.Role, f: fs[i], after: after, afterActive: m.AfterActive}
	}
	r := newRunner(in, ms)
	if now != nil {
		r.now = now
	}
	return r
}

func newRunner(in Instance, ms []member) *Runner {
	return &Runner{in: in, members: ms, now: time.Now, state: map[string]*runState{}, allIn: map[string]bool{}}
}

// Started reports whether every member has started in e's namespace
// (fault.Stager). It does not wait for a member's inject in progress.
func (r *Runner) Started(e env.Env) bool {
	r.inMu.Lock()
	defer r.inMu.Unlock()
	return r.allIn[e.WithDefaults().Namespace]
}

func (r *Runner) setAllIn(e env.Env, s *runState) {
	r.inMu.Lock()
	defer r.inMu.Unlock()
	r.allIn[e.WithDefaults().Namespace] = s != nil && len(s.injected) == len(r.members)
}

func (r *Runner) Name() string         { return r.in.ID() }
func (r *Runner) Family() fault.Family { return Family }
func (r *Runner) Instance() Instance   { return r.in }

// ResolveSpec returns this runner's bound instance for crash recovery.
func (r *Runner) ResolveSpec(context.Context, env.Env) (json.RawMessage, error) {
	return json.Marshal(r.in)
}
func (r *Runner) Describe() string {
	var parts []string
	for _, m := range r.members {
		parts = append(parts, fmt.Sprintf("%s (%s): %s", m.name, m.role, m.f.Describe()))
	}
	return r.in.Composite + ": " + strings.Join(parts, "; ")
}

// Persistence: per-workload only when every fault member is; otherwise
// per-artifact when any fault member is; otherwise per-instance.
func (r *Runner) Persistence() fault.Persistence {
	all, artifact := true, false
	for _, m := range r.faults() {
		p := m.f.Persistence()
		all = all && p == fault.PerWorkload
		artifact = artifact || p == fault.PerArtifact
	}
	switch {
	case all:
		return fault.PerWorkload
	case artifact:
		return fault.PerArtifact
	}
	return fault.PerInstance
}

// LegitimateRemovals: each fault member's, prefixed with its name.
func (r *Runner) LegitimateRemovals() []string {
	var out []string
	for _, m := range r.faults() {
		for _, x := range m.f.LegitimateRemovals() {
			out = append(out, m.name+": "+x)
		}
	}
	return out
}

// Delay: the latest a member's own trigger starts (its offset plus its delay).
func (r *Runner) Delay() time.Duration {
	var d time.Duration
	for _, m := range r.members {
		x := m.after
		if dl, ok := m.f.(fault.Delayer); ok {
			x += dl.Delay()
		}
		d = max(d, x)
	}
	return d
}

// Settle: the longest settle any member's entry asks for.
func (r *Runner) Settle() time.Duration {
	var d time.Duration
	for _, m := range r.members {
		if s, ok := m.f.(fault.Settler); ok {
			d = max(d, s.Settle())
		}
	}
	return d
}

// PulseEnd: the latest end of a member's pulse (its offset plus its own PulseEnd).
func (r *Runner) PulseEnd() time.Duration {
	var d time.Duration
	for _, m := range r.members {
		if p, ok := m.f.(fault.Pulser); ok && p.PulseEnd() > 0 {
			d = max(d, m.after+p.PulseEnd())
		}
	}
	return d
}

// InProcess reports whether a member lives in this process (a traffic surge).
func (r *Runner) InProcess() bool {
	for _, m := range r.members {
		if p, ok := m.f.(interface{ InProcess() bool }); ok && p.InProcess() {
			return true
		}
	}
	return false
}

func (r *Runner) faults() []member {
	var out []member
	for _, m := range r.members {
		if m.role == fault.RoleFault {
			out = append(out, m)
		}
	}
	return out
}

func (r *Runner) st(e env.Env) *runState {
	ns := e.WithDefaults().Namespace
	s, ok := r.state[ns]
	if !ok {
		s = &runState{injected: map[string]time.Time{}, started: map[string]time.Time{}, live: map[string]bool{}, knocked: map[string]string{}}
		r.state[ns] = s
	}
	return s
}

// active reads one member's Active; an error counts as "not known" (true, so
// it is not blamed on another member).
func active(ctx context.Context, e env.Env, m member) (bool, bool) {
	on, err := m.f.Active(ctx, e)
	return on, err == nil
}

// reapplyOne puts a member back the way the run loop would: its own Reapply,
// or Inject when it is per-workload and not active.
func reapplyOne(ctx context.Context, e env.Env, m member) (bool, error) {
	if ra, ok := m.f.(fault.Reapplier); ok {
		return ra.Reapply(ctx, e)
	}
	if m.f.Persistence() == fault.PerWorkload {
		if on, err := m.f.Active(ctx, e); err == nil && !on {
			return true, m.f.Inject(ctx, e)
		}
	}
	return false, nil
}

// due reports whether member m may start now.
func (r *Runner) due(ctx context.Context, e env.Env, s *runState, m member) bool {
	if r.now().Sub(s.start) < m.after {
		return false
	}
	if m.afterActive == "" {
		return true
	}
	if _, ok := s.injected[m.afterActive]; !ok {
		return false
	}
	for _, o := range r.members {
		if o.name == m.afterActive {
			on, known := active(ctx, e, o)
			return on && known
		}
	}
	return false
}

// startDue starts the members that are due, checking after each inject that
// it did not turn off a member already in effect; once all are in, it checks
// each is in effect.
func (r *Runner) startDue(ctx context.Context, e env.Env, s *runState) (bool, error) {
	acted := false
	for _, m := range r.members {
		if _, ok := s.injected[m.name]; ok || !r.due(ctx, e, s, m) {
			continue
		}
		before := map[string]bool{}
		for _, o := range r.members {
			if _, ok := s.injected[o.name]; ok {
				on, known := active(ctx, e, o)
				before[o.name] = on && known
			}
		}
		began := r.now()
		if err := m.f.Inject(ctx, e); err != nil {
			return acted, fmt.Errorf("member %s: %w", m.name, err)
		}
		s.injected[m.name], s.started[m.name], acted = r.now(), began, true
		r.setAllIn(e, s)
		for _, o := range r.members {
			if !before[o.name] {
				continue
			}
			on, known := active(ctx, e, o)
			if !on && known && o.f.Persistence() == fault.PerWorkload {
				_, _ = reapplyOne(ctx, e, o)
				on, known = active(ctx, e, o)
			}
			if !on && known {
				s.knocked[o.name] = m.name
			}
		}
	}
	if !s.checked && len(s.injected) == len(r.members) {
		s.checked = true
		for _, m := range r.members {
			on, known := active(ctx, e, m)
			if !on && known && m.f.Persistence() == fault.PerWorkload {
				_, _ = reapplyOne(ctx, e, m)
				on, known = active(ctx, e, m)
			}
			s.live[m.name] = on || !known
		}
	}
	return acted, nil
}

func (r *Runner) Inject(ctx context.Context, e env.Env) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.st(e)
	if s.start.IsZero() {
		s.start = r.now()
	}
	// Members already started are injected again (inject is idempotent): a
	// re-applied desired state (the durability probe) puts a bad change back.
	for _, m := range r.members {
		if _, ok := s.injected[m.name]; ok {
			if err := m.f.Inject(ctx, e); err != nil {
				return fmt.Errorf("member %s: %w", m.name, err)
			}
		}
	}
	_, err := r.startDue(ctx, e, s)
	return err
}

// Reapply re-applies started members (each the way it re-applies itself) and
// starts members that became due.
func (r *Runner) Reapply(ctx context.Context, e env.Env) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.st(e)
	if s.start.IsZero() {
		return false, nil
	}
	acted := false
	var errs []error
	for _, m := range r.members {
		if _, ok := s.injected[m.name]; !ok {
			continue
		}
		did, err := reapplyOne(ctx, e, m)
		if err != nil {
			errs = append(errs, fmt.Errorf("member %s: %w", m.name, err))
		}
		acted = acted || did
	}
	did, err := r.startDue(ctx, e, s)
	if err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		for _, x := range errs {
			if !errors.Is(x, fault.ErrNoTarget) {
				return acted || did, errors.Join(errs...)
			}
		}
		return acted || did, fault.ErrNoTarget
	}
	return acted || did, nil
}

// Active is true while any started fault member is in effect.
func (r *Runner) Active(ctx context.Context, e env.Env) (bool, error) {
	r.mu.Lock()
	s := r.st(e)
	var started []member
	for _, m := range r.faults() {
		if _, ok := s.injected[m.name]; ok {
			started = append(started, m)
		}
	}
	r.mu.Unlock()
	var errs []error
	for _, m := range started {
		on, err := m.f.Active(ctx, e)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if on {
			return true, nil
		}
	}
	return false, errors.Join(errs...)
}

// ResidueActive checks the live state of every member, decoys included,
// whatever this process's inject history: true when any member has anything
// left (its own residue). The reuse check calls it in the injecting process,
// `active-instance` from a separate one. Active uses this process's inject
// history.
func (r *Runner) ResidueActive(ctx context.Context, e env.Env) (bool, error) {
	var active bool
	var errs []error
	for _, m := range r.members {
		on, err := fault.Residue(ctx, m.f, e)
		active = active || on
		if err != nil {
			errs = append(errs, fmt.Errorf("member %s: %w", m.name, err))
		}
	}
	return active, errors.Join(errs...)
}

// Undo undoes every member, last first, whether or not it was started.
func (r *Runner) Undo(ctx context.Context, e env.Env) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var errs []error
	for i := len(r.members) - 1; i >= 0; i-- {
		m := r.members[i]
		if err := m.f.Undo(ctx, e); err != nil {
			errs = append(errs, fmt.Errorf("member %s: %w", m.name, err))
		}
	}
	delete(r.state, e.WithDefaults().Namespace)
	r.setAllIn(e, nil)
	return errors.Join(errs...)
}

// Members reports each member's state now (fault.Composite).
func (r *Runner) Members(ctx context.Context, e env.Env) []fault.Member {
	r.mu.Lock()
	s := r.st(e)
	out := make([]fault.Member, len(r.members))
	for i, m := range r.members {
		at, injected := s.injected[m.name]
		var began *time.Time
		if b, ok := s.started[m.name]; ok && injected {
			began = &b
		}
		tm := ""
		if i < len(r.in.Members) {
			tm = r.in.Members[i].Instance.Template
		}
		out[i] = fault.Member{Name: m.name, Fault: m.f.Name(), Template: tm, Role: m.role, Persistence: m.f.Persistence(),
			Injected: injected, InjectedAt: at, InjectStartedAt: began, ArrivedAfter: arrivedAfter(s.start, at, injected), Live: s.live[m.name], LiveChecked: s.checked, KnockedOutBy: s.knocked[m.name]}
	}
	r.mu.Unlock()
	ns := e.WithDefaults().Namespace
	for i := range out {
		if i >= len(r.in.Members) {
			break
		}
		in := r.in.Members[i].Instance
		if res, err := in.Resolve(ns); err == nil {
			out[i].Component = res.RootCause.Component
		}
		if fp, err := in.Footprint(ns); err == nil {
			for _, mk := range fp {
				if mk.Kind == action.Shared {
					continue
				}
				o, _ := splitField(mk)
				if n := norm(o); n != "*" && !slices.Contains(out[i].Objects, n) {
					out[i].Objects = append(out[i].Objects, n)
				}
			}
		}
	}
	for i, m := range r.members {
		if !out[i].Injected {
			continue
		}
		on, err := m.f.Active(ctx, e)
		out[i].ActiveKnown, out[i].ActiveAtEnd, out[i].ActiveReadAt = err == nil, on, r.now()
		if err != nil {
			out[i].Error = err.Error()
		}
		out[i].PulseEnded = fault.PulseEndedBy(m.f, e)
		out[i].Repaired = m.role == fault.RoleFault &&
			fault.RepairedAtEnd(out[i].Injected, out[i].ActiveKnown, out[i].ActiveAtEnd, out[i].PulseEnded)
	}
	return out
}

// MembersSample samples each injected member's Active now
// (fault.MemberSampler): a member's SampleActive when it has one (a template
// instance), else its Active; a member whose check reads the app is not read
// (Skip says why).
func (r *Runner) MembersSample(ctx context.Context, e env.Env) []fault.MemberActive {
	r.mu.Lock()
	s := r.st(e)
	var started []member
	for _, m := range r.members {
		if _, ok := s.injected[m.name]; ok {
			started = append(started, m)
		}
	}
	r.mu.Unlock()
	out := make([]fault.MemberActive, len(started))
	for i, m := range started {
		read := m.f.Active
		if s, ok := m.f.(fault.ActiveSampler); ok {
			if why := s.SampleSkip(e); why != "" {
				out[i] = fault.MemberActive{Name: m.name, Skip: why}
				continue
			}
			read = s.SampleActive
		}
		on, err := read(ctx, e)
		out[i] = fault.MemberActive{Name: m.name, Active: on, Err: err, At: r.now()}
	}
	return out
}

// arrivedAfter is a member's arrival in seconds after the first inject.
func arrivedAfter(start, at time.Time, injected bool) float64 {
	if !injected || start.IsZero() || at.Before(start) {
		return 0
	}
	return at.Sub(start).Round(time.Second).Seconds()
}

// Causes resolves the members' root causes for namespace ns.
func (r *Runner) Causes(ns string) ([]Cause, error) { return r.in.Causes(ns) }
