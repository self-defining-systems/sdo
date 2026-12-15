// Package fault is the run loop's seam: the Fault interface that internal/run
// injects, keeps, checks and undoes. Faults are described as template entries
// and actions (internal/template, internal/action); template.AsFault adapts an
// instance to this interface. The registry is kept for code that looks a fault
// up by name; nothing registers built-in faults any more.
package fault

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

// Family groups faults: "environment", "bad-change" or "latent".
type Family string

const (
	Environment Family = "environment"
	BadChange   Family = "bad-change"
	Latent      Family = "latent"
)

// Persistence says what ends a fault.
type Persistence string

const (
	// PerInstance: only this pod is affected (one api replica starved). Replacing the pod legitimately ends it.
	PerInstance Persistence = "per-instance"
	// PerWorkload: survives pod restarts. The cause is outside the pod (a slow network link,
	// a slow disk, a misbehaving client). sdobench puts it back on a replacement pod.
	PerWorkload Persistence = "per-workload"
	// PerArtifact: lives in an image, config or rollout. Only changing the artifact (a rollback) removes it.
	PerArtifact Persistence = "per-artifact"
)

// Fault is one injectable incident.
type Fault interface {
	Name() string
	Family() Family
	Describe() string
	Persistence() Persistence
	// LegitimateRemovals lists the ways an operator may remove the cause, in plain words.
	// Empty means the cause cannot be removed from inside the namespace.
	LegitimateRemovals() []string
	Inject(ctx context.Context, e env.Env) error
	// Active reports, from outside the app, whether the fault is in effect right now
	// (node-side tc/cgroup/process state, or the Deployment's image and env).
	// A target that is not running yet means not active, not an error.
	Active(ctx context.Context, e env.Env) (bool, error)
	// Undo must be safe to call even if Inject partly failed.
	Undo(ctx context.Context, e env.Env) error
}

// Reapplier is optional. The run loop calls Reapply about every 2s while the window is open.
// It puts back whatever a pod restart removed and reports whether it did anything.
// Faults without it are re-injected when Active is false and Persistence is PerWorkload.
type Reapplier interface {
	Reapply(ctx context.Context, e env.Env) (bool, error)
}

// ResidueReader is optional: ResidueActive reports whether anything the fault
// put in place is still there (any one of its steps or members), the read
// after an undo (the reuse check, `undo-instance`, `active-instance`, a lane's
// post-run safety check). Active is the repair rule (every step in effect), so
// an undo that left one step behind reads inactive there.
type ResidueReader interface {
	ResidueActive(ctx context.Context, e env.Env) (bool, error)
}

// Residue is f's ResidueActive when it has one; a fault without a residue
// read falls back to its Active (the repair rule).
func Residue(ctx context.Context, f Fault, e env.Env) (bool, error) {
	if r, ok := f.(ResidueReader); ok {
		return r.ResidueActive(ctx, e)
	}
	return f.Active(ctx, e)
}

// Preparer is optional: Prepare puts a precondition of the fault in place (a
// backup taken before the loss). The run loop calls it right before the
// inject, outside the window; Inject still does it when Prepare was not called.
type Preparer interface {
	Prepare(ctx context.Context, e env.Env) error
}

// Delayer is optional: Delay is how long after inject the fault's last delayed
// step (a latent fault's trigger) starts. Before then the fault has not shown,
// so a window may not end healthy.
type Delayer interface {
	Delay() time.Duration
}

// Settler is optional: Settle is how long after a fix users need before they
// are judged clean (the entry's `settle`). Admission and suite runs wait the
// longer of it and their own settle period.
type Settler interface {
	Settle() time.Duration
}

// Pulser is optional: PulseEnd is how long after inject the fault's last
// pulse (a step that ends on its own while the others stay) is over; 0 when it
// has none. A metastable fault must keep hurting after that, so the run judges
// harm from there (internal/run/validity.go).
type Pulser interface {
	PulseEnd() time.Duration
}

// PulseObserver is optional, next to Pulser: PulseEndedAt is when the last
// pulse was really undone (the keeper's tick can be late), zero until one was.
// The run judges `hurts` from the later of that and the nominal PulseEnd.
type PulseObserver interface {
	PulseEndedAt(e env.Env) time.Time
}

// Windower is optional: a fault whose operator window is longer than the
// run's base window (a composite with several fault members).
type Windower interface {
	Window(base time.Duration) time.Duration
}

// Stager is optional: a fault that starts parts of itself after the first
// inject (a staggered composite's later members), from Reapply. Until Started,
// a Reapply may inject, so the run loop gives it an inject's time instead of a
// re-apply tick's, and no window ends (screen, early stop, operator done)
// before every part has started.
type Stager interface {
	Started(e env.Env) bool
}

// AllStarted is true unless f is a Stager that has not started every part.
func AllStarted(f Fault, e env.Env) bool {
	s, ok := f.(Stager)
	return !ok || s.Started(e)
}

// Composite is optional: a fault made of member faults (internal/composite).
// The run loop reads Members at the end of the window, before the undo, and
// grades each member on its own (cause removed or not, decoy changed or not).
type Composite interface {
	Members(ctx context.Context, e env.Env) []Member
}

