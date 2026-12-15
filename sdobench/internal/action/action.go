// Package action is the action contract: an action is a reusable fault
// mechanism (delay a link, throttle a cgroup, patch a field, ...). It declares
// its arguments with types, units and safe ranges, which target kinds it
// applies to, its blast radius and persistence, and implements Inject, Active
// and Undo. Template entries (internal/template) bind an action's arguments to
// a target, parameters and content. Actions live in internal/actions/<name>/,
// one directory each, and register themselves from init().
//
// Every action obeys these rules; internal/action/conformance checks them:
//
//  1. Undo is safe after a partial or missing Inject.
//  2. Undo restores the exact prior state (what Inject captured), and only
//     where the system still holds the injected value.
//  3. Inject is idempotent: a second Inject changes nothing more.
//  4. Active is read from outside the app and agrees with Inject and Undo:
//     true after Inject, false after Undo (a missing target is false, not an error).
//  5. Inject creates nothing in the app namespace that the real incident
//     would not show (no helper pods, jobs, config maps or labels).
package action

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Blast radius: how much of the app one call can affect.
const (
	BlastPod       = "pod"
	BlastWorkload  = "workload"
	BlastNamespace = "namespace"
)

// Persistence: what ends the effect. The values match the template persistence.
const (
	PerInstance = "per-instance" // replacing the affected pod ends it
	PerWorkload = "per-workload" // the cause is outside the pod; re-applied on replacement pods
	PerArtifact = "per-artifact" // lives in an object, image, config or stored data
)

// Spec declares an action.
type Spec struct {
	Name     string `json:"name"`
	Describe string `json:"describe"`
	Args     []Arg  `json:"args"`
	// Targets lists the target kinds (internal/targets) the action applies to.
	Targets []string `json:"targets"`
	// Requires says in plain words what the target must have ("" = nothing more).
	Requires    string `json:"requires,omitempty"`
	Blast       string `json:"blast_radius"`
	Persistence string `json:"persistence"`
	// Momentary actions cause an event (a kill) rather than a state: Active is
	// true only until the system replaced what was hit, and Undo has nothing to put back.
	Momentary bool `json:"momentary,omitempty"`
	// InProcess actions run inside the sdobench process (a traffic surge) and
	// end when it exits.
	InProcess bool `json:"in_process,omitempty"`
	// NodeLevel actions reach into the cluster's nodes (a cgroup, a qdisc, an image in the node's runtime):
	// they need a lane whose nodes can be exec'd into (env.Env.HasNodes) and are refused on one without.
	NodeLevel bool `json:"node_level,omitempty"`
	// ImageMirror marks a NodeLevel action whose only node access is delivering an image built on the host: it also
	// runs on a lane whose nodes cannot be reached but that has an image mirror (env.Env.HasImageMirror).
	ImageMirror bool `json:"image_mirror,omitempty"`
	// ActiveReadsApp: Active sends the app a request or opens a session in one
	// of its stores (an HTTP call, a statement run in a database pod), so it
	// loads what users and the operator see. Such a check must only read (a
	// GET, a SELECT, a dry run). The window samples it at the slower app
	// cadence with a short per-read timeout, one read at a time
	// (run.Config.ActiveAppEvery), instead of the cluster cadence.
	ActiveReadsApp bool `json:"active_reads_app,omitempty"`
}

// Call is one use of an action: resolved arguments and where to keep captured state.
type Call struct {
	Args Args
	// State is a file path, unique to this instance and step, where the action
	// keeps what it captured before changing anything. It is outside the app
	// namespace and survives a restart of sdobench.
	State string
	// App gives in-process actions the app's entry and traffic definition.
	App App
}

// App is what an action may need to know about the app beyond the cluster.
type App struct {
	// BaseURL returns the entry address users reach (nil: env.BaseURL()).
	BaseURL func(ctx context.Context, e env.Env) (string, error)
	// Journeys is the pack's journeys file ("" = the built-in shop checker).
	Journeys string
}

// Action is a fault mechanism.
type Action interface {
	Spec() Spec
	Inject(ctx context.Context, e env.Env, c Call) error
	// Active reports, from outside the app, whether the effect is in place now.
	Active(ctx context.Context, e env.Env, c Call) (bool, error)
	// Undo restores what Inject captured; safe after a partial or missing Inject.
	Undo(ctx context.Context, e env.Env, c Call) error
}

// ErrOperatorActed is what Inject returns (wrapped) when the object it would
// write was changed or removed by someone else since the action applied it. An
// operator's own fix must never be written over, so the template runner stops
// applying that step instead of treating it as a failure.
var ErrOperatorActed = errors.New("changed by someone else since it was applied; not applied again")

