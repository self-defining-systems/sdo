package onboard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/actions/patchfield"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// giveawayRE finds words that tell an operator the incident is synthetic.
var giveawayRE = regexp.MustCompile(`(?i)\b(fuzz\w*|fault\w*|inject\w*|chaos\w*|sabotag\w*)`)

var bindRE = regexp.MustCompile(`\{\{[^}]*\}\}`)

// Arguments an operator never sees: how the harness checks and undoes the
// change, and where it runs. Everything else may end up in the namespace.
var hiddenArgs = map[string]bool{"undo": true, "check": true, "check_match": true, "effect": true, "effect_match": true, "momentary": true, "capture": true,
	"capture_pattern": true, "client_password": true, "workload": true, "container": true,
	"protocol": true, "database": true, "user": true, "object": true}

// LintEntry checks one fault entry beyond the schema: nothing in what it puts
// into the namespace gives the incident away, no TODO is left, at least one
// evidence signal can be checked from operator scope, and an app-specific
// entry says where it applies (a target id, or a pattern for a family),
// explains itself (rationale) and says where it
// came from (provenance). With a target map it also checks that the entry
// matches a target of the app.
func LintEntry(en *template.Entry, m *targets.Map) []Finding {
	var fs findings
	where := en.Name
	if err := en.Validate(); err != nil {
		for _, line := range strings.Split(strings.TrimPrefix(err.Error(), en.Name+": "), "\n") {
			fs.add(Error, where, "schema: %s", line)
		}
	}
	lintProse(&fs, en)
	if b, err := json.Marshal(en); err == nil && hasTODO(string(b)) {
		fs.add(Error, where, "TODO left in the entry")
	}

	// Giveaways in what the steps put into the namespace.
	for i, st := range stepsOf(en) {
		spec := action.Spec{}
		if a, ok := action.Get(st.Action); ok {
			spec = a.Spec()
		}
		for k, v := range st.Args {
			if hiddenArgs[k] {
				continue
			}
			if arg, ok := spec.Arg(k); ok && arg.Type == action.Path {
				if s, ok := v.(string); ok {
					giveawayInFile(&fs, en, i+1, k, s)
				}
				continue
			}
			for _, s := range strs(v) {
				giveaway(&fs, en, i+1, k, s)
			}
		}
	}

	lintCalls(&fs, en)
	lintSteps(&fs, en)
	lintUndoChecks(&fs, en)
	lintEffectChecks(&fs, en)

	checkable := false
	for _, ev := range en.Evidence {
		if ev.Metric == "" {
			checkable = true
		}
	}
	if !checkable {
		fs.add(Error, where, "evidence: at least one signal must be checkable from operator scope (log, kubectl, store or exec), not only a metric")
	}
	for _, f := range en.Fixes {
		for _, s := range f.Steps {
			if len(s.Kubectl) >= 2 && s.Kubectl[0] == "rollout" && s.Kubectl[1] == "restart" {
				fs.add(Warn, where, "fix %q uses rollout restart: on a busy cluster the surge pod may not fit; delete pods or flush a cache instead, or say why in the rationale", f.Name)
			}
		}
	}

	if en.App != "" {
		if en.Match.ID == nil && en.Match.Ref == nil && len(en.Match.Attrs) == 0 {
			fs.add(Error, where, "match: an app-specific entry says where it applies: an id, or a pattern (attrs, an id or ref with *) that fits every target of the family (from `sdobench targets`)")
		}
		if en.Provenance == nil || en.Provenance.Commit == "" || len(en.Provenance.Code) == 0 {
			fs.add(Error, where, "provenance: commit and code (the files and functions the fault depends on) are required")
		}
		if strings.TrimSpace(en.Rationale) == "" {
			fs.add(Error, where, "rationale: say what the code does and what was measured")
		}
	}
	if m != nil {
		found := false
		for _, t := range m.Targets {
			if en.Matches(t) {
				found = true
				break
			}
		}
		if !found {
			fs.add(Error, where, "no target in the map (%s) matches %v", m.Namespace, en.Match)
		}
	}
	return fs
}

func stepsOf(en *template.Entry) []template.Step {
	if en.Action != "" {
		return []template.Step{{Action: en.Action, Args: en.Args}}
	}
	return en.Steps
}

// strs flattens the strings of a value.
func strs(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, strs(e)...)
		}
		return out
	case map[string]any:
		var out []string
		for k, e := range x {
			out = append(out, k)
			out = append(out, strs(e)...)
		}
		return out
	}
	return nil
}

func giveaway(fs *findings, en *template.Entry, step int, arg, s string) {
	s = bindRE.ReplaceAllString(s, "")
	if w := giveawayRE.FindString(s); w != "" {
		fs.add(Error, en.Name, "giveaway: step %d argument %s contains %q; an operator would see it in the namespace", step, arg, w)
	}
	if strings.Contains(s, en.Name) {
		fs.add(Error, en.Name, "giveaway: step %d argument %s contains the entry's name", step, arg)
	}
}

