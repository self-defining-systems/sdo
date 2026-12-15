package run

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// writeChurn is the report's "Background churn" section: per fault, what
// churn each run got and whether it set the fault off, and the noop runs'
// bad seconds with and without a trigger among the churn.
func writeChurn(w io.Writer, records []Record) {
	byFault := map[string][]Record{}
	var faults []string
	for _, r := range records {
		if r.Churn == nil || !r.Valid || r.Kind == KindScreen {
			continue
		}
		if _, ok := byFault[r.Fault]; !ok {
			faults = append(faults, r.Fault)
		}
		byFault[r.Fault] = append(byFault[r.Fault], r)
	}
	if len(faults) == 0 {
		return
	}
	sort.Strings(faults)
	fmt.Fprintf(w, "## Background churn\n\n")
	fmt.Fprintf(w, "Every measured run got one or two ordinary operations at random times inside its window (`--churn`), drawn from the seed and the fault, so runs with the same seed churned alike. A trigger is an operation in the fault's measured trigger set (`triggers:`, from `sdobench fault admit`); \"set off\" marks a run where one ran.\n\n")
	fmt.Fprintf(w, "| fault | triggers | noop bad s, trigger ran | noop bad s, no trigger | runs: operator seed: churn (s after inject) → bad s |\n|---|---|---|---|---|\n")
	for _, f := range faults {
		rs := byFault[f]
		sort.SliceStable(rs, func(i, j int) bool {
			if rs[i].Operator != rs[j].Operator {
				return rs[i].Operator < rs[j].Operator
			}
			return rs[i].Seed < rs[j].Seed
		})
		trig := "not measured"
		if t := rs[0].Churn.Triggers; t != nil {
			trig = strings.Join(t, ", ")
			if len(t) == 0 {
				trig = "none (latent, nothing sets it off)"
			}
		}
		var with, without []string
		var runs []string
		for _, r := range rs {
			var acts []string
			for _, ev := range r.Churn.Events {
				s := fmt.Sprintf("%s @%.0f", ev.Action, ev.At)
				switch {
				case ev.Skipped != "":
					s += " (skipped)"
				case ev.Error != "":
					s += " (error)"
				}
				acts = append(acts, s)
			}
			if len(acts) == 0 {
				acts = []string{"none"}
				if r.Churn.Error != "" {
					acts = []string{"none (" + r.Churn.Error + ")"}
				}
			}
			mark := ""
			if r.Churn.Triggered {
				mark = " set off"
			}
			op := r.Operator
			if r.Kind == KindControl {
				op += " control"
			}
			runs = append(runs, fmt.Sprintf("%s %d: %s → %d%s", op, r.Seed, strings.Join(acts, ", "), r.BadSeconds(), mark))
			if r.Operator == "noop" && r.Kind == "" && (r.Interference == nil || !r.Interference.Interfered) {
				if r.Churn.Triggered {
					with = append(with, fmt.Sprint(r.BadSeconds()))
				} else {
					without = append(without, fmt.Sprint(r.BadSeconds()))
				}
			}
		}
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", f, trig, orDash(strings.Join(with, ", ")), orDash(strings.Join(without, ", ")), strings.Join(runs, "; "))
	}
	fmt.Fprintln(w)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
