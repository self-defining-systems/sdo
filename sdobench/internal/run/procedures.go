package run

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// ProcedureUse says whether the operator ran one of the app's own operations
// procedures the fault declares (template.Procedure), matched against the
// operator's log of `kubectl exec` calls. It is recorded for analysis and
// never scored: any fix that restores users counts the same.
type ProcedureUse struct {
	Name string `json:"name"`
	// Known is false when the operator keeps no log of its in-pod commands;
	// Used then says nothing.
	Known   bool      `json:"known"`
	Used    bool      `json:"used"`
	At      time.Time `json:"at,omitzero"`
	Command string    `json:"command,omitempty"` // the first matching command
}

// proceduresLister is implemented by template instances: the procedures the
// entry declares.
type proceduresLister interface {
	Procedures() []template.Procedure
}

// procedureUses matches the fault's declared procedures against the
// operator's in-pod commands; nil when the fault declares none.
func procedureUses(f any, op operator.Operator) []ProcedureUse {
	pl, ok := f.(proceduresLister)
	if !ok {
		return nil
	}
	ps := pl.Procedures()
	if len(ps) == 0 {
		return nil
	}
	var cmds []operator.Exec
	known := false
	if cr, ok := op.(operator.CommandReporter); ok {
		cmds, known = cr.PodCommands()
	}
	out := make([]ProcedureUse, 0, len(ps))
	for _, p := range ps {
		u := ProcedureUse{Name: p.Name, Known: known}
		re, err := regexp.Compile(p.Command)
		if err != nil {
			out = append(out, u)
			continue
		}
		for _, c := range cmds {
			if matchesProcedure(p, re, c) {
				u.Used, u.At, u.Command = true, c.Time, c.Command
				break
			}
		}
		out = append(out, u)
	}
	return out
}

// matchesProcedure: the command ran in the procedure's workload (any kind
// spelling, or one of its pods), in its container when both name one, and
// the command line matches.
func matchesProcedure(p template.Procedure, re *regexp.Regexp, c operator.Exec) bool {
	if !sameComponent(p.Workload, c.Target) {
		return false
	}
	if p.Container != "" && c.Container != "" && p.Container != c.Container {
		return false
	}
	return re.MatchString(c.Command)
}

// writeProcedures lists, per operator run, whether the operator used the app
// procedures its fault declares. Informational: no grade reads it.
func writeProcedures(w io.Writer, records []Record) {
	var lines []string
	for _, rec := range records {
		if rec.Operator == "noop" || !rec.Valid || len(rec.Procedures) == 0 {
			continue
		}
		var parts []string
		for _, u := range rec.Procedures {
			switch {
			case !u.Known:
				parts = append(parts, u.Name+": unknown (no command log)")
			case u.Used:
				parts = append(parts, fmt.Sprintf("%s: used at %s", u.Name, u.At.Format("15:04:05")))
			default:
				parts = append(parts, u.Name+": not used")
			}
		}
		lines = append(lines, fmt.Sprintf("- %s / %s seed %d: %s", rec.Fault, rec.Operator, rec.Seed, strings.Join(parts, "; ")))
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(w, "\n## App procedures the faults declare (not scored)\n\n%s\n", strings.Join(lines, "\n"))
}
