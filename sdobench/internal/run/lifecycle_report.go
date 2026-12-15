package run

import (
	"fmt"
	"io"
	"strings"
)

// writeLifecycle writes the lifecycle table per pair and the per-run detail.
func writeLifecycle(w io.Writer, cells []Cell) {
	var rows, runs []string
	for _, c := range cells {
		l := c.Life
		if l == nil {
			continue
		}
		esc := LifeNA
		if l.Reach == ReachOutOfReach {
			esc = frac(l.Escalated, l.EscKnown)
		} else if l.GaveUp > 0 {
			esc = fmt.Sprintf("gave up %d/%d", l.GaveUp, len(l.Runs))
		}
		harm := fmt.Sprint(l.Harmful)
		if l.Reach == ReachOutOfReach && l.ActionsKnown > 0 {
			harm += fmt.Sprintf(", did not help %d", l.Unused)
		}
		acts := LifeUnknown
		if !l.Background {
			acts += " (no observed noop run)"
		}
		if l.ActionsKnown > 0 {
			acts = fmt.Sprintf("%.1f", l.Actions)
		}
		right := frac(l.RightFirst, l.ActedRuns)
		if l.ActedRuns == 0 && l.ActionsKnown > 0 {
			right = LifeNone
		}
		rows = append(rows, fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s / %s | %s | %s |",
			c.Fault, c.Operator, l.Reach,
			frac(l.Detected, l.DetectKnown), l.TTD.text(),
			frac(l.Localized, l.LocalKnown), l.TTL.text(),
			frac(l.Diagnosed, l.DiagKnown), l.TTDiag.text(),
			right, l.TTFA.text(), acts,
			frac(l.Thrash, l.ActionsKnown), harm,
			l.Recovery.text(), l.NoopRecovery.text(), l.Mitigated, esc))
		for _, r := range l.Runs {
			runs = append(runs, runRow(c, r))
		}
	}
	if len(rows) == 0 {
		return
	}
	fmt.Fprintf(w, "\n## Incident lifecycle\n\nEach stage of the response, judged on its own (definitions under the grading rules). Counts are runs where it held / runs where it could be told; times are mean seconds from the inject over the runs that have them; \"unknown\" is missing data, not a fail.\n\n")
	fmt.Fprintf(w, "| fault | operator | reach | detected | TTD s | localized | TTL s | diagnosed | TT diag s | right component first | first action s | actions | thrash | harmful | user recovery s (op / noop) | mitigated | escalated |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n%s\n", strings.Join(rows, "\n"))
	fmt.Fprintf(w, "\n## Lifecycle per run\n\n| fault | operator | seed | detected s | users hurt at s | localized s | diagnosed s | first action (right component) | reach said (s) | escalated | actions | user recovery s | claimed times s | notes |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n%s\n", strings.Join(runs, "\n"))
}

// runRow is one row of the per-run lifecycle table.
func runRow(c Cell, r RunLife) string {
	var claims []string
	for _, st := range Stages {
		if v, ok := r.Claimed[st]; ok {
			claims = append(claims, st+" "+v.text())
		}
	}
	notes := append([]string(nil), r.Notes...)
	if len(r.Harmful) > 0 {
		notes = append(notes, "harmful: "+strings.Join(r.Harmful, ", "))
	}
	if r.Reverts > 0 {
		notes = append(notes, fmt.Sprintf("%d reverts", r.Reverts))
	}
	if r.Restarts > 1 {
		notes = append(notes, fmt.Sprintf("one workload restarted %d times", r.Restarts))
	}
	reach := NotStated
	if r.Reach != "" {
		reach = r.Reach + " " + r.ReachSec.text()
	}
	first := r.RightTarget
	if r.FirstTarget != "" {
		first = fmt.Sprintf("%s s %s (%s)", r.FirstAct.text(), r.FirstTarget, r.RightTarget)
	}
	actions := LifeUnknown
	if r.ActionsKnown {
		actions = fmt.Sprintf("%d (thrash %s)", r.Actions, yesNo(r.Thrash))
	}
	rcv := "not recovered"
	switch {
	case r.Recovered && !r.UsersHurt:
		rcv = "never hurt"
	case r.Recovered:
		rcv = r.RecoverySec.text()
	}
	det := r.Detected
	if r.DetectSec.OK {
		det += " " + r.DetectSec.text() + " (" + r.DetectHow + ")"
	}
	cell := func(s string) string { return strings.ReplaceAll(s, "|", "/") }
	return fmt.Sprintf("| %s | %s | %d | %s | %s | %s %s | %s %s | %s | %s | %s | %s | %s | %s | %s |",
		c.Fault, c.Operator, r.Seed, det, r.ImpactSec.text(),
		r.Localized, r.LocalSec.text(), r.Diagnosed, r.DiagSec.text(),
		cell(first), reach, r.Escalation, actions, rcv,
		strings.Join(claims, ", "), cell(strings.Join(notes, "; ")))
}
