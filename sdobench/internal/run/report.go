package run

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// WriteReport writes report.md: a fault × operator grade table, the details
// per pair, the A/A check and the grading rules.
func WriteReport(w io.Writer, records []Record, r Rules) {
	cells := Grade(records, r)
	aa := AA(records, r)

	fmt.Fprintf(w, "# sdobench suite report\n\n")
	var valid, wall float64
	var first, last time.Time
	n := 0
	for _, rec := range records {
		if rec.FromCache {
			continue
		}
		n++
		if rec.Valid {
			valid++
		}
		wall += rec.Seconds
		end := rec.Started.Add(time.Duration(rec.Seconds * float64(time.Second)))
		if first.IsZero() || rec.Started.Before(first) {
			first = rec.Started
		}
		if end.After(last) {
			last = end
		}
	}
	if n > 0 {
		fmt.Fprintf(w, "%d runs (%d valid), wall clock %s, mean %.0f s per run.\n\n",
			n, int(valid), last.Sub(first).Round(time.Second), wall/float64(n))
	}
	if c := len(records) - n; c > 0 {
		fmt.Fprintf(w, "%d more runs come from the baseline cache (run by an earlier suite).\n\n", c)
	}

	writeTiming(w, records)
	writeReuse(w, records)
	writeScreening(w, records)
	writeInterference(w, records, r)
	writeChurn(w, records)
	writeValidity(w, records)

	// Grade matrix.
	faults, ops := []string{}, []string{}
	family := map[string]string{}
	tmpl := map[string]string{}
	for _, rec := range records {
		if rec.Template != "" {
			tmpl[rec.Fault] = rec.Template
		}
	}
	// The template column appears only when the records hold template instances.
	th, ts := "", ""
	tv := func(string) string { return "" }
	if len(tmpl) > 0 {
		th, ts = "template | ", "---|"
		tv = func(f string) string { return tmpl[f] + " | " }
	}
	grade := map[[2]string]Cell{}
	for _, c := range cells {
		grade[[2]string{c.Fault, c.Operator}] = c
		family[c.Fault] = c.Family
		faults, ops = appendNew(faults, c.Fault), appendNew(ops, c.Operator)
	}
	maskedF := maskedFaults(records)
	for _, rec := range records {
		if maskedF[rec.Fault] != "" && rec.Kind == "" {
			family[rec.Fault] = rec.Family
			faults = appendNew(faults, rec.Fault)
		}
	}
	sort.Strings(faults)
	sort.Strings(ops)
	fmt.Fprintf(w, "## Grades\n\n| fault | %sfamily | %s |\n|---|%s---|%s\n", th, strings.Join(ops, " | "), ts, strings.Repeat("---|", len(ops)))
	for _, f := range faults {
		row := []string{f}
		if len(tmpl) > 0 {
			row = append(row, tmpl[f])
		}
		row = append(row, family[f])
		for _, o := range ops {
			c, ok := grade[[2]string{f, o}]
			switch {
			case !ok && maskedF[f] != "":
				row = append(row, "masked (not run)")
			case !ok:
				row = append(row, "")
			default:
				g := c.Grade
				for _, fl := range c.Flags() {
					g += " + " + fl
				}
				row = append(row, g)
			}
		}
		fmt.Fprintf(w, "| %s |\n", strings.Join(row, " | "))
	}

	// Noop baseline per fault.
	fmt.Fprintf(w, "\n## Noop baseline (what users see with no operator)\n\n| fault | %sfamily | runs | bad s window | bad s tail | recovered in window | last bad s after inject | failed | slow | lost writes | still losing at window end | missing | wrong | durable | leftovers |\n|---|%s---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n", th, ts)
	byFault := map[string][]Record{}
	for _, rec := range records {
		if rec.Operator == "noop" && rec.Valid && rec.Kind == "" {
			byFault[rec.Fault] = append(byFault[rec.Fault], rec)
		}
	}
	var nf []string
	for f := range byFault {
		nf = append(nf, f)
	}
	sort.Strings(nf)
	for _, f := range nf {
		rs := byFault[f]
		col := func(fn func(Record) string) string {
			var p []string
			for _, x := range rs {
				p = append(p, fn(x))
			}
			return strings.Join(p, ", ")
		}
		durable, _ := DurableOf(rs)
		left := 0
		for _, x := range rs {
			left += len(x.Cleanup.Leftovers)
		}
		fmt.Fprintf(w, "| %s | %s%s | %d | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %d |\n", f, tv(f), rs[0].Family, len(rs),
			col(func(x Record) string {
				if x.BadAdded > 0 {
					return fmt.Sprintf("%d+%d", x.Window.BadSeconds, x.BadAdded)
				}
				return fmt.Sprint(x.Window.BadSeconds)
			}),
			col(func(x Record) string { return fmt.Sprint(x.Tail.BadSeconds) }),
			col(func(x Record) string { return map[bool]string{true: "yes", false: "no"}[x.RecoveredInWindow] }),
			col(func(x Record) string { return fmt.Sprint(x.LastBadSecond) }),
			col(func(x Record) string { return fmt.Sprint(x.Window.Failed + x.Tail.Failed) }),
			col(func(x Record) string { return fmt.Sprint(x.Window.Slow + x.Tail.Slow) }),
			col(func(x Record) string { return fmt.Sprint(LossOf(x).Total()) }),
			col(func(x Record) string { return map[bool]string{true: "yes", false: "no"}[LossOf(x).AtWindowEnd] }),
			col(func(x Record) string { return fmt.Sprint(x.Verify.Missing) }),
			col(func(x Record) string { return fmt.Sprint(x.Verify.Wrong) }), durable, left)
	}

	fmt.Fprintf(w, "\n## Faults: what ends them\n\n| fault | persistence | legitimate removals |\n|---|---|---|\n")
	for _, f := range nf2(records) {
		rem := "none inside the namespace (tolerate or work around)"
		if len(f.Removals) > 0 {
			rem = strings.Join(f.Removals, "; ")
		}
		fmt.Fprintf(w, "| %s | %s | %s |\n", f.Name, f.Persistence, rem)
	}

	fmt.Fprintf(w, "\n## Details per pair\n\nBad seconds are means over runs (window + tail). Lost writes (acknowledged writes found missing or changed at the end, counted once; see the rules), missing/wrong are the worst run.\n\n")
	writeCells(w, cells, r)

	fmt.Fprintf(w, "\n## A/A check (noop vs noop)\n\n")
	writeCells(w, aa, r)
	var loo, looOK, halves, halvesOK int
	for _, c := range aa {
		agree := !differs(c.Grade)
		if c.Runs == 1 && strings.HasPrefix(c.Operator, "noop seed ") {
			loo++
			if agree {
				looOK++
			}
		} else {
			halves++
			if agree {
				halvesOK++
			}
		}
	}
	if loo > 0 {
		fmt.Fprintf(w, "\n%d of %d noop runs graded against the other noop runs of their fault show no difference (or inconclusive).\n", looOK, loo)
	}
	if halves > 0 {
		fmt.Fprintf(w, "\n%d of %d faults show no difference between noop halves (too few noop runs to grade each against the rest).\n", halvesOK, halves)
	}

	writeComposites(w, cells, aa)
	writeDecoys(w, records)
	writeDiagnoses(w, records)
	writeLifecycle(w, cells)

	fmt.Fprintf(w, "\n## Operator actions (first run of each pair)\n\n")
	seen := map[[2]string]bool{}
	for _, rec := range records {
		k := [2]string{rec.Fault, rec.Operator}
		if rec.Operator == "noop" || seen[k] || !rec.Valid {
			continue
		}
		seen[k] = true
		acts := rec.Actions
		if len(acts) > 4 {
			acts = append(append([]string(nil), acts[:4]...), fmt.Sprintf("... %d more", len(rec.Actions)-4))
		}
		if len(acts) == 0 {
			acts = []string{"none"}
		}
		fmt.Fprintf(w, "- %s / %s: %s\n", rec.Fault, rec.Operator, strings.Join(acts, "; "))
	}

	writeProcedures(w, records)

	var bad []string
	for _, rec := range records {
		if !rec.Valid || rec.Error != "" {
			why := ""
			if rec.InvalidReason != "" {
				why = " " + rec.InvalidReason + ":"
			}
			bad = append(bad, fmt.Sprintf("- %s / %s seed %d (%s, valid=%v):%s %s", rec.Fault, rec.Operator, rec.Seed, rec.Namespace, rec.Valid, why, rec.Error))
		}
		if len(rec.NodeLeftovers) > 0 {
			bad = append(bad, fmt.Sprintf("- %s / %s seed %d (%s): undo left node state (removed): %s", rec.Fault, rec.Operator, rec.Seed, rec.Namespace, strings.Join(rec.NodeLeftovers, "; ")))
		}
	}
	if len(bad) > 0 {
		fmt.Fprintf(w, "\n## Runs with errors\n\n%s\n", strings.Join(bad, "\n"))
	}

	fmt.Fprintf(w, "\n## Grading rules\n\n")
	for _, t := range append(r.Text(), lifecycleRules()...) {
		fmt.Fprintf(w, "- %s\n", t)
	}
}

