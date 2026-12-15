package onboard

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Family is what the offline check says about one parameterized fault family:
// the entry bound to every matching target of the app's inventory, and the
// instances `sdobench fault admit` runs live. A family is admitted at its
// strongest point and one mild point on the target its impact claim is about,
// plus the ends of any parameter that has no strength direction; the other
// points inherit the verdict only along the strength diagonal and only within
// the same match.
type Family struct {
	Entry    *template.Entry
	Findings []Finding
	// Instances is one per matching target, in target ID order, at the
	// entry's strongest point (what the claim is about and a suite runs).
	Instances []template.Instance
	// Target is the target the admission points are on: the first bound
	// target the impact claim covers ("" when none is bound).
	Target string
	// Strongest and Mild are the IDs of the two admission points on Target
	// (equal when the family has no strength parameter).
	Strongest, Mild string
	// Extra are the admission points of parameters without a strength
	// direction: each at both ends, the rest at the strongest point.
	Extra []AdmitPoint
}

// AdmitPoint is one extra admission point: why it runs and its instance ID.
type AdmitPoint struct{ Label, ID string }

// CheckFamily checks one app-specific entry as a family with no live cluster:
// lint, the harm claim against the pack's journeys and the harm floor, the
// binding to every matching target, undo exactness and evidence against the
// inventory, and the admission points rendered (not only range-checked). m is
// the pack's static inventory (targets.json, a sanitized snapshot: an
// approximation of what a live inject discovers); spec its journeys (nil skips
// the checks that need them).
func CheckFamily(en *template.Entry, m *targets.Map, spec *journey.Spec) Family {
	f := Family{Entry: en}
	var fs findings
	fs = append(fs, LintEntry(en, m)...)
	checkImpact(&fs, en, spec)

	tgs := append([]targets.Target(nil), m.Targets...)
	sort.Slice(tgs, func(i, j int) bool { return tgs[i].ID < tgs[j].ID })
	have := map[string]bool{}
	for _, t := range tgs {
		if w, ok := t.Attrs["workload"].(string); ok {
			have[w] = true
		}
	}
	seen := map[string]bool{}
	add := func(level, format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if !seen[level+msg] {
			seen[level+msg] = true
			fs.add(level, en.Name, "%s", msg)
		}
	}
	// resolve renders an instance and checks undo, evidence and omitted values on it.
	resolve := func(in template.Instance, what string) bool {
		res, err := in.Resolve(m.Namespace)
		if err != nil {
			add(Error, "%s %s: %v", what, in.Target.ID, err)
			return false
		}
		checkUndo(add, res)
		for _, ev := range res.Evidence {
			for _, w := range evidenceWorkloads(ev) {
				if w != "" && !have[w] {
					add(Error, "evidence: workload %q is not in the app's inventory (bound to %s)", w, in.Target.ID)
				}
			}
		}
		if targets.HasOmittedValue(in.Target) {
			add(Warn, "%s uses a value the saved inventory does not keep; a live inject discovers it, here it is a placeholder", in.Target.ID)
		}
		return true
	}

	strong, mild := en.Points()
	var claimed *template.Instance
	for _, tg := range tgs {
		if !en.Matches(tg) {
			continue
		}
		in, err := template.New(en, tg, strong, nil)
		if err != nil {
			add(Error, "bind %s: %v", tg.ID, err)
			continue
		}
		f.Instances = append(f.Instances, in)
		resolve(in, "bind")
	}
	for i := range f.Instances {
		if en.Impact.Covers(f.Instances[i].Target) {
			claimed = &f.Instances[i]
			break
		}
	}
	switch {
	case len(f.Instances) == 0:
	case en.Impact != nil && en.Impact.Target != "" && claimed == nil:
		add(Error, "impact: target %q matches none of the %d targets the family binds to", en.Impact.Target, len(f.Instances))
	case claimed == nil || en.Impact == nil || en.Impact.Target == "":
		claimed = &f.Instances[0]
		add(Warn, "impact: names no target; the admission points are on %s, the first bound target (name the target the share is about)", claimed.Target.ID)
	}
	if claimed != nil {
		f.Target = claimed.Target.ID
		point := func(label string, params map[string]float64) string {
			p, err := template.New(en, claimed.Target, params, claimed.Content)
			if err == nil && resolve(p, label+" point") {
				return p.ID()
			}
			if err == nil {
				return ""
			}
			add(Error, "%s point on %s: %v", label, claimed.Target.ID, err)
			return ""
		}
		f.Strongest = point("strongest", strong)
		f.Mild = f.Strongest
		if len(mild) > 0 {
			f.Mild = point("mild", mild)
		}
		have := map[string]bool{f.Strongest: true, f.Mild: true}
		for _, params := range en.ExtremePoints() {
			if id := point("extreme", params); id != "" && !have[id] {
				have[id] = true
				f.Extra = append(f.Extra, AdmitPoint{Label: "ends of a parameter with no direction", ID: id})
			}
		}
	}
	f.Findings = fs
	return f
}

