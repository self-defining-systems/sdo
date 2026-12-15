package onboard

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// Screening outcomes of a generic instance.
const (
	ScreenImpact  = "impact"  // users saw it at full strength
	ScreenMasked  = "masked"  // the app absorbed it at full strength
	ScreenInvalid = "invalid" // the screen did not run (inject failed, setup failed, ...)
)

// ScreenRow is the screening result of one instance.
type ScreenRow struct {
	Fault      string `json:"fault"`
	Template   string `json:"template"`
	ScreenedAs string `json:"screened_as,omitempty"`
	Outcome    string `json:"outcome"`
	BadSeconds int    `json:"bad_seconds"`
	Failed     int    `json:"failed"`
	Wrong      int    `json:"wrong"`
	Slow       int    `json:"slow"`
	Why        string `json:"why,omitempty"`
}

// ScreenRows reads the screening runs of a suite (records with kind
// "screen"): an instance with no bad second at its strongest setting is
// masked. The last record of an instance wins (a resumed suite).
func ScreenRows(records []run.Record) []ScreenRow {
	by := map[string]ScreenRow{}
	for _, r := range records {
		if r.Kind != "screen" {
			continue
		}
		row := ScreenRow{Fault: r.Fault, Template: r.Template, ScreenedAs: r.ScreenedAs, BadSeconds: r.BadSeconds(),
			Failed: r.Window.Failed + r.Tail.Failed, Wrong: r.Window.Wrong + r.Tail.Wrong, Slow: r.Window.Slow + r.Tail.Slow}
		switch {
		case !r.Valid:
			row.Outcome, row.Why = ScreenInvalid, strings.TrimSpace(r.InvalidReason+": "+firstLine(r.Error))
		case row.BadSeconds == 0:
			row.Outcome = ScreenMasked
		default:
			row.Outcome = ScreenImpact
		}
		by[r.Fault] = row
	}
	out := make([]ScreenRow, 0, len(by))
	for _, r := range by {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Fault < out[j].Fault })
	return out
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return s
}

// Report is everything the onboarding report shows.
type Report struct {
	Pack       string
	PackChecks []Finding
	Screens    []ScreenRow
	Admissions []Admission
}

// Write writes the onboarding report as Markdown.
func (r Report) Write(w io.Writer) {
	fmt.Fprintf(w, "# Onboarding report: %s\n\n", r.Pack)
	fmt.Fprintf(w, "## Pack check\n\n")
	if len(r.PackChecks) == 0 {
		fmt.Fprintf(w, "No findings.\n\n")
	} else {
		for _, f := range r.PackChecks {
			fmt.Fprintf(w, "- %s\n", f)
		}
		fmt.Fprintln(w)
	}

	fmt.Fprintf(w, "## Generic faults (screening at full strength, no operator)\n\n")
	if len(r.Screens) == 0 {
		fmt.Fprintf(w, "Not run.\n\n")
	} else {
		count := map[string]int{}
		byTemplate := map[string][]string{}
		for _, s := range r.Screens {
			count[s.Outcome]++
			byTemplate[s.Template] = append(byTemplate[s.Template], s.Outcome)
		}
		fmt.Fprintf(w, "%d instances: %d with user impact, %d masked, %d invalid.\n\n", len(r.Screens), count[ScreenImpact], count[ScreenMasked], count[ScreenInvalid])
		fmt.Fprintf(w, "| instance | outcome | bad s | failed | wrong | slow | why |\n|---|---|---|---|---|---|---|\n")
		for _, s := range r.Screens {
			fmt.Fprintf(w, "| `%s` | %s | %d | %d | %d | %d | %s |\n", s.Fault, s.Outcome, s.BadSeconds, s.Failed, s.Wrong, s.Slow, strings.ReplaceAll(s.Why, "|", "/"))
		}
		var tmpls []string
		for t := range byTemplate {
			tmpls = append(tmpls, t)
		}
		sort.Strings(tmpls)
		fmt.Fprintf(w, "\nBy template:\n\n| template | impact | masked | invalid |\n|---|---|---|---|\n")
		for _, t := range tmpls {
			c := map[string]int{}
			for _, o := range byTemplate[t] {
				c[o]++
			}
			fmt.Fprintf(w, "| %s | %d | %d | %d |\n", t, c[ScreenImpact], c[ScreenMasked], c[ScreenInvalid])
		}
		fmt.Fprintln(w)
	}

	fmt.Fprintf(w, "## App-specific faults (admission)\n\n")
	if len(r.Admissions) == 0 {
		fmt.Fprintf(w, "None yet.\n")
		return
	}
	count := map[string]int{}
	for _, a := range r.Admissions {
		count[a.Verdict]++
	}
	fmt.Fprintf(w, "%d entries: %d admitted, %d pending (noop runs missing), %d unreliable, %d rejected.\n\n",
		len(r.Admissions), count[Admitted], count[Pending], count[Unreliable], count[Rejected])
	fmt.Fprintf(w, "| entry | verdict | grade on | bad s per trial | noop bad s | failed checks |\n|---|---|---|---|---|---|\n")
	for _, a := range r.Admissions {
		var bad []string
		for _, t := range a.Trials {
			bad = append(bad, fmt.Sprint(t.Hurt.BadSeconds))
		}
		var failed []string
		for _, c := range a.Checks {
			if !c.OK && !c.Skip && !c.Wait {
				failed = append(failed, c.Name+" ("+c.Detail+")")
			}
		}
		fmt.Fprintf(w, "| %s | **%s** | %s | %s | %v | %s |\n", a.Entry, a.Verdict, a.GradeOn, strings.Join(bad, ", "), a.NoopBad, strings.ReplaceAll(strings.Join(failed, "; "), "|", "/"))
	}
}
