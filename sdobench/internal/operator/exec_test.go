package operator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func TestExecCommandVar(t *testing.T) {
	for name, want := range map[string]string{
		"exec":          "SDOBENCH_EXEC_CMD",
		"exec:":         "SDOBENCH_EXEC_CMD",
		"exec:sdo":      "SDOBENCH_EXEC_CMD_SDO",
		"exec:my-op.v2": "SDOBENCH_EXEC_CMD_MY_OP_V2",
	} {
		if got := execCommandVar(name); got != want {
			t.Errorf("%s: got %s, want %s", name, got, want)
		}
	}
}

func TestGetLabelledExec(t *testing.T) {
	op, ok := Get("exec:sdo")
	if !ok || op.Name() != "exec:sdo" {
		t.Fatalf("Get(exec:sdo) = %v, %v", op, ok)
	}
	if _, ok := op.(Process); !ok {
		t.Error("exec is not a Process")
	}
	if _, ok := Get("exec:"); ok {
		t.Error("an empty label resolved")
	}
	if _, ok := Get("exec"); !ok {
		t.Error("plain exec is not registered")
	}
}

func TestExecLabelledCommandWins(t *testing.T) {
	t.Setenv("SDOBENCH_EXEC_CMD", "generic")
	t.Setenv("SDOBENCH_EXEC_CMD_SDO", "specific")
	if c, _ := newExec("exec:sdo").command(); c != "specific" {
		t.Errorf("exec:sdo command = %q", c)
	}
	if c, _ := newExec("exec:other").command(); c != "generic" {
		t.Errorf("exec:other command = %q", c)
	}
	t.Setenv("SDOBENCH_EXEC_CMD", "")
	if _, err := newExec("exec:other").command(); err == nil || !strings.Contains(err.Error(), "SDOBENCH_EXEC_CMD_OTHER") {
		t.Errorf("missing command: err = %v", err)
	}
}

// The command sees the run's environment, its stdout lines become actions, it
// writes the report where the run loop reads it, and the operator idles after
// it exits until the window ends.
func TestExecRunsCommandWithRunEnvironment(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.json")
	op := newExec("exec:test")
	op.OutDir = filepath.Join(dir, "out")
	op.Command = `echo "ns=$SDOBENCH_NAMESPACE ctx=$SDOBENCH_KUBE_CONTEXT cluster=$SDOBENCH_KIND_CLUSTER" > "$SDOBENCH_OUT/env.txt"
echo "$SDOBENCH_DEADLINE" >> "$SDOBENCH_OUT/env.txt"
echo "restarted deploy/api"
echo
echo "  scaled deploy/worker to 2  "
echo 'oops' >&2
printf '{"component":"deploy/api","mechanism":"crash"}' > "$SDOBENCH_REPORT"`
	e := env.Env{Namespace: "ns1", KindCluster: "c1", ReportPath: report}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- op.Run(ctx, e) }()
	waitFor(t, func() bool { return !op.Running() && len(op.Actions()) >= 2 })
	select {
	case <-errc:
		t.Fatal("Run returned before the window ended")
	default:
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("Run: %v", err)
	}
	var details []string
	for _, a := range op.Actions() {
		details = append(details, a.Detail)
	}
	if len(details) != 2 || details[0] != "restarted deploy/api" || details[1] != "scaled deploy/worker to 2" {
		t.Errorf("actions = %q", details)
	}
	b, err := os.ReadFile(filepath.Join(op.OutDir, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if lines[0] != "ns=ns1 ctx=kind-c1 cluster=c1" {
		t.Errorf("env = %q", lines[0])
	}
	if _, err := time.Parse(time.RFC3339, lines[1]); err != nil {
		t.Errorf("deadline %q: %v", lines[1], err)
	}
	if b, _ := os.ReadFile(report); !strings.Contains(string(b), "deploy/api") {
		t.Errorf("report = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(op.OutDir, "stderr.log")); !strings.HasPrefix(string(b), "oops\nexec done") {
		t.Errorf("stderr.log = %q", b)
	}
}

// A command still running when the window ends is killed with its children.
func TestExecKilledAtWindowEnd(t *testing.T) {
	dir := t.TempDir()
	op := newExec("exec")
	op.OutDir = dir
	op.Command = `echo started; sleep 30 & wait`
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- op.Run(ctx, env.Env{Namespace: "ns1"}) }()
	waitFor(t, func() bool { return len(op.Actions()) == 1 })
	if !op.Running() {
		t.Error("not Running while the command runs")
	}
	start := time.Now()
	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("stopping took %s", d)
	}
	acts := op.Actions()
	if len(acts) != 1 {
		t.Errorf("actions = %v", acts)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "stderr.log")); !strings.Contains(string(b), "exec stopped by the window end") {
		t.Errorf("stderr.log = %q", b)
	}
}

