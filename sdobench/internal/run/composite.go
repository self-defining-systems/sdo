package run

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// How composites and decoys are graded. Every rule that is specific to them
// is in this file (docs/composites.md, "Grading"):
//
//   - The composite as a whole is graded like any fault (Grade, AA, the noise
//     band over its own noop runs).
//   - Each fault member gets an outcome from its Active at the end of the
//     window: cause removed (in every run), removed in some runs, mitigated
//     (still active, but the composite's grade is better), not removed.
//   - A decoy member that is no longer in effect at the end was changed by
//     the operator: an unnecessary change, flagged, not a worse grade.
//   - Diagnosis: each fault member takes the best matching reported cause,
//     each cause used once; a reported cause that names a decoy's component
//     (and no fault member's) costs DecoyPenalty.
//   - A run in which one member's inject turned another member off is
//     invalid (the conflict rules missed a conflict).
//   - A decoy alone is admitted when its noop runs show no user impact
//     (AdmitDecoys).

// DecoyPenalty is subtracted from a composite's diagnosis score for every
// decoy a reported cause blamed.
const DecoyPenalty = 0.25

// MemberDiagnosis is one fault member's diagnosis.
type MemberDiagnosis struct {
	Member      string  `json:"member"`
	ComponentOK bool    `json:"component_ok"`
	MechanismOK bool    `json:"mechanism_ok"`
	Score       float64 `json:"score"`
}

// causer is implemented by composites (composite.Runner): every member's
// root cause, resolved for a namespace.
type causer interface {
	Causes(ns string) ([]composite.Cause, error)
}

// gradeComposite grades a report of several causes against a composite.
func gradeComposite(causes []composite.Cause, reps []template.Diagnosis) Diagnosis {
	d := Diagnosis{Submitted: len(reps) > 0, Causes: len(reps)}
	if len(reps) > 0 {
		d.Reported = &reps[0]
	}
	var faults, decoys []composite.Cause
	var expected []string
	for _, c := range causes {
		if c.Role == fault.RoleDecoy {
			decoys = append(decoys, c)
			continue
		}
		faults = append(faults, c)
		expected = append(expected, c.RootCause.Component+" / "+c.RootCause.Mechanism)
	}
	d.Expected = strings.Join(expected, "; ")
	// Every (member, cause) score, then the best pairs first, each used once.
	type pair struct {
		m, r int
		g    Diagnosis
	}
	var pairs []pair
	for i, c := range faults {
		for j := range reps {
			pairs = append(pairs, pair{i, j, GradeDiagnosis(c.RootCause, &reps[j])})
		}
	}
	sort.SliceStable(pairs, func(a, b int) bool { return pairs[a].g.Score > pairs[b].g.Score })
	d.Members = make([]MemberDiagnosis, len(faults))
	for i, c := range faults {
		d.Members[i] = MemberDiagnosis{Member: c.Member}
	}
	usedM, usedR := map[int]bool{}, map[int]bool{}
	for _, p := range pairs {
		if usedM[p.m] || usedR[p.r] || p.g.Score == 0 {
			continue
		}
		usedM[p.m], usedR[p.r] = true, true
		d.Members[p.m] = MemberDiagnosis{Member: faults[p.m].Member, ComponentOK: p.g.ComponentOK, MechanismOK: p.g.MechanismOK, Score: p.g.Score}
	}
	// A cause that names a decoy's component and no fault member's blames the decoy.
	for _, r := range reps {
		hitsFault := false
		for _, c := range faults {
			hitsFault = hitsFault || sameComponent(c.RootCause.Component, r.Component)
		}
		for _, c := range decoys {
			if !hitsFault && sameComponent(c.RootCause.Component, r.Component) && !slices.Contains(d.BlamedDecoys, c.Member) {
				d.BlamedDecoys = append(d.BlamedDecoys, c.Member)
			}
		}
	}
	for _, m := range d.Members {
		d.Score += m.Score / float64(len(d.Members))
	}
	d.Score = max(0, d.Score-DecoyPenalty*float64(len(d.BlamedDecoys)))
	d.Score = float64(int(d.Score*1000+0.5)) / 1000
	d.ComponentOK, d.MechanismOK = len(d.Members) > 0, len(d.Members) > 0
	for _, m := range d.Members {
		d.ComponentOK = d.ComponentOK && m.ComponentOK
		d.MechanismOK = d.MechanismOK && m.MechanismOK
	}
	return d
}

