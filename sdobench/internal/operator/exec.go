package operator

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// ExecPrefix names a labelled exec operator: "exec:<label>" is the exec
// operator under its own name, so the runs of two external operators are
// graded apart. Its command is $SDOBENCH_EXEC_CMD_<LABEL> (upper case, other
// characters as '_'), else $SDOBENCH_EXEC_CMD.
const ExecPrefix = "exec:"

// execOp runs a user command for the window. It is how an operator that is not
// built into sdobench takes part: a script, another tool, or a watcher of an
// operator that already runs in the cluster on its own (an "attached"
// operator). sdobench still sees everything that changes in the namespace
// through its snapshots; the command adds what sdobench cannot see (its actions
// and its diagnosis).
//
// The command runs with `sh -c` and these environment variables:
//
//	SDOBENCH_NAMESPACE, SDOBENCH_KUBE_CONTEXT, SDOBENCH_KIND_CLUSTER  the app under test
//	SDOBENCH_REPORT    the diagnosis report file (CONTRACT.md "Diagnosis report")
//	SDOBENCH_TIMELINE  the append-only timeline file next to the report (CONTRACT.md "Operator timeline and lifecycle grades")
//	SDOBENCH_DEADLINE  when the window ends at the latest (RFC 3339, UTC); empty without one
//	SDOBENCH_OUT       a directory for the command's own artefacts (kept)
//	SDOBENCH_TRAFFIC   live harm samples from the run's existing checker (JSONL)
//	SDOBENCH_STANDBY   a file the command creates while it only waits (nothing is working on the app)
//
// Each non-empty stdout line is recorded as one action, so a command prints a
// line per step it took (or saw the attached operator take); stdout and stderr
// are also kept in SDOBENCH_OUT. The command is killed (its process group) when
// the window ends, so it should write the report as soon as it knows. If it
// exits earlier the operator idles until the window ends.
type execOp struct {
	recorder
	running       atomic.Bool
	standby       atomic.Pointer[string]
	name          string
	sampleTraffic func(time.Time) TrafficSample

	Command string // default: from the environment (see ExecPrefix)
	OutDir  string // default $SDOBENCH_EXEC_OUT or <RepoRoot>/results/exec/<ns>-<time>
}

func init() {
	Register(func() Operator { return &execOp{name: "exec"} })
}

// newExec returns the exec operator named name ("exec" or "exec:<label>").
func newExec(name string) *execOp { return &execOp{name: name} }

func (o *execOp) Name() string { return o.name }
func (o *execOp) Describe() string {
	return "runs an external command for the window ($SDOBENCH_EXEC_CMD; exec:<label> reads $SDOBENCH_EXEC_CMD_<LABEL> first); stdout lines are its actions"
}

// Running reports whether the command is still running and working: a command
// in standby counts as one that exited, so the early stop applies to it.
func (o *execOp) Running() bool {
	if !o.running.Load() {
		return false
	}
	if p := o.standby.Load(); p != nil {
		if _, err := os.Stat(*p); err == nil {
			return false
		}
	}
	return true
}

// execCommandVar is the environment variable that holds the command of the
// exec operator named name.
func execCommandVar(name string) string {
	label, ok := strings.CutPrefix(name, ExecPrefix)
	if !ok || label == "" {
		return "SDOBENCH_EXEC_CMD"
	}
	var b strings.Builder
	for _, r := range strings.ToUpper(label) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return "SDOBENCH_EXEC_CMD_" + b.String()
}

func (o *execOp) command() (string, error) {
	if o.Command != "" {
		return o.Command, nil
	}
	if v := execCommandVar(o.name); v != "SDOBENCH_EXEC_CMD" {
		if c := os.Getenv(v); c != "" {
			return c, nil
		}
	}
	if c := os.Getenv("SDOBENCH_EXEC_CMD"); c != "" {
		return c, nil
	}
	return "", fmt.Errorf("%s: no command: set %s or SDOBENCH_EXEC_CMD", o.name, execCommandVar(o.name))
}

func (o *execOp) outDir(e env.Env) string {
	if o.OutDir != "" {
		return o.OutDir
	}
	if d := os.Getenv("SDOBENCH_EXEC_OUT"); d != "" {
		return filepath.Join(d, e.Namespace+"-"+time.Now().UTC().Format("20060102T150405"))
	}
	root := e.RepoRoot
	if root == "" {
		root = "."
	}
	return filepath.Join(root, "results", "exec", e.Namespace+"-"+time.Now().UTC().Format("20060102T150405"))
}