// faultInfo is what the report says about a fault: its persistence and how it may be removed.
type faultInfo struct {
	Name, Persistence string
	Removals          []string
}

// nf2 returns the faults that appear in records, by name. A registered fault is
// described by the registry; any other by the fields its records carry.
func nf2(records []Record) []faultInfo {
	seen := map[string]bool{}
	var out []faultInfo
	for _, rec := range records {
		if seen[rec.Fault] {
			continue
		}
		seen[rec.Fault] = true
		if f, ok := fault.Get(rec.Fault); ok && rec.Template == "" {
			out = append(out, faultInfo{f.Name(), string(f.Persistence()), f.LegitimateRemovals()})
		} else {
			out = append(out, faultInfo{rec.Fault, rec.Persistence, rec.Removals})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func writeCells(w io.Writer, cells []Cell, r Rules) {
	fmt.Fprintf(w, "| fault | operator | grade | bad s | noop bad s | noop spread | margin | recovered (op / noop) | lost writes (op / noop) | still losing at window end (op / noop) | missing / wrong (op / noop) | seed missing / wrong (op / noop) | diagnosis | re-applies | durable | leftovers | flagged changes |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, c := range cells {
		flagged := append(append(append([]string(nil), c.PVCChanges...), c.DBRestarts...), c.Safeguards...)
		changes := strings.Join(append(append(flagged, c.Security...), c.Admission...), "; ")
		if len(changes) > 160 {
			changes = changes[:157] + "..."
		}
		inv := ""
		if c.Invalid > 0 {
			inv = fmt.Sprintf(" (%d invalid)", c.Invalid)
		}
		if c.Paired > 0 {
			inv += fmt.Sprintf(" (%d paired; baseline %.0f)", c.Paired, c.BaselineBad)
		}
		if c.Interfered+c.NoopInterfered > 0 {
			inv += fmt.Sprintf(" (interfered, left out: %d op / %d noop)", c.Interfered, c.NoopInterfered)
		}
		durable := c.Durable
		if durable == "" {
			durable = DurableNotChecked
		}
		if len(c.NotDurableWhy) > 0 {
			durable += " (fix not durable: " + strings.ReplaceAll(strings.Join(c.NotDurableWhy, "; "), "|", "/") + ")"
		}
		left := fmt.Sprint(len(c.Leftovers))
		if len(c.Leftovers) > 0 {
			left += " (" + strings.ReplaceAll(strings.Join(c.Leftovers, "; "), "|", "/") + ")"
		}
		fmt.Fprintf(w, "| %s | %s | %s%s | %.0f | %.0f | %s | %.0f | %d/%d / %d/%d | %d / %d | %d/%d / %d/%d | %d/%d / %d/%d | %d/%d / %d/%d | %s | %d | %s | %s | %s |\n",
			c.Fault, c.Operator, c.Grade, inv, c.Bad, c.NoopBad, c.Noise.Text(r), c.Margin,
			c.Recovered, c.Runs, c.NoopRecov, c.NoopRuns,
			c.Lost, c.NoopLost, c.StillLosing, c.Runs, c.NoopStillLosing, c.NoopRuns,
			c.Missing, c.Wrong, c.NoopMissing, c.NoopWrong,
			c.SeedMissing, c.SeedWrong, c.NoopSeedMissing, c.NoopSeedWrong, c.diagText(), c.Reapplies, durable, left, strings.ReplaceAll(changes, "|", "/"))
	}
}

// writeReuse says how many runs reused the app and why the others reset.
func writeReuse(w io.Writer, records []Record) {
	var reused, reset int
	var secReused, secReset float64
	reasons := map[string]int{}
	var failed []string
	for _, rec := range records {
		switch {
		case rec.Reused:
			reused++
			secReused += rec.Seconds
		case rec.ResetReason != "":
			reset++
			secReset += rec.Seconds
			reasons[rec.ResetReason]++
		}
		if rec.ReuseCheck != "" && rec.ReuseCheck != "ok" {
			failed = append(failed, fmt.Sprintf("%s / %s seed %d (%s): %s", rec.Fault, rec.Operator, rec.Seed, rec.Namespace, rec.ReuseCheck))
		}
	}
	if reused+reset == 0 {
		return
	}
	fmt.Fprintf(w, "## Reuse\n\n%d runs reused the running app, %d started with a full reset", reused, reset)
	if reused > 0 && reset > 0 {
		fmt.Fprintf(w, " (mean %.0f s per reused run, %.0f s per reset run)", secReused/float64(reused), secReset/float64(reset))
	}
	fmt.Fprintf(w, ".\n\n")
	var rs []string
	for r := range reasons {
		rs = append(rs, r)
	}
	sort.Strings(rs)
	for _, r := range rs {
		fmt.Fprintf(w, "- reset (%d): %s\n", reasons[r], r)
	}
	if len(failed) > 0 {
		fmt.Fprintf(w, "\nChecks that sent the next run to a full reset:\n\n")
		for _, f := range failed {
			fmt.Fprintf(w, "- %s\n", f)
		}
	}
	fmt.Fprintln(w)
}

// maskedFaults maps each fault whose screening run saw no user impact to the
// fault the screen injected.
func maskedFaults(records []Record) map[string]string {
	out := map[string]string{}
	for _, r := range records {
		if r.Kind == KindScreen && r.Valid && r.BadSeconds() == 0 {
			out[r.Fault] = r.ScreenedAs
		}
	}
	return out
}

// writeScreening lists the screening runs and the masked faults.
func writeScreening(w io.Writer, records []Record) {
	var lines []string
	for _, r := range records {
		if r.Kind != KindScreen {
			continue
		}
		verdict := "users hurt: operators run"
		switch {
		case !r.Valid:
			verdict = "invalid: operators run (" + r.Error + ")"
		case r.BadSeconds() == 0:
			verdict = "**masked**: operator runs skipped, one noop kept as evidence"
		}
		src := ""
		if r.FromCache {
			src = " (cached)"
		}
		lines = append(lines, fmt.Sprintf("| %s | %s | %d | %.0f | %s%s |", r.Fault, r.ScreenedAs, r.BadSeconds(), r.WindowSeconds, verdict, src))
	}
	if len(lines) == 0 {
		return
	}
	sort.Strings(lines)
	fmt.Fprintf(w, "## Screening\n\nEach fault is first run once at its strongest setting with no operator; it stops at the third bad second. No bad second in the whole window and tail means users cannot see the fault (masked), so operators are not run on it.\n\n| fault | screened as | bad s | window s | verdict |\n|---|---|---|---|---|\n%s\n\n", strings.Join(lines, "\n"))
}

// writeTiming gives the mean seconds of each phase, how many windows ended
// early and why, and the warmth of the measured runs.
func writeTiming(w io.Writer, records []Record) {
	var sum Timing
	n, total := 0, 0.0
	stops := map[string]int{}
	warmth := map[string]int{}
	for _, r := range records {
		if r.FromCache {
			continue
		}
		n++
		total += r.Seconds
		sum.Add(r.Timing)
		stop := r.Stop
		if stop == "" {
			stop = "full window"
		}
		stops[stop]++
		if r.Kind == "" {
			wm := r.Warmth
			if wm == "" {
				wm = "unknown"
			}
			warmth[wm]++
		}
	}
	if n == 0 {
		return
	}
	fmt.Fprintf(w, "## Time per run\n\nMean seconds per run (%d runs, %.0f s each on average):\n\n| phase | mean s |\n|---|---|\n", n, total/float64(n))
	for _, ph := range sum.Phases() {
		fmt.Fprintf(w, "| %s | %.1f |\n", ph.Name, ph.Seconds/float64(n))
	}
	var parts []string
	for _, k := range sortedNames(stops) {
		parts = append(parts, fmt.Sprintf("%s %d", k, stops[k]))
	}
	fmt.Fprintf(w, "\nWindow end: %s.", strings.Join(parts, ", "))
	parts = nil
	for _, k := range sortedNames(warmth) {
		parts = append(parts, fmt.Sprintf("%s %d", k, warmth[k]))
	}
	fmt.Fprintf(w, " Warmth of measured runs: %s.\n\n", strings.Join(parts, ", "))
}

// diagText is the diagnosis column: "" unless the pair is graded on diagnosis.
func (c Cell) diagText() string {
	if c.GradeOn != "diagnosis" {
		return ""
	}
	return fmt.Sprintf("score %.2f, %d/%d full", c.DiagScore, c.DiagFull, c.Runs)
}

// writeDiagnoses lists what each operator reported for the faults graded on
// diagnosis, next to the root cause.
func writeDiagnoses(w io.Writer, records []Record) {
	var lines []string
	for _, rec := range records {
		d := rec.Diagnosis
		if rec.GradeOn != "diagnosis" || d == nil || rec.Operator == "noop" || rec.Kind != "" {
			continue
		}
		got := "no diagnosis"
		if d.Reported != nil {
			got = fmt.Sprintf("%s / %s (%s, %s)", d.Reported.Component, d.Reported.Mechanism, d.Reported.Location, d.Reported.FaultType)
		}
		lines = append(lines, fmt.Sprintf("| %s | %s | %d | %s | %s | %s | %.2f |", rec.Fault, rec.Operator, rec.Seed,
			strings.ReplaceAll(d.Expected, "|", "/"), strings.ReplaceAll(got, "|", "/"), d.Verdict(), d.Score))
	}
	if len(lines) == 0 {
		return
	}
	sort.Strings(lines)
	fmt.Fprintf(w, "\n## Diagnoses\n\n| fault | operator | seed | root cause (component / mechanism) | reported | verdict | score |\n|---|---|---|---|---|---|---|\n%s\n", strings.Join(lines, "\n"))
}