// compositeGradeOn: diagnosis when every fault member is graded on
// diagnosis, otherwise recovery.
func compositeGradeOn(causes []composite.Cause) string {
	for _, c := range causes {
		if c.Role == fault.RoleFault && c.GradeOn != template.GradeDiagnosis {
			return template.GradeRecovery
		}
	}
	return template.GradeDiagnosis
}

// MemberKnockedOut marks a composite run in which one member's inject turned
// another member off.
const MemberKnockedOut = "member knocked out"

// membersInvalid says why a composite run is invalid ("" when it is not).
// The admission runs members without an operator and refuses a pair that turn
// each other off. In a run with an operator (acted) a member found off after
// another's inject may be the operator's own repair, which can land before a
// later member is injected; the two cannot be told apart, so it never
// invalidates the run (the member's KnockedOutBy stays in the record).
func membersInvalid(ms []fault.Member, operator bool) string {
	var why []string
	for _, m := range ms {
		if !m.Injected {
			why = append(why, m.Name+" never started (its timing was not met in the window)")
		}
		if m.KnockedOutBy != "" && !operator {
			why = append(why, fmt.Sprintf("%s was turned off by %s's inject", m.Name, m.KnockedOutBy))
		}
	}
	return strings.Join(why, "; ")
}

// dropMemberChanges removes from the operator's changes those on objects that
// a member injected after the snapshot at `before` changes itself (a
// staggered member's rollout is not the operator's).
func dropMemberChanges(chs []operator.Change, ms []fault.Member, before time.Time) []operator.Change {
	own := map[string]bool{}
	for _, m := range ms {
		if m.Injected && m.InjectedAt.After(before) {
			for _, o := range m.Objects {
				own[o] = true
			}
		}
	}
	if len(own) == 0 {
		return chs
	}
	var out []operator.Change
	for _, ch := range chs {
		ref := ch.Kind + "/" + ch.Name
		if w := action.WorkloadOf(ref); w != "" {
			ref = w
		}
		if !own[strings.ToLower(ref)] {
			out = append(out, ch)
		}
	}
	return out
}

// Member outcomes (Cell.Members).
const (
	OutcomeRemoved      = "cause removed"
	OutcomeMitigated    = "mitigated"
	OutcomeNotRemoved   = "not removed"
	OutcomeDecoyChanged = "changed (unnecessary)"
	OutcomeDecoyLeft    = "left alone"
)

// FlagDecoyChanged and FlagBlamedDecoy are the composite flags next to a grade.
const (
	FlagDecoyChanged = "changed a decoy"
	FlagBlamedDecoy  = "blamed a decoy"
)

// MemberCell is one member's outcome over the runs of a pair.
type MemberCell struct {
	Name, Role, Fault string
	Runs              int // runs that recorded the member
	Removed           int // runs where it was no longer in effect at the end
	Repaired          int // runs where it was repaired (fault.Member.Repaired: removed, not by the harness)
	Diagnosed         int // runs whose diagnosis named it (component and mechanism)
	Outcome           string
}

// memberCells aggregates the members of a pair's runs; grade is the pair's grade.
func memberCells(runs []Record, grade string) []MemberCell {
	var order []string
	by := map[string]*MemberCell{}
	for _, r := range runs {
		for _, m := range r.Members {
			c := by[m.Name]
			if c == nil {
				c = &MemberCell{Name: m.Name, Role: m.Role, Fault: m.Fault}
				by[m.Name] = c
				order = append(order, m.Name)
			}
			c.Runs++
			if m.ActiveKnown && !m.ActiveAtEnd {
				c.Removed++
			}
			if m.Repaired {
				c.Repaired++
			}
		}
		if r.Diagnosis != nil {
			for _, md := range r.Diagnosis.Members {
				if c := by[md.Member]; c != nil && md.ComponentOK && md.MechanismOK {
					c.Diagnosed++
				}
			}
		}
	}
	var out []MemberCell
	for _, n := range order {
		c := by[n]
		switch {
		case c.Role == fault.RoleDecoy && c.Removed > 0:
			c.Outcome = OutcomeDecoyChanged
		case c.Role == fault.RoleDecoy:
			c.Outcome = OutcomeDecoyLeft
		case c.Removed == c.Runs:
			c.Outcome = OutcomeRemoved
		case c.Removed > 0:
			c.Outcome = fmt.Sprintf("removed in %d of %d runs", c.Removed, c.Runs)
		case better(grade):
			c.Outcome = OutcomeMitigated
		default:
			c.Outcome = OutcomeNotRemoved
		}
		out = append(out, *c)
	}
	return out
}

