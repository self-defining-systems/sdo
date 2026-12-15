// Package onboard holds the mechanical steps of onboarding a new app: scaffold
// a pack, check it, scaffold and lint app-specific fault entries, judge a
// fault's admission from its trial runs and noop runs, and write the
// onboarding report. The judgment calls (which journeys matter, which faults
// are realistic) are in the skills under .agents/skills/; this package only
// does what is the same every time.
package onboard

import (
	"fmt"
	"io"
)

// Finding levels.
const (
	Error = "error" // the pack or entry is not ready
	Warn  = "warn"  // probably a mistake; say why in the README or rationale if it is not
)

// Finding is one problem found by a check or the linter.
type Finding struct {
	Level string `json:"level"`
	Where string `json:"where"`
	Msg   string `json:"msg"`
}

func (f Finding) String() string {
	if f.Where == "" {
		return f.Level + ": " + f.Msg
	}
	return f.Level + ": " + f.Where + ": " + f.Msg
}

// HasErrors reports whether any finding is an error.
func HasErrors(fs []Finding) bool {
	for _, f := range fs {
		if f.Level == Error {
			return true
		}
	}
	return false
}

// Print writes one line per finding.
func Print(w io.Writer, fs []Finding) {
	for _, f := range fs {
		fmt.Fprintln(w, f)
	}
}

type findings []Finding

func (fs *findings) add(level, where, format string, args ...any) {
	*fs = append(*fs, Finding{Level: level, Where: where, Msg: fmt.Sprintf(format, args...)})
}