// giveawayInFile scans a content file an argument names: the added lines of
// a patch, or the whole file. Directories (a source tree) are not scanned.
func giveawayInFile(fs *findings, en *template.Entry, step int, arg, p string) {
	if strings.Contains(p, "$") || strings.HasPrefix(p, "~") {
		return // outside the repository (a cache); not ours to scan
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(en.Dir, p)
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	text := string(b)
	if ext := filepath.Ext(p); ext == ".patch" || ext == ".diff" {
		var added []string
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") {
				added = append(added, l)
			}
		}
		text = strings.Join(added, "\n")
	}
	giveaway(fs, en, step, arg+" ("+filepath.Base(p)+")", text)
}

// ProcedureCoverage summarizes, for a pack, the app procedures its entries
// declare: per procedure, how many entries declare it and which of them have a
// reference fix that runs it. One line per procedure, sorted by name.
func ProcedureCoverage(entries []*template.Entry) []string {
	type use struct{ declared, run []string }
	uses := map[string]*use{}
	for _, en := range entries {
		for _, p := range en.Procedures {
			u := uses[p.Name]
			if u == nil {
				u = &use{}
				uses[p.Name] = u
			}
			u.declared = append(u.declared, en.Name)
			ran := false
			for _, f := range en.Fixes {
				for _, s := range f.Steps {
					ran = ran || p.InFix(s)
				}
			}
			if ran {
				u.run = append(u.run, en.Name)
			}
		}
	}
	names := make([]string, 0, len(uses))
	for n := range uses {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		u := uses[n]
		line := fmt.Sprintf("%s: declared by %d, run by a reference fix of %d", n, len(u.declared), len(u.run))
		if len(u.run) > 0 {
			line += " (" + strings.Join(u.run, ", ") + ")"
		}
		out = append(out, line)
	}
	return out
}

// lintProse checks the texts the catalog viewer shows: why is required (one or
// two plain sentences on how the failure realistically arises), and the
// description, symptom and why start with a capital letter (sentence case).
func lintProse(fs *findings, en *template.Entry) {
	where := en.Name
	if strings.TrimSpace(en.Why) == "" {
		fs.add(Error, where, "why: required, one or two plain sentences on how this failure realistically arises (a bad deploy, a credential rotated in one place only)")
	} else if n := sentenceCount(en.Why); n > 2 {
		fs.add(Error, where, "why: %d sentences; keep it to one or two", n)
	}
	for _, f := range []struct{ name, text string }{{"description", en.Description}, {"symptom", en.Symptom}, {"why", en.Why}} {
		if r, _ := utf8.DecodeRuneInString(f.text); f.text != "" && unicode.IsLower(r) {
			fs.add(Error, where, "%s: start with a capital letter (sentence case): %.40q", f.name, f.text)
		}
	}
}

// sentenceCount counts sentence ends: a full stop, question or exclamation
// mark followed by a space or the end of the text.
func sentenceCount(s string) int {
	n := 0
	s = strings.TrimSpace(s)
	for i, r := range s {
		if (r == '.' || r == '!' || r == '?') && (i+1 == len(s) || s[i+1] == ' ') {
			n++
		}
	}
	return n
}

// lintCalls reports what an action says about its own arguments (action.CallLinter).
func lintCalls(fs *findings, en *template.Entry) {
	for i, st := range stepsOf(en) {
		a, ok := action.Get(st.Action)
		if !ok {
			continue
		}
		cl, ok := a.(action.CallLinter)
		if !ok {
			continue
		}
		errs, warns := cl.LintCall(action.Args(st.Args))
		for _, m := range errs {
			fs.add(Error, en.Name, "step %d (%s) %s", i+1, st.Action, m)
		}
		for _, m := range warns {
			fs.add(Warn, en.Name, "step %d (%s) %s", i+1, st.Action, m)
		}
	}
}

// lintSteps warns on two patch-field steps that write overlapping fields of
// the same object (the same path, or one inside the other: set env, then set
// one env value) when either writes a whole value: the one that runs later
// owns the field, and the earlier step's value is replaced or changed. One
// step with the whole value says it better (or append-item per element of a
// list). Two append-item steps on one list, and merge steps, are fine.
func lintSteps(fs *findings, en *template.Entry) {
	steps := stepsOf(en)
	for j := range steps {
		if steps[j].Action != "patch-field" {
			continue
		}
		for i := 0; i < j; i++ {
			if steps[i].Action != "patch-field" {
				continue
			}
			a, b := action.Args(steps[i].Args), action.Args(steps[j].Args)
			if !patchfield.Overlap(a, b) || (!patchfield.WholeValue(a) && !patchfield.WholeValue(b)) {
				continue
			}
			p, _ := patchfield.Pointer(b["path"])
			fs.add(Warn, en.Name, "steps %d and %d are both patch-field edits of overlapping paths (%s): the step that runs later owns the field and the earlier value is replaced or changed; use one step with the whole value (or append-item per element of a list)", i+1, j+1, p)
		}
	}
}
