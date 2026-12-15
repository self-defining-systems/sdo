package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// check-instance must exit nonzero, saying why, when the reference fix does not verify, the fault is still
// active after it, or the undo leaves the fault in place.
func TestFinishCheckExitCode(t *testing.T) {
	clean := &checker.Summary{}
	bad := &checker.Summary{BadSeconds: 7}
	ok := func() checkReport {
		return checkReport{Instance: "x", Fix: "restore", AfterFix: clean, Fixable: true}
	}
	cases := []struct {
		name         string
		mut          func(*checkReport)
		fixN, nFixes int
		want         int
		msg          string
	}{
		{"all good", func(*checkReport) {}, 1, 1, 0, ""},
		{"fix failed to apply", func(r *checkReport) { r.FixError = "kubectl: boom" }, 1, 1, 1, "failed: kubectl: boom"},
		{"fault active after the fix", func(r *checkReport) { r.ActiveAfterFix = true }, 1, 1, 1, "still active after the fix"},
		{"a mitigating fix leaves the cause active", func(r *checkReport) { r.ActiveAfterFix, r.FixEffect = true, template.Mitigates }, 1, 1, 0, ""},
		{"a removing fix must not", func(r *checkReport) { r.ActiveAfterFix, r.FixEffect = true, template.RemovesCause }, 1, 1, 1, "still active after the fix"},
		{"users still hurt after the fix", func(r *checkReport) { r.AfterFix = bad }, 1, 1, 1, "users still hurt"},
		{"undo failed", func(r *checkReport) { r.UndoError = "stuck" }, 1, 1, 1, "undo failed"},
		{"state not clean after undo", func(r *checkReport) { r.ActiveAfterUndo = true }, 1, 1, 1, "after the undo"},
		{"requested fix does not exist", func(r *checkReport) { r.Fix = "" }, 2, 1, 1, "no reference fix"},
		{"fix not requested, fault active after fix is not judged", func(r *checkReport) { r.ActiveAfterFix = true }, 0, 1, 0, ""},
		{"existing error", func(r *checkReport) { r.Error = "deploy: x" }, 1, 1, 1, "deploy: x"},
	}
	for _, c := range cases {
		rep := ok()
		c.mut(&rep)
		var out, errw bytes.Buffer
		got := finishCheck(&out, &errw, &rep, c.fixN, c.nFixes)
		if got != c.want {
			t.Errorf("%s: exit %d, want %d", c.name, got, c.want)
		}
		if !strings.Contains(errw.String(), c.msg) {
			t.Errorf("%s: stderr %q lacks %q", c.name, errw.String(), c.msg)
		}
		if !strings.Contains(out.String(), `"instance"`) {
			t.Errorf("%s: the JSON report must still be printed", c.name)
		}
	}
}

// The wait after the fix is the longer of the run's --settle and the entry's.
func TestTrialSettleTakesTheLonger(t *testing.T) {
	cfg := trialConfig{Settle: time.Minute}
	for _, c := range []struct {
		entry string
		want  time.Duration
	}{{"", time.Minute}, {"30s", time.Minute}, {"3m", 3 * time.Minute}} {
		if got := cfg.settleFor(&template.Entry{Settle: c.entry}); got != c.want {
			t.Errorf("entry settle %q: wait %v, want %v", c.entry, got, c.want)
		}
	}
}
