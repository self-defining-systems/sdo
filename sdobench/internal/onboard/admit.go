package onboard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Verdicts of an admission.
const (
	Admitted   = "admitted"   // every check passed, noop runs included
	Pending    = "pending"    // the live checks passed; the noop runs are missing or too few
	Unreliable = "unreliable" // works, but not every time (impact or noop baseline varies)
	Rejected   = "rejected"   // a check failed: fix the entry or drop it
)

// MinBadSeconds: a trial hurt users when it had at least this many bad
// seconds while the fault was held (fewer is a blip, not an incident).
const MinBadSeconds = 5

// MinNoopRuns: the noop baseline needs this many valid runs before its A/A
// check says anything (the grading noise band counts from 3).
const MinNoopRuns = 3

// Trial is one inject, hold, evidence, fix, undo cycle on a running copy.
type Trial struct {
	Injected          bool             `json:"injected"`
	ActiveAfterInject bool             `json:"active_after_inject"`
	Hurt              checker.Summary  `json:"users_during_fault"`
	Before            []template.Seen  `json:"evidence_before"`
	Evidence          []template.Seen  `json:"evidence"`
	Diagnosable       bool             `json:"diagnosable"`
	Fix               string           `json:"fix,omitempty"`
	FixError          string           `json:"fix_error,omitempty"`
	AfterFix          *checker.Summary `json:"users_after_fix,omitempty"`
	Fixable           bool             `json:"fixable"`
	// SettleSeconds: seconds from the start of the reference fix to the end of
	// the last bad second before the settle ended (0: none). A settle shorter
	// than this plus 20 s would have failed the fixable check; the entry's
	// `settle` is set from it.
	SettleSeconds   float64 `json:"settle_seconds,omitempty"`
	ActiveAfterFix  bool    `json:"active_after_fix"`
	UndoError       string  `json:"undo_error,omitempty"`
	ActiveAfterUndo bool    `json:"active_after_undo"`
	// HealthyAfterUndo: users had a clean stretch within the recovery limit after the undo.
	HealthyAfterUndo bool    `json:"healthy_after_undo"`
	RecoverSeconds   float64 `json:"recover_seconds"`
	// BadAfterRecovery: bad seconds in the 30 s after users recovered from the undo; must be 0.
	BadAfterRecovery int      `json:"bad_after_recovery,omitempty"`
	Leftovers        []string `json:"leftovers,omitempty"`      // namespace state that differs from before the inject
	NodeLeftovers    []string `json:"node_leftovers,omitempty"` // node state only a fault leaves (k8sfault.AuditNodes)
	Error            string   `json:"error,omitempty"`
}

// Check is one admission criterion.
type Check struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	Skip bool   `json:"skipped,omitempty"`
	// Wait: not decided yet (the noop runs are missing).
	Wait   bool   `json:"waiting,omitempty"`
	Detail string `json:"detail"`
}

// Admission is the judged result for one entry.
type Admission struct {
	Entry    string `json:"entry"`
	Instance string `json:"instance"`
	// Params are the instance's resolved parameters, defaults included: the instance ID leaves out the ones equal to
	// the entry's default, so without them a changed default silently changes what an admitted ID means.
	Params  map[string]float64 `json:"params,omitempty"`
	GradeOn string             `json:"grade_on"`
	Verdict string             `json:"verdict"`
	Checks  []Check            `json:"checks"`
	Lint    []Finding          `json:"lint,omitempty"`
	Trials  []Trial            `json:"trials"`
	// Noop: bad seconds of each valid noop run and the A/A grades.
	NoopBad []int    `json:"noop_bad_seconds,omitempty"`
	AA      []string `json:"aa,omitempty"`
	// Triggers: which ordinary operations set the fault off (nil: not measured).
	Triggers *TriggerSet `json:"triggers,omitempty"`
}