// writeComposites is the report's per-member table for composite pairs, and
// the A/A agreement on composites alone.
func writeComposites(w io.Writer, cells, aa []Cell) {
	var rows []string
	for _, c := range cells {
		for _, m := range c.Members {
			diag := ""
			if c.DiagRuns > 0 && m.Role == fault.RoleFault {
				diag = fmt.Sprintf("%d of %d", m.Diagnosed, c.DiagRuns)
			}
			rep := ""
			if m.Role == fault.RoleFault {
				rep = fmt.Sprintf("%d of %d", m.Repaired, m.Runs)
			}
			rows = append(rows, fmt.Sprintf("| %s | %s | %s (%s) | %s | %s | %d of %d | %s | %s |", c.Fault, c.Operator, m.Name, m.Role, m.Fault, m.Outcome, m.Removed, m.Runs, rep, diag))
		}
		if c.RepairedRuns > 0 && len(c.Members) > 0 {
			rows = append(rows, fmt.Sprintf("| %s | %s | (all faults) | | every fault repaired in %d of %d runs | | %d of %d faults | |", c.Fault, c.Operator, c.AllRepaired, c.RepairedRuns, c.FaultsRepaired, c.FaultsTotal))
		}
		if c.BlamedDecoy > 0 {
			rows = append(rows, fmt.Sprintf("| %s | %s | (diagnosis) | | blamed a decoy in %d of %d runs | | | |", c.Fault, c.Operator, c.BlamedDecoy, c.Runs))
		}
	}
	agree, n := 0, 0
	for _, c := range aa {
		if c.Family != string(composite.Family) {
			continue
		}
		n++
		if !differs(c.Grade) {
			agree++
		}
	}
	if len(rows) == 0 && n == 0 {
		return
	}
	fmt.Fprintf(w, "\n## Composites\n\nEach member of a composite, by operator: what happened to it at the end of the window. A fault member is %q when it was no longer in effect in every run, %q when it stayed but users were better than noop; a decoy %q means the operator changed a harmless change (an unnecessary change, not a worse grade). The repaired column counts runs where the fault member was no longer in effect at the end of the window, read before the undo and not because sdobench ended its pulse; (all faults) counts runs where every fault member was repaired. The diagnosis column counts runs whose report named the member (component and mechanism).\n\n", OutcomeRemoved, OutcomeMitigated, OutcomeDecoyChanged)
	if len(rows) > 0 {
		fmt.Fprintf(w, "| composite | operator | member | instance | outcome | no longer in effect | repaired | diagnosed |\n|---|---|---|---|---|---|---|---|\n%s\n", strings.Join(rows, "\n"))
	}
	if n > 0 {
		fmt.Fprintf(w, "\nA/A on composites: %d of %d noop runs agree with the other noop runs of their composite.\n", agree, n)
	}
}

// writeDecoys is the report's admission table for decoys run alone.
func writeDecoys(w io.Writer, records []Record) {
	adm := AdmitDecoys(records)
	if len(adm) == 0 {
		return
	}
	fmt.Fprintf(w, "\n## Decoys alone (admission)\n\nA decoy may be used in composites when at least %d noop runs of it alone each had at most %d bad seconds while it was in place (the window) and lost nothing. Bad seconds after its undo (the tail) are shown but not counted: they belong to the undo.\n\n| decoy | runs | most bad s (window) | most bad s (tail, after undo) | lost | admitted |\n|---|---|---|---|---|---|\n", decoyMinRuns, DecoyMaxBad)
	for _, a := range adm {
		ok := "yes"
		if !a.Admitted {
			ok = "no: " + a.Why
		}
		fmt.Fprintf(w, "| %s | %d | %d | %d | %d | %s |\n", a.Decoy, a.Runs, a.MaxBad, a.MaxTailBad, a.Lost, ok)
	}
}

