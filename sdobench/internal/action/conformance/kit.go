// Package conformance checks the action rules (see internal/action) for any
// action. Every action package calls Run from its tests with a simulated
// cluster (Sim); RunCluster runs the same checks against a real throwaway
// namespace when SDOBENCH_CONFORMANCE_NS is set.
package conformance

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Case is one action with arguments and a world it acts on.
type Case struct {
	Action action.Action
	Args   action.Args
	App    action.App
	// World builds a fresh simulated cluster (called once per check).
	World func() *Sim
	// Extra, when set, adds state the Sim cannot see (an in-process surge) to the comparison.
	Extra func() string
	// Tamper, when set, simulates someone else replacing everything Inject
	// changed with other values (an operator's own fix); Undo must then leave
	// it alone. Use it for actions that change objects (patch-field).
	Tamper func(*Sim)
	// Changes lists the kinds of object (short kind, as in Sim.Objects keys,
	// e.g. "networkpolicy", "cm") the real incident itself creates or deletes, so it shows
	// in the namespace. Rule 5 allows Inject to create or delete exactly those.
	Changes []string
}

type world struct {
	sim *Sim
	e   env.Env
	c   action.Call
	x   func() string
}

func (c Case) world(t *testing.T) world {
	s := c.World()
	dir := t.TempDir()
	e := env.Env{Namespace: s.Namespace, StateDir: dir, RepoRoot: dir}.WithRunner(s.Runner)
	return world{sim: s, e: e, c: action.Call{Args: c.Action.Spec().WithDefaults(c.Args), State: filepath.Join(dir, "state.json"), App: c.App}, x: c.Extra}
}

func (w world) state() string {
	s := w.sim.State()
	if w.x != nil {
		s += "|" + w.x()
	}
	return s
}

// Run checks the rules for one case.
func Run(t *testing.T, c Case) {
	t.Helper()
	ctx := context.Background()
	spec := c.Action.Spec()
	if err := spec.CheckArgs(spec.WithDefaults(c.Args)); err != nil {
		t.Fatalf("args: %v", err)
	}
	// Footprint: what a call touches is declared, well formed and stable.
	fp := action.FootprintOf(c.Action, spec.WithDefaults(c.Args))
	if len(fp) == 0 {
		t.Fatalf("footprint: the action declares nothing it touches for %v", c.Args)
	}
	if err := action.CheckMarks(fp); err != nil {
		t.Fatalf("%v", err)
	}
	if again := action.FootprintOf(c.Action, spec.WithDefaults(c.Args)); !reflect.DeepEqual(fp, again) {
		t.Fatalf("footprint: not stable: %v then %v", fp, again)
	}

	w := c.world(t)
	before := w.state()
	objs := w.sim.NamespaceObjects()
	visible := func() []string {
		var out []string
		for _, o := range w.sim.NamespaceObjects() {
			if !slices.ContainsFunc(c.Changes, func(k string) bool { return strings.HasPrefix(o, k+"/") }) {
				out = append(out, o)
			}
		}
		return out
	}
	objs = visible()
	if on, err := c.Action.Active(ctx, w.e, w.c); err != nil || on {
		t.Fatalf("rule 4: Active before Inject = %v, %v; want false, nil", on, err)
	}
	if err := c.Action.Undo(ctx, w.e, w.c); err != nil {
		t.Fatalf("rule 1: Undo before Inject: %v", err)
	}
	if got := w.state(); got != before {
		t.Fatalf("rule 1: Undo before Inject changed the state\n%s", diff(before, got))
	}

	if err := c.Action.Inject(ctx, w.e, w.c); err != nil {
		t.Fatalf("Inject: %v", err)
	}
	injected := w.state()
	if injected == before && !spec.Momentary {
		t.Fatalf("Inject changed nothing")
	}
	if on, err := c.Action.Active(ctx, w.e, w.c); err != nil || (!on && !spec.Momentary) {
		t.Fatalf("rule 4: Active after Inject = %v, %v; want true", on, err)
	}
	if got := visible(); !reflect.DeepEqual(got, objs) {
		t.Fatalf("rule 5: Inject created or deleted objects in the namespace: %v -> %v", objs, got)
	}
	if err := c.Action.Inject(ctx, w.e, w.c); err != nil {
		t.Fatalf("rule 3: second Inject: %v", err)
	}
	if got := w.state(); got != injected && !spec.Momentary {
		t.Fatalf("rule 3: second Inject changed more\n%s", diff(injected, got))
	}
	if err := c.Action.Undo(ctx, w.e, w.c); err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if on, err := c.Action.Active(ctx, w.e, w.c); err != nil || on {
		t.Fatalf("rule 4: Active after Undo = %v, %v; want false", on, err)
	}
	if got := w.state(); got != before && !spec.Momentary {
		t.Fatalf("rule 2: Undo did not restore the prior state\n%s", diff(before, got))
	}
	if err := c.Action.Undo(ctx, w.e, w.c); err != nil {
		t.Fatalf("rule 1: second Undo: %v", err)
	}
	if got := w.state(); got != before && !spec.Momentary {
		t.Fatalf("rule 1: second Undo changed the state")
	}

	// Rule 1 after a partial Inject: fail each command of a full Inject in turn.
	probe := c.world(t)
	probe.sim.Calls = nil
	if err := c.Action.Inject(ctx, probe.e, probe.c); err != nil {
		t.Fatalf("Inject (counting calls): %v", err)
	}
	calls := len(probe.sim.Calls)
	_ = c.Action.Undo(ctx, probe.e, probe.c)
	for k := 1; k <= calls; k++ {
		pw := c.world(t)
		start := pw.state()
		pw.sim.FailNext(k)
		_ = c.Action.Inject(ctx, pw.e, pw.c)
		pw.sim.FailNext(0)
		if err := c.Action.Undo(ctx, pw.e, pw.c); err != nil {
			t.Fatalf("rule 1: Undo after Inject failed at command %d (%s): %v", k, nth(pw.sim.Calls, k), err)
		}
		if got := pw.state(); got != start && !spec.Momentary {
			t.Fatalf("rule 1: Undo after Inject failed at command %d (%s) left changes\n%s", k, nth(pw.sim.Calls, k), diff(start, got))
		}
	}

	// Rule 2: a change made by someone else after Inject is left alone.
	if c.Tamper != nil {
		tw := c.world(t)
		if err := c.Action.Inject(ctx, tw.e, tw.c); err != nil {
			t.Fatalf("Inject: %v", err)
		}
		c.Tamper(tw.sim)
		fixed := tw.state()
		if err := c.Action.Undo(ctx, tw.e, tw.c); err != nil {
			t.Fatalf("Undo after someone else changed it: %v", err)
		}
		if got := tw.state(); got != fixed {
			t.Fatalf("rule 2: Undo overwrote a change made by someone else\n%s", diff(fixed, got))
		}
	}
}

func nth(calls []string, k int) string {
	if k-1 < len(calls) {
		return calls[k-1]
	}
	return "?"
}

// diff shows where two states first differ.
func diff(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	from := max(i-60, 0)
	cut := func(s string) string { return s[from:min(len(s), i+100)] }
	return "want ..." + cut(a) + "...\ngot  ..." + cut(b) + "..."
}