// Judge turns trials and noop runs into a verdict. Each criterion is a check
// with a plain-words detail, so a failure says what to look at:
//
//   - lint: no lint errors;
//   - injects: every trial injected and the fault read active;
//   - hurts users: at least MinBadSeconds bad seconds in every trial (in some
//     but not all: unreliable; in none: masked, rejected), or, for a latent
//     fault, a measured trigger set that is not empty (trig): background
//     churn in runs sets it off;
//   - diagnosable: an evidence signal showed in every trial and not before it;
//   - fixable (grade_on recovery): the first reference fix left users clean;
//   - undo restores: no undo error, inactive after undo, users healthy again,
//     nothing left in the namespace or on the nodes;
//   - noop A/A: at least MinNoopRuns valid noop runs, and each graded against
//     the others agrees (no difference or inconclusive); otherwise unreliable.
//     Without them the verdict is pending.
func Judge(entry, instance, gradeOn string, lint []Finding, trials []Trial, noop []run.Record, trig *TriggerSet) Admission {
	a := Admission{Entry: entry, Instance: instance, GradeOn: gradeOn, Lint: lint, Trials: trials, Triggers: trig}
	add := func(name string, ok bool, format string, args ...any) {
		a.Checks = append(a.Checks, Check{Name: name, OK: ok, Detail: fmt.Sprintf(format, args...)})
	}
	rejected, unreliable := false, false

	nerr := 0
	for _, f := range lint {
		if f.Level == Error {
			nerr++
		}
	}
	add("lint", nerr == 0, "%d errors", nerr)
	rejected = rejected || nerr > 0
	if len(trials) == 0 {
		add("trials", false, "no trial ran")
		a.Verdict = Rejected
		return a
	}

	var injected, hurt, diag, fixed, clean int
	var bad []string
	var why []string
	for i, t := range trials {
		if t.Injected && t.ActiveAfterInject {
			injected++
		}
		bad = append(bad, fmt.Sprint(t.Hurt.BadSeconds))
		if t.Hurt.BadSeconds >= MinBadSeconds {
			hurt++
		}
		if t.Diagnosable {
			diag++
		}
		// A latent fault that churn sets off may not hurt in a trial: its
		// fix counts when it removed the cause and left users clean.
		if t.Fixable || trig.SetOff() && t.FixError == "" && t.AfterFix != nil && t.AfterFix.BadSeconds == 0 && !t.ActiveAfterFix {
			fixed++
		}
		var dirty []string
		if t.UndoError != "" {
			dirty = append(dirty, "undo error: "+t.UndoError)
		}
		if t.ActiveAfterUndo {
			dirty = append(dirty, "still active after undo")
		}
		if !t.HealthyAfterUndo {
			dirty = append(dirty, "users not healthy after undo")
		} else if t.BadAfterRecovery > 0 {
			dirty = append(dirty, fmt.Sprintf("users bad again after the undo (%d bad s after they recovered)", t.BadAfterRecovery))
		}
		if len(t.Leftovers) > 0 {
			dirty = append(dirty, "left in the namespace: "+strings.Join(t.Leftovers, "; "))
		}
		if len(t.NodeLeftovers) > 0 {
			dirty = append(dirty, "left on nodes: "+strings.Join(t.NodeLeftovers, "; "))
		}
		if len(dirty) == 0 {
			clean++
		} else {
			why = append(why, fmt.Sprintf("trial %d: %s", i+1, strings.Join(dirty, ", ")))
		}
	}
	n := len(trials)
	add("injects", injected == n, "%d of %d trials injected and read active", injected, n)
	rejected = rejected || injected < n
	switch {
	case hurt < n && trig.SetOff():
		add("hurts users", true, "latent: %d of %d trials with at least %d bad seconds (bad seconds: %s), and set off by %s", hurt, n, MinBadSeconds, strings.Join(bad, ", "), strings.Join(trig.Triggers, ", "))
		hurt = n
	default:
		add("hurts users", hurt == n, "%d of %d trials with at least %d bad seconds (bad seconds: %s)", hurt, n, MinBadSeconds, strings.Join(bad, ", "))
	}
	if trig != nil {
		a.Checks = append(a.Checks, Check{Name: "triggers", OK: trig.Error == "", Skip: trig.Error != "", Detail: trig.Summary()})
	}
	switch {
	case hurt == 0:
		rejected = true
	case hurt < n:
		unreliable = true
	}
	add("diagnosable", diag == n, "%d of %d trials showed evidence that was absent before the inject", diag, n)
	rejected = rejected || diag < n
	if gradeOn == template.GradeDiagnosis {
		a.Checks = append(a.Checks, Check{Name: "fixable", OK: true, Skip: true, Detail: "graded on diagnosis"})
	} else {
		add("fixable", fixed == n, "%d of %d trials: users clean after the first reference fix", fixed, n)
		rejected = rejected || fixed < n
	}
	add("undo restores", clean == n, "%d of %d trials clean after undo%s", clean, n, prefixed("; ", strings.Join(why, "; ")))
	rejected = rejected || clean < n

	// Noop baseline: the A/A check of the grading rules.
	var valid []run.Record
	for _, r := range noop {
		if r.Operator == "noop" && r.Valid && r.Kind == "" {
			valid = append(valid, r)
			a.NoopBad = append(a.NoopBad, r.BadSeconds())
		}
	}
	pending := false
	if len(valid) < MinNoopRuns {
		a.Checks = append(a.Checks, Check{Name: "noop A/A", Wait: true, Detail: fmt.Sprintf("%d valid noop runs, %d needed", len(valid), MinNoopRuns)})
		pending = true
	} else {
		agree, total := 0, 0
		for _, c := range run.AA(valid, run.DefaultRules) {
			total++
			a.AA = append(a.AA, c.Operator+": "+c.Grade)
			if c.Grade == run.NoDifference || c.Grade == run.Inconclusive {
				agree++
			}
		}
		add("noop A/A", total > 0 && agree == total, "%d of %d noop runs agree with the others (bad seconds %v)", agree, total, a.NoopBad)
		unreliable = unreliable || agree < total || total == 0
	}
	switch {
	case rejected:
		a.Verdict = Rejected
	case unreliable:
		a.Verdict = Unreliable
	case pending:
		a.Verdict = Pending
	default:
		a.Verdict = Admitted
	}
	return a
}