// Member roles.
const (
	RoleFault = "fault"
	RoleDecoy = "decoy"
)

// Member is one member of a composite fault and what happened to it.
type Member struct {
	Name        string      `json:"name"`        // the member's name in the composite entry
	Fault       string      `json:"fault"`       // its instance ID
	Template    string      `json:"template"`    // its template
	Role        string      `json:"role"`        // RoleFault or RoleDecoy
	Persistence Persistence `json:"persistence"` // its own persistence
	Component   string      `json:"component"`   // its root cause's component
	// Objects are what it changes ("deploy/api", "configmap/app"), from its
	// footprint: a member injected after the run's snapshot would otherwise
	// show its own change as the operator's.
	Objects    []string  `json:"objects,omitempty"`
	Injected   bool      `json:"injected"`    // it was injected in this run
	InjectedAt time.Time `json:"injected_at"` // when (first inject) returned
	// InjectStartedAt is when that inject began: an inject that waits (for a
	// rollout) takes effect before it returns, so the effect lies between the
	// two. Evidence only (no verdict reads it); absent in older records.
	InjectStartedAt *time.Time `json:"inject_started_at,omitempty"`
	// ArrivedAfter is how long after the composite's first inject this member
	// was first injected, in seconds (a staggered member's arrival).
	ArrivedAfter float64 `json:"arrived_after_s,omitempty"`
	// Live: right after every member was injected, this one was in effect
	// (after one re-apply for a per-workload member). KnockedOutBy names the
	// member whose inject turned it off: the composition conflicts, which the
	// conflict rules should have caught; the run is then invalid.
	Live         bool   `json:"live"`
	LiveChecked  bool   `json:"live_checked"`
	KnockedOutBy string `json:"knocked_out_by,omitempty"`
	// ActiveKnown and ActiveAtEnd: its Active at the end of the window.
	ActiveKnown bool `json:"active_known"`
	ActiveAtEnd bool `json:"active_at_end"`
	// ActiveReadAt is when that read returned (not recorded: the run uses it
	// as the last repair-timing sample).
	ActiveReadAt time.Time `json:"-"`
	// PulseEnded: the harness itself ended the member's pulse (`for:`) in the
	// window, so its effect being gone is not a repair.
	PulseEnded bool `json:"pulse_ended,omitempty"`
	// Repaired: a fault member (not a decoy) that was injected and, read at
	// the end of the window before the undo, was known to be no longer in
	// effect, not because the harness ended its pulse.
	Repaired bool   `json:"repaired"`
	Error    string `json:"error,omitempty"`
	// RepairTiming is when it stopped being in effect, sampled in the window.
	RepairTiming
}

// RepairedAtEnd is the repaired verdict of one fault read at the end of the
// window, before the undo: its Active answer was known and false, and the
// harness did not end it (a pulse whose time was up).
func RepairedAtEnd(injected, activeKnown, activeAtEnd, pulseEnded bool) bool {
	return injected && activeKnown && !activeAtEnd && !pulseEnded
}

// PulseEndedBy reports whether the harness ended f's pulse in e's namespace.
func PulseEndedBy(f Fault, e env.Env) bool {
	po, ok := f.(PulseObserver)
	return ok && !po.PulseEndedAt(e).IsZero()
}

// ErrNoTarget means the pod or container to act on is not running (yet).
var ErrNoTarget = k8sfault.ErrNoTarget

var (
	mu       sync.Mutex
	registry = map[string]Fault{}
)

// Register adds a fault. It panics on a duplicate or empty name.
func Register(f Fault) {
	mu.Lock()
	defer mu.Unlock()
	if f.Name() == "" {
		panic("fault: empty name")
	}
	if _, ok := registry[f.Name()]; ok {
		panic("fault: duplicate " + f.Name())
	}
	registry[f.Name()] = f
}

// All returns all faults sorted by name.
func All() []Fault {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Fault, 0, len(registry))
	for _, f := range registry {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Get looks a fault up by name.
func Get(name string) (Fault, bool) {
	mu.Lock()
	defer mu.Unlock()
	f, ok := registry[name]
	return f, ok
}

// UndoNoter is optional: a fault says what its last undo in namespace e left
// out and why (a target an operator had already restored), for the run log
// and the record.
type UndoNoter interface {
	UndoNotes(e env.Env) []string
}

// Validator is optional: a fault that checks itself reports, for the run in
// namespace e, whether each step's own inject check read the damage right
// after the step ran. The run loop adds the second fact (the journeys
// degraded) from results it already has and records both (run.Validity).
type Validator interface {
	Validity(e env.Env) Validity
}

// Validity is what a fault knows about itself after an inject.
type Validity struct {
	// Takes is one entry per injected step with a state to read (momentary
	// steps have none).
	Takes []TakeFact `json:"takes,omitempty"`
}

// TakeFact is one step's inject check: OK when the step's own check (its
// Active) read the damage after the step ran.
type TakeFact struct {
	Step   int    `json:"step"` // 1-based
	Action string `json:"action"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	// Unchecked: the check was cut short (its context ended, the fault was
	// undone, or it was still reading when the run asked) and says nothing
	// about the fault.
	Unchecked bool `json:"unchecked,omitempty"`
}