func evidenceWorkloads(ev template.Evidence) []string {
	switch {
	case ev.Log != nil:
		return []string{ev.Log.Workload}
	case ev.Store != nil:
		return []string{ev.Store.Workload}
	case ev.Exec != nil:
		return []string{ev.Exec.Workload}
	}
	return nil
}

// checkImpact holds the harm claim to the floor and to the journeys: an
// estimate made before anything runs, so a family that cannot hurt enough is
// refused before it costs a live run.
func checkImpact(fs *findings, en *template.Entry, spec *journey.Spec) {
	where := en.Name
	im := en.Impact
	if im == nil {
		fs.add(Error, where, "impact: a family states the journeys it hurts and the share of user requests failing at its strongest parameter")
		return
	}
	if len(im.Journeys) == 0 {
		fs.add(Error, where, "impact: name the journeys the family hurts")
	}
	if strings.TrimSpace(im.Basis) == "" {
		fs.add(Error, where, "impact: basis is required: the journey weights, and why those requests fail at the strongest point")
	}
	switch {
	case im.Share <= 0 || im.Share > 1:
		fs.add(Error, where, "impact: share %v is not a fraction of requests (0..1]", im.Share)
		return
	case im.Share < template.HarmFloor && im.BelowFloor != nil:
		if strings.TrimSpace(*im.BelowFloor) == "" {
			fs.add(Error, where, "impact: below_floor needs a reason that cites the measured admission run")
		} else {
			fs.add(Warn, where, "impact: estimated share %.0f%% is below the harm floor of %.0f%%; kept because: %s", im.Share*100, template.HarmFloor*100, strings.TrimSpace(*im.BelowFloor))
		}
	case im.Share < template.HarmFloor:
		fs.add(Error, where, "impact: estimated share %.0f%% is below the harm floor of %.0f%%: do not write this family; widen what it hits or find a stronger mechanism", im.Share*100, template.HarmFloor*100)
	}
	if spec == nil {
		return
	}
	named := map[string]bool{}
	for _, n := range im.Journeys {
		named[n] = true
	}
	var total, hit, writes, writesHit float64
	have := map[string]bool{}
	flows := map[string]string{}
	for _, j := range spec.Journeys {
		have[j.Name] = true
		total += j.Weight
		if len(j.Before) > 0 {
			var steps []string
			for _, p := range j.Before {
				steps = append(steps, p.Request.Method+" "+p.Request.Path)
			}
			flows[j.Name] = strings.Join(steps, ", ")
		}
		if named[j.Name] {
			hit += j.Weight
		}
		if j.Write {
			writes += j.Weight
			if named[j.Name] {
				writesHit += j.Weight
			}
		}
	}
	for _, n := range im.Journeys {
		if !have[n] {
			fs.add(Error, where, "impact: journey %q is not in the pack's journeys", n)
		}
	}
	// The unit is the admission bar's: requests the checker sends. A share
	// readback_share of them are readbacks of earlier writes (spread over the
	// write journeys); a named write journey can fail on its own request and on
	// its readbacks, so the bound counts both.
	carried := 0.0
	if total > 0 {
		carried = hit / total
		if writes > 0 {
			rs := spec.ReadbackChance()
			carried = (1-rs)*hit/total + rs*writesHit/writes
		}
	}
	if total > 0 && im.Share > carried+0.005 {
		var more []string
		for _, j := range spec.Journeys {
			if f, ok := flows[j.Name]; ok && !named[j.Name] {
				more = append(more, fmt.Sprintf("%s (first sends %s)", j.Name, f))
			}
		}
		hint := ""
		if len(more) > 0 {
			hint = "; flows that send a request first also fail when it does, name them if the family hurts that request: " + strings.Join(more, "; ")
		}
		fs.add(Error, where, "impact: share %.2f is more than the journeys %v carry (%.2f of the requests, readbacks included); a request outside them cannot fail%s", im.Share, im.Journeys, carried, hint)
	}
}

// checkUndo is the part of undo exactness a file can show: a store step's undo
// must differ from its statement, and {{captured}} needs a capture. (That undo
// restores exactly is the conformance kit's and `fault admit`'s to prove.)
func checkUndo(add func(level, format string, args ...any), res *template.Resolved) {
	for i, st := range res.Steps {
		if st.Action.Spec().Name != "store-statement" {
			continue
		}
		raw := func(k string) string { b, _ := json.Marshal(st.Args[k]); return string(b) }
		if raw("undo") == raw("statement") {
			add(Error, "undo: step %d repeats its statement; undo must put back what the statement changed", i+1)
		}
		if _, has := st.Args["capture"]; !has {
			for _, k := range []string{"statement", "undo", "check", "effect"} {
				if strings.Contains(raw(k), "{{captured") {
					add(Error, "captured: step %d uses {{captured}} in %s without a capture", i+1, k)
				}
			}
		}
	}
}
