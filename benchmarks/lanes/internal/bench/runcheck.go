package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// RunCheck is a command the spec runs after every run's collect, before the lane is released or reset: it reads the
// run's directory (and may read the lane, which still exists) and says whether the run's record is complete. A check
// never changes the grade or the run's status; an incomplete answer is recorded in the result (ChecksIncomplete) and
// logged, and with Hold the lane is kept as it is for incomplete evidence, so what is missing can still be collected.
// The command is the spec's, not the subject's: a check can be newer than the subject's pinned checkout.
type RunCheck struct {
	Name string `json:"name"`
	// Command runs as `sh -c` on the lane's host in Dir, with the lane's environment and BENCH_RUN_DIR (the run's
	// directory), BENCH_RUN and BENCH_FAULT. Its last stdout line is
	// {"complete": bool, "gaps": [...], "summary": "..."}; a non-zero exit or another last line is a failed check.
	Command string `json:"command"`
	Dir     string `json:"dir,omitempty"`
	// Timeout bounds the command (Go duration; default DefaultCheckTimeout).
	Timeout string `json:"timeout,omitempty"`
	// Hold keeps the lane for an incomplete or failed check, as for incomplete evidence.
	Hold bool `json:"hold,omitempty"`
}

// DefaultCheckTimeout bounds a run check that states no timeout.
const DefaultCheckTimeout = 5 * time.Minute

// CheckResult is one run check's answer, in the run's result.
type CheckResult struct {
	Name     string   `json:"name"`
	Complete bool     `json:"complete"`
	Gaps     []string `json:"gaps,omitempty"`
	Summary  string   `json:"summary,omitempty"`
	// Error says why the check gave no answer (it failed, timed out or wrote no answer line).
	Error string `json:"error,omitempty"`
}

func (c RunCheck) validate() error {
	if strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.Command) == "" {
		return fmt.Errorf("check %q: name and command are required", c.Name)
	}
	if c.Timeout != "" {
		if d, err := time.ParseDuration(c.Timeout); err != nil || d <= 0 {
			return fmt.Errorf("check %s: timeout %q is not a positive duration", c.Name, c.Timeout)
		}
	}
	return nil
}

func (c RunCheck) timeout() time.Duration {
	if d, err := time.ParseDuration(c.Timeout); err == nil && d > 0 {
		return d
	}
	return DefaultCheckTimeout
}

// runCheck runs one check and reads its answer; log gets its whole output.
func runCheck(ctx context.Context, c RunCheck, env []string, log io.Writer) CheckResult {
	res := CheckResult{Name: c.Name}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", c.Command)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), env...)
	var stdout bytes.Buffer
	if log == nil {
		log = io.Discard
	}
	cmd.Stdout = io.MultiWriter(&stdout, log)
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	err := cmd.Run()
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	switch {
	case ctx.Err() != nil:
		res.Error = fmt.Sprintf("timed out after %s", c.timeout())
	case err != nil:
		res.Error = fmt.Sprintf("%v: %s", err, clip(last, 200))
	default:
		var answer struct {
			Complete *bool    `json:"complete"`
			Gaps     []string `json:"gaps"`
			Summary  string   `json:"summary"`
		}
		if json.Unmarshal([]byte(last), &answer) != nil || answer.Complete == nil {
			res.Error = "no answer line: " + clip(last, 200)
		} else {
			res.Complete, res.Gaps, res.Summary = *answer.Complete, answer.Gaps, answer.Summary
		}
	}
	return res
}

// incomplete is the one-line verdict of a check that is not complete ("" when it is).
func (c CheckResult) incomplete() string {
	switch {
	case c.Error != "":
		return c.Name + ": check failed: " + c.Error
	case !c.Complete:
		return c.Name + ": " + strings.Join(c.Gaps, "; ")
	}
	return ""
}

// checks runs the step's run checks over the run's directory; the lane still exists. An incomplete answer is logged
// and recorded; a check with Hold also holds the lane as incomplete evidence does.
func (r *stepRunner) checks(ctx context.Context, p *Prepared, rs *RunSpec, w Window) {
	if len(r.s.Checks) == 0 {
		return
	}
	env := append(r.laneEnv(p), append(w.env(), "BENCH_RUN_DIR="+r.dir, "BENCH_RUN="+rs.ID, "BENCH_FAULT="+faultArg(rs.Fault))...)
	var incomplete, held []string
	for _, c := range r.s.Checks {
		start := time.Now()
		r.phase("check", c.Name)
		fmt.Fprintf(r.hookLog, "--- %s check %s\n", time.Now().UTC().Format(time.RFC3339), c.Name)
		res := runCheck(ctx, c, env, r.hookLog)
		r.res.Checks = append(r.res.Checks, res)
		why := res.incomplete()
		r.interval("check "+c.Name, start, why == "", why)
		if why == "" {
			continue
		}
		r.logf("RUN CHECK INCOMPLETE (recorded, the run stands; the lane still exists) %s", clip(why, 600))
		incomplete = append(incomplete, why)
		if c.Hold {
			held = append(held, why)
		}
	}
	r.res.ChecksIncomplete = clip(strings.Join(incomplete, " | "), 600)
	if len(held) > 0 {
		r.res.EvidenceIncomplete = clip(strings.TrimPrefix(r.res.EvidenceIncomplete+"; check "+strings.Join(held, "; check "), "; "), 600)
	}
}