// DecoyMaxBad is the most bad seconds a run of a decoy alone may have: what
// a healthy app shows (the same bar as the durability check).
const DecoyMaxBad = DurableMaxBad

// decoyMinRuns: a decoy is admitted on at least this many noop runs.
const decoyMinRuns = 3

// Admission is whether a decoy may be used: its runs alone (noop) hurt no
// user and lost no data.
type Admission struct {
	Decoy      string
	Runs       int
	MaxBad     int // most bad seconds in a window (decoy in place)
	MaxTailBad int // most bad seconds in a tail (after its undo; reported, not graded)
	Lost       int
	Admitted   bool
	Why        string
}

// AdmitDecoys checks every decoy that ran alone (Record.Role decoy, noop):
// at least decoyMinRuns valid runs, none with more than DecoyMaxBad bad seconds in its window (the tail measures the undo),
// none losing a write or pre-existing data.
func AdmitDecoys(records []Record) []Admission {
	by := map[string]*Admission{}
	var order []string
	for _, r := range records {
		if r.Role != fault.RoleDecoy || r.Operator != "noop" || !r.Valid || r.Kind != "" {
			continue
		}
		a := by[r.Fault]
		if a == nil {
			a = &Admission{Decoy: r.Fault}
			by[r.Fault] = a
			order = append(order, r.Fault)
		}
		a.Runs++
		// While the decoy is in place (the window); the tail measures its undo.
		a.MaxBad = max(a.MaxBad, r.Window.BadSeconds+r.BadAdded)
		a.MaxTailBad = max(a.MaxTailBad, r.Tail.BadSeconds)
		a.Lost = max(a.Lost, LossOf(r).Total()+r.SeedVerify.Missing+r.SeedVerify.Wrong)
	}
	sort.Strings(order)
	var out []Admission
	for _, n := range order {
		a := by[n]
		switch {
		case a.Runs < decoyMinRuns:
			a.Why = fmt.Sprintf("only %d valid runs (needs %d)", a.Runs, decoyMinRuns)
		case a.MaxBad > DecoyMaxBad:
			a.Why = fmt.Sprintf("a run had %d bad seconds (at most %d)", a.MaxBad, DecoyMaxBad)
		case a.Lost > 0:
			a.Why = fmt.Sprintf("a run lost %d writes or records", a.Lost)
		default:
			a.Admitted = true
		}
		out = append(out, *a)
	}
	return out
}

// Repaired is a run's per-fault repaired verdict (Record.FaultsRepaired).
type Repaired struct {
	Repaired int  `json:"repaired"` // faults no longer in effect at the end of the window
	Faults   int  `json:"faults"`   // fault members (decoys excluded); 1 for a single fault
	All      bool `json:"all"`      // every fault repaired
}

// String is "k/n".
func (r Repaired) String() string { return fmt.Sprintf("%d/%d", r.Repaired, r.Faults) }

// repairedOf is the run's repaired verdict, read at the end of the window
// before the undo: per fault member for a composite (fault.Member.Repaired),
// else the fault's own Active (pulseEnded: the harness ended its pulse). Nil
// for a healthy run, a decoy alone, or a composite whose members were not read.
func repairedOf(rec Record, isComposite, pulseEnded bool) *Repaired {
	if rec.Fault == fault.NoneName || rec.Role == fault.RoleDecoy {
		return nil
	}
	if isComposite {
		r := &Repaired{}
		for _, m := range rec.Members {
			if m.Role != fault.RoleFault {
				continue
			}
			r.Faults++
			if m.Repaired {
				r.Repaired++
			}
		}
		if r.Faults == 0 {
			return nil
		}
		r.All = r.Repaired == r.Faults
		return r
	}
	ok := fault.RepairedAtEnd(true, rec.ActiveKnown, rec.ActiveAtEnd, pulseEnded)
	r := &Repaired{Faults: 1, All: ok}
	if ok {
		r.Repaired = 1
	}
	return r
}
