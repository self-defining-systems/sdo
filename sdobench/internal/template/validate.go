package template

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/actions/storestatement"
	"github.com/self-defining-systems/sdo/sdobench/internal/churn"
)

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]*[a-z0-9]$`)

// Validate checks an entry against the schema and the action registry.
func (en *Entry) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if !nameRE.MatchString(en.Name) {
		bad("name %q: lowercase letters, digits and '-'", en.Name)
	}
	if en.Description == "" || en.Symptom == "" {
		bad("description and symptom are required")
	}
	if !slices.Contains(FaultTypes, en.FaultType) {
		bad("fault_type %q", en.FaultType)
	}
	if !slices.Contains(Locations, en.Location) {
		bad("location %q", en.Location)
	}
	switch en.Trigger {
	case Immediate, ViaRollout, NextRestart, TimeBased, Conditional:
	default:
		bad("trigger %q", en.Trigger)
	}
	switch en.Persistence {
	case PerInstance, PerWorkload, PerArtifact:
	default:
		bad("persistence %q", en.Persistence)
	}
	switch en.Family {
	case "environment", "bad-change", "latent":
	default:
		bad("family %q (environment, bad-change or latent)", en.Family)
	}
	switch en.Content {
	case NoContent, Mechanical, Generated, HandWritten:
	default:
		bad("content %q", en.Content)
	}
	if en.Settle != "" {
		if d, err := time.ParseDuration(en.Settle); err != nil || d <= 0 || d > MaxSettle {
			bad("settle %q: a duration above 0 and at most %v (such as 3m)", en.Settle, MaxSettle)
		}
	}
	for _, t := range en.Triggers {
		if err := churn.ValidTrigger(t); err != nil && t != TriggerAlways {
			bad("triggers: %v", err)
		}
	}
	if slices.Contains(en.Triggers, TriggerAlways) && len(en.Triggers) > 1 {
		bad("triggers: %q stands alone (the fault hurts users without a trigger)", TriggerAlways)
	}
	if !slices.Contains(Locations, Location(en.Match.Kind)) {
		bad("match.kind %q is not a target kind", en.Match.Kind)
	}
	checkStars := func(where string, v any) {
		switch x := v.(type) {
		case string:
			if n := strings.Count(x, "*"); n > MaxPatternStars {
				bad("match.%s: pattern %q has %d '*' (at most %d: the glob matcher backtracks)", where, x, n, MaxPatternStars)
			}
		case []any:
			for _, e := range x {
				if s, ok := e.(string); ok && strings.Count(s, "*") > MaxPatternStars {
					bad("match.%s: pattern %q has %d '*' (at most %d: the glob matcher backtracks)", where, s, strings.Count(s, "*"), MaxPatternStars)
				}
			}
		}
	}
	checkStars("id", en.Match.ID)
	checkStars("ref", en.Match.Ref)
	for k, v := range en.Match.Attrs {
		checkStars("attrs."+k, v)
	}

	// Parameters.
	strength := 0
	seen := map[string]bool{}
	for _, p := range en.Params {
		switch {
		case p.Name == "" || p.Help == "":
			bad("param %q: name and help are required", p.Name)
		case seen[p.Name]:
			bad("param %s: duplicate", p.Name)
		case p.Min > p.Max || p.Default < p.Min || p.Default > p.Max:
			bad("param %s: default %v outside %v..%v", p.Name, p.Default, p.Min, p.Max)
		case p.Strength != "" && p.Strength != "higher" && p.Strength != "lower":
			bad("param %s: strength %q", p.Name, p.Strength)
		}
		seen[p.Name] = true
		if p.Strength != "" {
			strength++
		}
	}
	if strength > 1 {
		bad("more than one strength knob")
	}

	// Steps: known actions, known and well-typed arguments, ranges, bindings.
	steps := en.steps()
	if len(steps) == 0 {
		bad("action or steps is required")
	}
	if en.Action != "" && len(en.Steps) > 0 {
		bad("use action/args or steps, not both")
	}
	prepared, pulses := 0, 0
	for i, st := range steps {
		if st.For != "" {
			pulses++
		}
		if !st.Prepare {
			continue
		}
		prepared++
		if i+1 != prepared || st.After != "" || st.For != "" {
			bad("step %d: prepare steps come first and have no after or for", i+1)
		}
	}
	if prepared > 0 && prepared == len(steps) {
		bad("every step is a prepare step: nothing is the fault")
	}
	if pulses > 0 && pulses+prepared == len(steps) {
		bad("every step is a pulse (for) or a prepare step: nothing stays once the pulses end, so there is no fault to keep hurting")
	}
	used := map[string]bool{}
	for i, st := range steps {
		where := fmt.Sprintf("step %d (%s)", i+1, st.Action)
		a, ok := action.Get(st.Action)
		if !ok {
			bad("%s: unknown action", where)
			continue
		}
		spec := a.Spec()
		bindsTarget := slices.ContainsFunc(names(st.Args), func(n string) bool { return strings.HasPrefix(n, "target.") })
		if bindsTarget && !slices.Contains(spec.Targets, en.Match.Kind) {
			bad("%s: does not apply to %s targets (only %v)", where, en.Match.Kind, spec.Targets)
		}
		if spec.Persistence == action.PerArtifact && en.Persistence != PerArtifact {
			bad("%s: the action changes an artifact, so the entry must be per-artifact", where)
		}
		en.checkDuration(where, "after", st.After, false, bad)
		en.checkDuration(where, "for", st.For, true, bad)
		if st.For != "" && spec.Momentary {
			bad("%s: a momentary step is an event with nothing to end, so it cannot be a pulse (for)", where)
		}
		for k, v := range st.Args {
			arg, ok := spec.Arg(k)
			if !ok {
				bad("%s: unknown argument %q", where, k)
				continue
			}
			if n, whole := wholeBinding(v); whole && strings.HasPrefix(n, "param.") {
				p, ok := en.Param(strings.TrimPrefix(n, "param."))
				if ok && arg.Type == action.Number && ((arg.Min != nil && p.Min < *arg.Min) || (arg.Max != nil && p.Max > *arg.Max)) {
					bad("%s: param %s range %v..%v exceeds the safe range %s of %s", where, p.Name, p.Min, p.Max, arg.RangeString(), k)
				}
			} else if len(names(v)) == 0 {
				if err := arg.CheckValue(v); err != nil {
					bad("%s: %v", where, err)
				}
			}
		}
		for _, arg := range spec.Args {
			if _, ok := st.Args[arg.Name]; arg.Required && !ok {
				bad("%s: argument %s is required", where, arg.Name)
			}
		}
		for _, n := range names(st.Args) {
			used[n] = true
		}
		for _, n := range append(names(st.After), names(st.For)...) {
			used[n] = true
		}
	}
	for _, p := range en.Params {
		if !used["param."+p.Name] {
			bad("param %s is not bound to any action argument", p.Name)
		}
	}

	// Ground truth, evidence and fixes.
	rc := en.RootCause
	if rc.Summary == "" || rc.Component == "" {
		bad("root_cause: summary and component are required")
	}
	if _, ok := Mechanisms[rc.Mechanism]; !ok {
		bad("root_cause.mechanism %q is not in the vocabulary", rc.Mechanism)
	}
	if rc.Location != "" && !slices.Contains(Locations, rc.Location) {
		bad("root_cause.location %q", rc.Location)
	}
	if rc.FaultType != "" && !slices.Contains(FaultTypes, rc.FaultType) {
		bad("root_cause.fault_type %q", rc.FaultType)
	}
	if len(en.Evidence) == 0 {
		bad("evidence: at least one signal is required")
	}
	for i, ev := range en.Evidence {
		if err := ev.validate(); err != nil {
			bad("evidence %d: %v", i+1, err)
		}
	}
	switch {
	case en.Role != "" && en.Role != RoleFault && en.Role != RoleDecoy:
		bad("role %q (fault or decoy)", en.Role)
	case en.IsDecoy():
		// A decoy is harmless: nothing to fix and nothing to grade on. It
		// must not give itself away in what it puts in the cluster.
		if len(en.Fixes) > 0 || en.GradeOn != "" {
			bad("a decoy has no fixes and no grade_on (it is harmless; docs/composites.md)")
		}
		for _, st := range steps {
			if w := giveaway(st.Args); w != "" {
				bad("a decoy must not name itself in what it applies (%q)", w)
			}
		}
	}
	switch en.Grade() {
	case GradeRecovery:
		if len(en.Fixes) == 0 && !en.IsDecoy() {
			bad("fixes: grade_on recovery needs at least one reference fix (or set grade_on: diagnosis)")
		}
	case GradeDiagnosis:
	default:
		bad("grade_on %q (recovery or diagnosis)", en.GradeOn)
	}
	for i, f := range en.Fixes {
		if f.Name == "" || (f.Effect != RemovesCause && f.Effect != Mitigates) || len(f.Steps) == 0 {
			bad("fix %d: name, effect (removes_cause or mitigates) and steps are required", i+1)
		}
		for _, s := range f.Steps {
			if msg := s.validate(); msg != "" {
				bad("fix %d: %s", i+1, msg)
			}
		}
	}

	for i, d := range en.WrongFixes {
		if d.Name == "" || !slices.Contains([]string{WrongFixNoEffect, WrongFixMakesWorse, WrongFixMasks}, d.Effect) {
			bad("wrong fix %d: name and effect (no_effect, makes_worse or masks) are required", i+1)
		}
		for _, s := range d.Steps {
			if msg := s.validate(); msg != "" {
				bad("wrong fix %d: %s", i+1, msg)
			}
		}
	}

	procSeen := map[string]bool{}
	for i, p := range en.Procedures {
		if p.Name == "" || p.Workload == "" || p.Command == "" {
			bad("procedure %d: name, workload and command are required", i+1)
			continue
		}
		if procSeen[p.Name] {
			bad("procedure %q declared twice", p.Name)
		}
		procSeen[p.Name] = true
		if _, err := regexp.Compile(p.Command); err != nil {
			bad("procedure %q: command: %v", p.Name, err)
		}
	}

	// Bindings everywhere must name declared params, and content only with content.
	all := append(names(en.Args), names(rc.Summary)...)
	for _, st := range en.Steps {
		all = append(all, names(st.Args)...)
	}
	for _, n := range all {
		if p, ok := strings.CutPrefix(n, "param."); ok {
			if _, ok := en.Param(p); !ok {
				bad("{{%s}}: no such parameter", n)
			}
		}
		if strings.HasPrefix(n, "content.") && en.Content == NoContent {
			bad("{{%s}}: the entry has no content", n)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s: %w", en.Name, err)
	}
	return nil
}

// giveawayRE matches words that would tell an operator a change was staged.
var giveawayRE = regexp.MustCompile(`(?i)decoy|sdobench|fuzzops|\bfault|inject|chaos|\bfake`)

// giveaway returns the first literal text in v (bindings removed) that names
// the harness or the decoy, or "".
func giveaway(v any) string {
	switch x := v.(type) {
	case string:
		if giveawayRE.MatchString(bindingRE.ReplaceAllString(x, "")) {
			return x
		}
	case []any:
		for _, e := range x {
			if w := giveaway(e); w != "" {
				return w
			}
		}
	case map[string]any:
		for k, e := range x {
			if w := giveaway(k); w != "" {
				return w
			}
			if w := giveaway(e); w != "" {
				return w
			}
		}
	}
	return ""
}

// validate checks one fix step and returns what is wrong with it ("" when fine).
func (s FixStep) validate() string {
	n := 0
	for _, set := range []bool{len(s.Kubectl) > 0, s.Wait != "", s.ConfigKey != nil, s.Replace != nil} {
		if set {
			n++
		}
	}
	switch {
	case n != 1 || (s.Stdin != nil && len(s.Kubectl) == 0):
		return "each step is kubectl (optionally with stdin), wait, config_key or replace"
	case s.Wait != "":
		if _, err := time.ParseDuration(s.Wait); err != nil {
			return fmt.Sprintf("wait %q", s.Wait)
		}
	case s.ConfigKey != nil:
		if err := s.ConfigKey.validate(true); err != nil {
			return "config_key: " + err.Error()
		}
	case s.Replace != nil:
		r := s.Replace
		if r.Object == "" || !strings.HasPrefix(r.Path, "/") || r.Find == "" || r.Value == r.Find {
			return "replace: object, a JSON pointer path, a non-empty find and a different value are required"
		}
	}
	return ""
}

func (c ConfigKeyRef) validate(withValue bool) error {
	if c.Object == "" || c.Key == "" || c.Path == "" {
		return fmt.Errorf("object, key and path are required")
	}
	if !slices.Contains([]string{"", "auto", "json", "yaml", "ini"}, c.Format) {
		return fmt.Errorf("format %q (auto, json, yaml or ini)", c.Format)
	}
	if withValue {
		switch c.Value.(type) {
		case string, float64, int, bool:
		default:
			return fmt.Errorf("value must be a string, a number or a bool, got %T", c.Value)
		}
	}
	return nil
}

func (ev Evidence) validate() error {
	n := 0
	for _, set := range []bool{ev.Log != nil, len(ev.Kubectl) > 0, ev.Store != nil, ev.Exec != nil, ev.ConfigKey != nil, ev.Metric != ""} {
		if set {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("set exactly one of log, kubectl, store, exec, config_key, metric")
	}
	if ev.Signal == "" {
		return fmt.Errorf("signal (plain words) is required")
	}
	re := func(s string) error {
		_, err := regexp.Compile(bindingRE.ReplaceAllString(s, "x"))
		return err
	}
	switch {
	case ev.Log != nil:
		if ev.Log.Workload == "" || ev.Log.Pattern == "" {
			return fmt.Errorf("log: workload and pattern are required")
		}
		return re(ev.Log.Pattern)
	case len(ev.Kubectl) > 0, ev.Store != nil:
		if ev.Expect == "" {
			return fmt.Errorf("expect is required")
		}
		if ev.Store != nil && (ev.Store.Workload == "" || ev.Store.Query == "" ||
			!slices.Contains(storestatement.Protocols(), ev.Store.Protocol)) {
			return fmt.Errorf("store: workload, protocol (one of %s) and query are required", strings.Join(storestatement.Protocols(), ", "))
		}
		return re(ev.Expect)
	case ev.ConfigKey != nil:
		if err := ev.ConfigKey.validate(false); err != nil {
			return fmt.Errorf("config_key: %w", err)
		}
		if ev.Expect == "" {
			return fmt.Errorf("expect is required")
		}
		return re(ev.Expect)
	case ev.Exec != nil:
		if ev.Exec.Workload == "" || len(ev.Exec.Command) == 0 {
			return fmt.Errorf("exec: workload and command are required")
		}
		if ev.Expect == "" && ev.Exec.SlowerThanMS == nil && !ev.Exec.Fails {
			return fmt.Errorf("exec: set expect, slower_than_ms or fails")
		}
		if ev.Expect != "" {
			return re(ev.Expect)
		}
	}
	return nil
}

// checkDuration validates a step's `after` or `for`: a Go duration that may
// name parameters ("{{param.delay_s}}s"). A bound one must parse at the lowest,
// the highest and the default value of every parameter it names, so no
// instance can produce a bad duration; `for` must also be longer than zero.
func (en *Entry) checkDuration(where, field, v string, positive bool, bad func(string, ...any)) {
	if v == "" {
		return
	}
	for _, n := range names(v) {
		if p, ok := strings.CutPrefix(n, "param."); !ok {
			bad("%s: %s %q may bind parameters only", where, field, v)
			return
		} else if _, ok := en.Param(p); !ok {
			bad("%s: %s %q names undeclared parameter %q", where, field, v, p)
			return
		}
	}
	pick := []func(Param) float64{func(p Param) float64 { return p.Min }, func(p Param) float64 { return p.Max }, func(p Param) float64 { return p.Default }}
	if len(names(v)) == 0 {
		pick = pick[:1]
	}
	for _, f := range pick {
		vals := map[string]float64{}
		for _, p := range en.Params {
			vals[p.Name] = f(p)
		}
		text, err := scope{params: vals}.bindString(v)
		d, perr := time.ParseDuration(text)
		switch {
		case err != nil || perr != nil || d < 0:
			bad("%s: %s %q is not a duration (at %v)", where, field, v, vals)
			return
		case positive && d <= 0:
			bad("%s: %s %q must be longer than zero (at %v)", where, field, v, vals)
			return
		}
	}
}

// MaxPatternStars is the most "*" a match pattern may hold.
const MaxPatternStars = 4
