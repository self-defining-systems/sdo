package onboard

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// argAliases maps an action argument to the target attribute that usually
// holds its value when the names differ.
var argAliases = map[string]string{"protocol": "kind", "object": "workload"}

// NewEntry writes the skeleton of an app-specific fault entry for one target
// and one action: the fault model, the match by target ID, the action's
// arguments (bound to the target's attributes where one fits, TODO
// otherwise), and TODO stubs for the parts that need judgment: symptom, root
// cause, evidence, fixes, rationale and provenance. The result parses; the
// linter reports the TODOs.
func NewEntry(name string, t targets.Target, actionName, app string) ([]byte, error) {
	a, ok := action.Get(actionName)
	if !ok {
		return nil, fmt.Errorf("unknown action %q (sdobench list shows them)", actionName)
	}
	spec := a.Spec()
	if !slices.Contains(spec.Targets, t.Kind) {
		return nil, fmt.Errorf("action %s does not apply to %s targets (only %v)", actionName, t.Kind, spec.Targets)
	}
	persistence := spec.Persistence
	if persistence == "" {
		persistence = action.PerArtifact
	}
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	w("name: %s\n", name)
	w("description: %q\n", "TODO(one sentence: what goes wrong, in the app's own terms)")
	w("fault_type: TODO   # %s\n", joinTypes())
	w("location: %s\n", t.Kind)
	w("trigger: immediate   # immediate, via rollout, on next restart, time-based, conditional\n")
	w("persistence: %s\n", persistence)
	w("family: environment   # environment, bad-change or latent\n")
	w("content: hand-written\n")
	w("match:\n  kind: %s\n  id: %q\n", t.Kind, t.ID)
	w("action: %s   # %s\n", actionName, spec.Describe)
	w("args:\n")
	var optional []string
	for _, arg := range spec.Args {
		attr := arg.Name
		if _, ok := t.Attrs[attr]; !ok {
			attr = argAliases[arg.Name]
		}
		if _, ok := t.Attrs[attr]; ok && attr != "" {
			w("  %s: \"{{target.%s}}\"\n", arg.Name, attr)
			continue
		}
		if !arg.Required {
			optional = append(optional, fmt.Sprintf("  # %s: %s", arg.Name, arg.Help))
			continue
		}
		w("  %s: TODO   # %s\n", arg.Name, oneLine(arg.Help))
	}
	for _, o := range optional {
		w("%s\n", oneLine(o))
	}
	component := "TODO"
	if wl, ok := t.Attrs["workload"].(string); ok && wl != "" {
		component = wl
	}
	w("symptom: %q\n", "TODO(what the journeys see: failed, slow or wrong answers, which ones, and what does not help)")
	w("root_cause:\n")
	w("  summary: %q\n", "TODO(the cause in one sentence, naming the component and what is wrong in it)")
	w("  component: %s\n", component)
	w("  mechanism: TODO   # %s\n", joinMechanisms())
	w("evidence:\n")
	w("  - signal: %q\n", "TODO(what an operator would see, in plain words)")
	w("    log: {workload: %s, pattern: 'TODO'}   # or kubectl + expect, store + expect, exec + expect\n", component)
	w("fixes:   # or grade_on: diagnosis when no operator action can restore users\n")
	w("  - name: %q\n", "TODO(what an operator would do; not the harness undo)")
	w("    effect: removes_cause\n")
	w("    steps:\n")
	w("      - kubectl: [TODO]\n")
	w("legitimate_removals: [TODO]\n")
	w("rationale: %q\n", "TODO(what the code does, file and line, and what was measured)")
	w("provenance:\n  app: %s\n  commit: TODO\n  code: [TODO]\n", app)
	return []byte(b.String()), nil
}

func oneLine(s string) string { return strings.ReplaceAll(s, "\n", " ") }

func joinTypes() string {
	var out []string
	for _, t := range template.FaultTypes {
		out = append(out, string(t))
	}
	return strings.Join(out, ", ")
}

func joinMechanisms() string {
	var out []string
	for m := range template.Mechanisms {
		out = append(out, m)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}
