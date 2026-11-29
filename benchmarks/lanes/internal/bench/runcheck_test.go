//go:build integration

package bench

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A run check's answer is its last stdout line; a failure, a timeout or another last line is no answer.
func TestARunCheckReadsItsLastLineAndNamesWhatIsMissing(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, command, timeout string
		want                   CheckResult
		incomplete             string
	}{
		{"complete", `echo progress; echo '{"complete": true, "summary": "2/2 timed"}'`, "",
			CheckResult{Name: "complete", Complete: true, Summary: "2/2 timed"}, ""},
		{"gaps", `echo '{"complete": false, "gaps": ["f2: repair_write (none)"]}'`, "",
			CheckResult{Name: "gaps", Gaps: []string{"f2: repair_write (none)"}}, "gaps: f2: repair_write (none)"},
		{"env", `test "$BENCH_RUN_DIR" = /runs/r1 && echo '{"complete": true}'`, "",
			CheckResult{Name: "env", Complete: true}, ""},
		{"exit", `echo '{"complete": true}'; exit 3`, "", CheckResult{Name: "exit"}, "exit: check failed: exit status 3"},
		{"no-answer", `echo done`, "", CheckResult{Name: "no-answer"}, "no-answer: check failed: no answer line: done"},
		{"slow", `sleep 5; echo '{"complete": true}'`, "200ms", CheckResult{Name: "slow"}, "slow: check failed: timed out after 200ms"},
	} {
		got := runCheck(ctx, RunCheck{Name: tc.name, Command: tc.command, Timeout: tc.timeout}, []string{"BENCH_RUN_DIR=/runs/r1"}, nil)
		gotErr := got.Error
		got.Error = ""
		if g, w := mustJSON(t, got), mustJSON(t, tc.want); g != w {
			t.Errorf("%s: got %s, want %s (error %q)", tc.name, g, w, gotErr)
		}
		got.Error = gotErr
		if !strings.HasPrefix(got.incomplete(), tc.incomplete) || (tc.incomplete == "") != (got.incomplete() == "") {
			t.Errorf("%s: incomplete %q, want prefix %q", tc.name, got.incomplete(), tc.incomplete)
		}
	}
}

func TestASpecRefusesACheckWithoutNameCommandOrAPositiveTimeout(t *testing.T) {
	for _, c := range []RunCheck{{Command: "x"}, {Name: "x"}, {Name: "x", Command: "y", Timeout: "soon"}, {Name: "x", Command: "y", Timeout: "-1s"}} {
		if c.validate() == nil {
			t.Errorf("%+v: accepted", c)
		}
	}
	if err := (RunCheck{Name: "timing", Command: "true", Timeout: "2m"}).validate(); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Through real steps and hooks: a spec's run check runs after collect, before the lane is torn down, over the run's
// directory; its incomplete answer is in the run's result and run.json, and the run stands.
func TestBenchARunCheckRunsBeforeTheLaneIsReleasedAndRecordsItsGaps(t *testing.T) {
	if testing.Short() {
		t.Skip("real detached steps take several seconds: nightly tier")
	}
	l := newLab(t)
	seen := filepath.Join(l.hooks, "check-saw")
	script := filepath.Join(l.hooks, "check.sh")
	must(t, os.WriteFile(script, []byte(`cp "$BENCH_RUN_DIR/record.json" `+seen+`.record
cp "$HOOK_LOG" `+seen+`.hooks
echo '{"complete": false, "gaps": ["f1: repair_write (no_write_evidence)"]}'
`), 0o755))
	l.addReusing("e1", "checks: [{name: timing, command: 'sh "+script+"'}]\n")
	l.until("run done", func() bool { return l.exp("e1").Count(0).Done >= 1 })
	l.until("lane released", idle(l))
	var rf *RunFile
	for _, r := range l.exp("e1").Runs {
		if r.Status == StatusDone {
			r := r
			rf = &r
			break
		}
	}
	if rf == nil || !strings.Contains(rf.ChecksIncomplete, "timing: f1: repair_write (no_write_evidence)") {
		t.Fatalf("run file %+v", rf)
	}
	var res Result
	must(t, readJSON(filepath.Join(l.root.RunDir("e1", rf.ID), "result.json"), &res))
	if len(res.Checks) != 1 || res.Checks[0].Complete || res.Checks[0].Name != "timing" || res.Status != StatusDone {
		t.Fatalf("result checks %+v status %s", res.Checks, res.Status)
	}
	if _, err := os.Stat(seen + ".record"); err != nil {
		t.Fatalf("the check did not see the run's record: %v", err)
	}
	hooks, _ := os.ReadFile(seen + ".hooks")
	last := strings.LastIndex(string(hooks), "collect c1 e1")
	if last < 0 || strings.Contains(string(hooks)[last:], "teardown") {
		t.Fatalf("hooks when the check ran:\n%s", hooks)
	}
	if !strings.Contains(l.readRoot("bench.log"), "checks incomplete (the run stands)") {
		t.Fatalf("no log line for the incomplete check")
	}
}