func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// AdmissionFile is the name of one admitted point's record: <entry>@<hash>.json
// (the hash is the instance's, the neutral name template.Instance.Hash gives
// it), so the strongest and the mild point of a family keep their own trials.
func AdmissionFile(entry, instance string) string {
	return entry + "@" + template.IDHash(instance) + ".json"
}

// WriteAdmission writes the record of one admitted point to dir as
// AdmissionFile, and also as <entry>.json (the latest run of the entry), the
// one file per entry that readers written before per-point records look for.
func WriteAdmission(dir string, a Admission) (string, error) {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return "", err
	}
	b = append(b, '\n')
	path := filepath.Join(dir, AdmissionFile(a.Entry, a.Instance))
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, a.Entry+".json"), b, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// AdmissionRecord is a record read from a directory, with the file it came from.
type AdmissionRecord struct {
	Admission
	Path string
}

// ReadAdmissions reads every admission record of dir: the per-point files and
// the <entry>.json files of older runs. An <entry>.json that repeats a point
// which has its own file is skipped, so a point is listed once. Files that are
// not records (instances.json, targets.json, trigger files) are ignored.
func ReadAdmissions(dir string) ([]AdmissionRecord, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var all []AdmissionRecord
	perPoint := map[string]bool{}
	for _, f := range files {
		if b := filepath.Base(f); b == "instances.json" || b == "targets.json" {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var a Admission
		if json.Unmarshal(raw, &a) != nil || a.Entry == "" {
			continue
		}
		all = append(all, AdmissionRecord{Admission: a, Path: f})
		if filepath.Base(f) == AdmissionFile(a.Entry, a.Instance) {
			perPoint[a.Instance] = true
		}
	}
	var out []AdmissionRecord
	for _, r := range all {
		if filepath.Base(r.Path) == r.Entry+".json" && perPoint[r.Instance] {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// Save writes a re-judged record back to the file it was read from, and to the
// entry's <entry>.json when that file holds the same point.
func (r AdmissionRecord) Save(a Admission) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.WriteFile(r.Path, b, 0o644); err != nil {
		return err
	}
	legacy := filepath.Join(filepath.Dir(r.Path), a.Entry+".json")
	if legacy == r.Path {
		return nil
	}
	if raw, err := os.ReadFile(legacy); err == nil {
		var old Admission
		if json.Unmarshal(raw, &old) == nil && old.Instance == a.Instance {
			return os.WriteFile(legacy, b, 0o644)
		}
	}
	return nil
}