// A failing command is reported as the operator's error once the window ends.
func TestExecFailureIsAnError(t *testing.T) {
	op := newExec("exec")
	op.OutDir = t.TempDir()
	op.Command = `exit 3`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- op.Run(ctx, env.Env{Namespace: "ns1"}) }()
	waitFor(t, func() bool {
		b, _ := os.ReadFile(filepath.Join(op.OutDir, "stderr.log"))
		return !op.Running() && strings.Contains(string(b), "exec failed")
	})
	if acts := op.Actions(); len(acts) != 0 {
		t.Errorf("actions = %v", acts)
	}
	cancel()
	if err := <-errc; err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("Run error = %v", err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("condition not met in 5s")
}

func TestExecExposesLiveTrafficWithoutReportingActions(t *testing.T) {
	op := newExec("exec:test")
	op.OutDir = t.TempDir()
	// Samples keep coming after the first bad bucket: users hurt again show as a newer last_bad.
	op.Command = `while ! grep -q '"last_bad":{"Start":"2026-01-01T00:00:30Z"' "$SDOBENCH_TRAFFIC"; do sleep 0.05; done
cp "$SDOBENCH_TRAFFIC" "$SDOBENCH_OUT/seen.jsonl"`
	inject := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var calls int
	op.SetTrafficSampler(func(now time.Time) TrafficSample {
		calls++
		sample := TrafficSample{InjectAt: inject, ObservedAt: now, Requests: 6}
		if calls > 1 {
			sample.FirstBad = &checker.Bucket{Start: inject, Failed: 6}
			sample.LastBad = sample.FirstBad
		}
		if calls > 2 {
			sample.LastBad = &checker.Bucket{Start: inject.Add(30 * time.Second), Failed: 6}
		}
		return sample
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- op.Run(ctx, env.Env{Namespace: "ns1"}) }()
	path := filepath.Join(op.OutDir, "seen.jsonl")
	waitFor(t, func() bool {
		b, _ := os.ReadFile(path)
		return strings.Contains(string(b), `"last_bad":{"Start":"2026-01-01T00:00:30Z"`)
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) < 3 || !strings.Contains(lines[0], `"first_bad":null`) || !strings.Contains(lines[0], `"last_bad":null`) ||
		!strings.Contains(lines[1], `"first_bad":{"Start":"2026-01-01T00:00:00Z","OK":0,"Failed":6`) {
		t.Fatalf("traffic read by exec = %q", b)
	}
	if acts := op.Actions(); len(acts) != 0 {
		t.Errorf("actions = %v", acts)
	}
}

// A command in standby is only waiting, so the early stop treats it as exited.
func TestExecStandbyIsNotRunning(t *testing.T) {
	op := newExec("exec:test")
	op.OutDir = t.TempDir()
	op.Command = `: > "$SDOBENCH_STANDBY"; while [ -e "$SDOBENCH_STANDBY" ]; do sleep 0.05; done; sleep 30`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- op.Run(ctx, env.Env{Namespace: "ns1"}) }()
	path := filepath.Join(op.OutDir, "standby")
	waitFor(t, func() bool {
		_, err := os.Stat(path)
		return err == nil && !op.Running()
	})
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	waitFor(t, op.Running)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if op.Running() {
		t.Fatal("running after the command ended")
	}
}