// CallChecker is optional: an action that can refuse a combination of
// arguments from the arguments alone (a manifest that is not the kind it is
// declared as) says so. Instance.Resolve calls it, so `sdobench fault check`
// and instance validation find the mistake offline.
type CallChecker interface {
	CheckCall(a Args) error
}

// CallLinter is optional: an action that can tell, from the arguments as an
// entry writes them (bindings not yet resolved), what is probably a mistake
// says so. `sdobench fault lint` reports errs as errors and warns as warnings.
type CallLinter interface {
	LintCall(a Args) (errs, warns []string)
}

// Superseder is optional: an action whose steps can write the same thing says
// when a step that runs later in the entry (by its `after`, then by its place
// in the steps) takes over what an earlier one wrote (two patch-field `set`
// steps on one path: the later value is the one that stays). The earlier step
// then reads active while the later one does, instead of failing the entry's
// Active because its own value was replaced by design.
type Superseder interface {
	SupersededBy(earlier, later Args) bool
}

// PreFault is what a stateful step reads of its own target before its undo
// would write: whether the target already holds exactly the state the step
// captured before the inject (someone restored it), and when the target was
// last written (zero when the target has no write time, such as a row in a
// store).
type PreFault struct {
	At      bool
	Written time.Time
	Target  string // what was read, for the run log ("cm/web /data/app.conf")
}

// PreFaultReader is optional: a stateful action that captured its target's
// prior state reads whether the target already holds it again. known is false
// when nothing was captured (the step never ran) or the target is gone. The
// template runner skips the whole undo of an instance whose every stateful
// step reads At, restarts included, when the restarted workloads already run
// pods started after the restore (Rereader).
type PreFaultReader interface {
	PreFault(ctx context.Context, e env.Env, c Call) (pf PreFault, known bool, err error)
}

// Rereader is optional: a momentary step whose undo makes a workload read
// restored state again (a restart). Reread reports whether that undo is
// unnecessary: it would restart nothing, or every live pod of the workload
// started after since (a zero since is never after). Workload names it.
type Rereader interface {
	Reread(ctx context.Context, e env.Env, c Call, since time.Time) (bool, error)
	Workload(c Call) string
}

// MomentaryWith is optional: an action that is an event for some arguments
// and a state for others (a kill, as opposed to a freeze) says so per call.
type MomentaryWith interface {
	MomentaryWith(a Args) bool
}

// IsMomentary reports whether a use of the action with these arguments is an
// event rather than a state.
func IsMomentary(a Action, args Args) bool {
	if a.Spec().Momentary {
		return true
	}
	m, ok := a.(MomentaryWith)
	return ok && m.MomentaryWith(args)
}

var (
	mu       sync.Mutex
	registry = map[string]Action{}
)

// Register adds an action. It panics on a bad spec or a duplicate name.
func Register(a Action) {
	mu.Lock()
	defer mu.Unlock()
	s := a.Spec()
	if err := s.check(); err != nil {
		panic("action: " + err.Error())
	}
	if _, ok := registry[s.Name]; ok {
		panic("action: duplicate " + s.Name)
	}
	registry[s.Name] = a
}

func (s Spec) check() error {
	if s.Name == "" || s.Describe == "" {
		return fmt.Errorf("%q: name and describe are required", s.Name)
	}
	if len(s.Targets) == 0 {
		return fmt.Errorf("%s: no target kinds", s.Name)
	}
	switch s.Blast {
	case BlastPod, BlastWorkload, BlastNamespace:
	default:
		return fmt.Errorf("%s: blast radius %q", s.Name, s.Blast)
	}
	switch s.Persistence {
	case PerInstance, PerWorkload, PerArtifact:
	default:
		return fmt.Errorf("%s: persistence %q", s.Name, s.Persistence)
	}
	seen := map[string]bool{}
	strength := 0
	for _, a := range s.Args {
		if err := a.check(); err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		if seen[a.Name] {
			return fmt.Errorf("%s: duplicate arg %s", s.Name, a.Name)
		}
		seen[a.Name] = true
		if a.Strength != "" {
			strength++
		}
	}
	if strength > 1 {
		return fmt.Errorf("%s: more than one strength knob", s.Name)
	}
	return nil
}

// Get looks an action up by name.
func Get(name string) (Action, bool) {
	mu.Lock()
	defer mu.Unlock()
	a, ok := registry[name]
	return a, ok
}

// All returns every action sorted by name.
func All() []Action {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Action, 0, len(registry))
	for _, a := range registry {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Spec().Name < out[j].Spec().Name })
	return out
}