// execArgs is the `env ... sh -c CMD` invocation (Env.Stream takes no
// environment of its own; the command inherits sdobench's).
func execArgs(e env.Env, cmd, report, out, traffic, standby string, deadline time.Time) []string {
	dl := ""
	if !deadline.IsZero() {
		dl = deadline.UTC().Format(time.RFC3339)
	}
	return []string{
		"SDOBENCH_NAMESPACE=" + e.Namespace,
		"SDOBENCH_KUBE_CONTEXT=" + e.KubeContext,
		"SDOBENCH_KIND_CLUSTER=" + e.KindCluster,
		"SDOBENCH_REPORT=" + report,
		"SDOBENCH_TIMELINE=" + env.TimelinePath(report),
		"SDOBENCH_DEADLINE=" + dl,
		"SDOBENCH_OUT=" + out,
		"SDOBENCH_TRAFFIC=" + traffic,
		"SDOBENCH_STANDBY=" + standby,
		"sh", "-c", cmd,
	}
}

func (o *execOp) Run(ctx context.Context, e env.Env) error {
	o.reset()
	o.standby.Store(nil)
	o.running.Store(true)
	stopped := sync.OnceFunc(func() { o.running.Store(false) })
	defer stopped()
	e = e.WithDefaults()
	cmd, err := o.command()
	if err != nil {
		return err
	}
	out := o.outDir(e)
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	report := e.ReportPath
	if report == "" {
		report = os.Getenv("SDOBENCH_REPORT")
	}
	if report == "" {
		report = filepath.Join(out, "report.json")
	}
	deadline, _ := ctx.Deadline()

	so, err := os.Create(filepath.Join(out, "stdout.log"))
	if err != nil {
		return err
	}
	defer so.Close()
	se, err := os.Create(filepath.Join(out, "stderr.log"))
	if err != nil {
		return err
	}
	defer se.Close()

	var trafficPath string
	if o.sampleTraffic != nil {
		trafficPath = filepath.Join(out, "traffic.jsonl")
		f, err := os.Create(trafficPath)
		if err != nil {
			return fmt.Errorf("open live traffic: %w", err)
		}
		trafficCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer f.Close()
			if err := publishTraffic(trafficCtx, f, o.sampleTraffic); err != nil {
				fmt.Fprintln(se, "live traffic:", err)
			}
		}()
		defer func() {
			cancel()
			<-done
		}()
	}

	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			fmt.Fprintln(so, line)
			if s := strings.TrimSpace(line); s != "" {
				o.record("%s", s)
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	start := time.Now()
	// A relative out directory stays valid for a command that changes directory.
	standby, err := filepath.Abs(filepath.Join(out, "standby"))
	if err != nil {
		return err
	}
	if err := os.Remove(standby); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear standby: %w", err)
	}
	o.standby.Store(&standby)
	runErr := e.Stream(ctx, nil, pw, se, "env", execArgs(e, cmd, report, out, trafficPath, standby, deadline)...)
	_ = pw.Close()
	<-done
	wall := time.Since(start).Round(time.Second)
	switch {
	case ctx.Err() != nil:
		fmt.Fprintf(se, "exec stopped by the window end (wall %s, out %s)\n", wall, out)
	case runErr != nil:
		fmt.Fprintf(se, "exec failed (wall %s, out %s): %v\n", wall, out, runErr)
	default:
		fmt.Fprintf(se, "exec done (wall %s, out %s)\n", wall, out)
	}
	failed := runErr != nil && ctx.Err() == nil
	stopped()
	<-ctx.Done()
	if failed {
		return fmt.Errorf("%s: %w", o.name, runErr)
	}
	return nil
}

// PodCommands are the `kubectl exec` calls among the command's action lines.
// The external process logs only what it chooses to print, so without such a
// line what it ran inside pods is unknown (ok false), not empty.
func (o *execOp) PodCommands() ([]Exec, bool) {
	var out []Exec
	for _, a := range o.Actions() {
		out = append(out, podExecs(a.Detail, a.Time)...)
	}
	return out, len(out) > 0
}
