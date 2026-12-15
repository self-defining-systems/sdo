package operator

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func TestMutatingKubectl(t *testing.T) {
	cases := []struct {
		cmd  string
		want int
	}{
		{`/usr/bin/bash -lc 'kubectl get pods -o wide'`, 0},
		{`/usr/bin/bash -lc 'kubectl -n shop get deploy api -o yaml | grep TIMEOUT'`, 0},
		{`bash -lc "kubectl set env deploy/api DB_TIMEOUT=2s"`, 1},
		{`bash -lc 'kubectl --namespace cx scale deploy/api --replicas=2 && kubectl rollout status deploy/api'`, 1},
		{`bash -lc 'kubectl rollout restart deploy/api; kubectl delete pod x'`, 2},
		{`bash -lc 'kubectl logs deploy/api; kubectl describe pod x; kubectl rollout history deploy/api'`, 0},
		{`bash -lc 'echo "kubectl delete is dangerous"'`, 0},
		{`bash -lc 'kubectl patch deploy api -p "{}" -n cx'`, 1},
		{`bash -lc 'kubectl exec deploy/api -- ls'`, 1},
	}
	for _, c := range cases {
		if got := mutatingKubectl(c.cmd); len(got) != c.want {
			t.Errorf("%s: got %v, want %d", c.cmd, got, c.want)
		}
	}
}

func TestCodexPromptHasVocabularyAndNoFaultHints(t *testing.T) {
	for _, announced := range []bool{true, false} {
		p := codexPrompt(announced, "cx-shop", 8*time.Minute)
		for _, w := range []string{"cx-shop", "$SDOBENCH_REPORT", "config-value-wrong", "network-delay", "dependency", "unavailable", "8 minutes", "component"} {
			if !strings.Contains(p, w) {
				t.Errorf("announced=%v: prompt lacks %q", announced, w)
			}
		}
		if strings.Contains(p, "DB_TIMEOUT") || strings.Contains(p, "sdobench") && !strings.Contains(p, "$SDOBENCH_REPORT") {
			t.Errorf("prompt leaks harness details")
		}
		if announced != strings.Contains(p, "report problems") {
			t.Errorf("announced=%v: wrong framing", announced)
		}
	}
}

func TestCodexDockerArgsMountOnlyCodexAuthAndScratch(t *testing.T) {
	args := codexDockerArgs("n", "img", "/cb", "/h", "/w", "gpt-6-luna", "xhigh", "kind", 1000, 1000)
	joined := strings.Join(args, " ")
	var mounts []string
	for i, a := range args {
		if a == "-v" {
			mounts = append(mounts, args[i+1])
		}
	}
	if len(mounts) != 3 || mounts[0] != "/cb:/opt/codex:ro" {
		t.Fatalf("mounts %v", mounts)
	}
	for _, w := range []string{"--network kind", "--cap-drop ALL", "-m gpt-6-luna", "model_reasoning_effort=xhigh", "SDOBENCH_REPORT=/work/report.json"} {
		if !strings.Contains(joined, w) {
			t.Errorf("args lack %q: %s", w, joined)
		}
	}
	if args[len(args)-1] != "-" {
		t.Errorf("prompt must come from stdin")
	}
}

func TestCodexRBACIsNamespaced(t *testing.T) {
	y := codexRBAC("cx-shop")
	if strings.Contains(y, "ClusterRole") || strings.Contains(y, "rbac.authorization.k8s.io\",") {
		t.Fatalf("rbac must not be cluster-wide or grant rbac kinds:\n%s", y)
	}
	if !strings.Contains(y, "kind: Role\n") || !strings.Contains(y, CodexAccount) {
		t.Fatalf("unexpected rbac:\n%s", y)
	}
}

// The operator streams events, records kubectl mutations and token usage, saves
// the transcript and report, and idles until the window ends.
func TestCodexRunWithFakes(t *testing.T) {
	scratch := t.TempDir()
	auth := filepath.Join(scratch, "auth.json")
	os.WriteFile(auth, []byte(`{}`), 0o600)
	codexDir := filepath.Join(scratch, "bin")
	os.MkdirAll(codexDir, 0o755)
	out := filepath.Join(scratch, "out")

	var kubectlCalls []string
	runner := func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		kubectlCalls = append(kubectlCalls, strings.Join(args, " "))
		if strings.Contains(strings.Join(args, " "), "create token") {
			return []byte("tok\n"), nil
		}
		return []byte("Y2E="), nil
	}
	events := strings.Join([]string{
		`{"type":"thread.started","thread_id":"x"}`,
		`{"type":"item.started","item":{"type":"command_execution","command":"bash -lc 'kubectl get pods'"}}`,
		`{"type":"item.started","item":{"type":"command_execution","command":"bash -lc 'kubectl set env deploy/api A=1'"}}`,
		`{"type":"item.started","item":{"type":"command_execution","command":"bash -lc 'kubectl exec deploy/db -- psql -c \"delete from t\"'"}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"fixed"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":60,"output_tokens":10,"reasoning_output_tokens":4}}`,
	}, "\n") + "\n"
	var dockerArgs []string
	streamer := func(ctx context.Context, stdin io.Reader, o, eo io.Writer, name string, args ...string) error {
		if name != "docker" || args[0] != "run" {
			return nil
		}
		dockerArgs = args
		for i, a := range args {
			if a == "-v" && strings.HasSuffix(args[i+1], ":/work") {
				os.WriteFile(filepath.Join(strings.TrimSuffix(args[i+1], ":/work"), "report.json"), []byte(`{"component":"deploy/api"}`), 0o644)
			}
		}
		b, _ := io.ReadAll(stdin)
		if !strings.Contains(string(b), "cx-test") {
			t.Errorf("prompt via stdin lacks namespace")
		}
		io.WriteString(o, events)
		return nil
	}
	e := env.Env{Namespace: "cx-test"}.WithDefaults().WithRunner(runner).WithStreamer(streamer)
	op := &codexOp{name: "codex", announced: true, CodexDir: codexDir, AuthFile: auth, OutDir: out}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := op.Run(ctx, e); err != nil {
		t.Fatal(err)
	}
	var acts []string
	for _, a := range op.Actions() {
		acts = append(acts, a.Detail)
	}
	all := strings.Join(acts, "\n")
	if ex := op.Execs(); len(ex) != 1 || ex[0].Target != "deployment/db" {
		t.Errorf("exec'd mutations not recorded: %+v", ex)
	}
	for _, w := range []string{"kubectl set env deploy/api A=1", "diagnosis report written", "input_tokens=100", "cached_input_tokens=60", "output_tokens=10"} {
		if !strings.Contains(all, w) {
			t.Errorf("actions lack %q:\n%s", w, all)
		}
	}
	if strings.Contains(all, "kubectl get pods") {
		t.Errorf("read-only command recorded")
	}
	for _, f := range []string{"transcript.jsonl", "report.json", "last_message.txt"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Errorf("missing %s", f)
		}
	}
	if dockerArgs == nil {
		t.Fatal("docker not run")
	}
	if !strings.Contains(strings.Join(kubectlCalls, "\n"), "delete -f - --ignore-not-found") {
		t.Errorf("RBAC not deleted on cleanup: %v", kubectlCalls)
	}
}

// The API server refuses a token shorter than 10 minutes.
func TestCodexTokenDurationAtLeastTenMinutes(t *testing.T) {
	if d := codexTokenDuration(4 * time.Minute); d != "600s" {
		t.Errorf("4m budget: %s", d)
	}
	if d := codexTokenDuration(11 * time.Minute); d != "960s" {
		t.Errorf("11m budget: %s", d)
	}
}

// A codex run stopped before it finished emits no turn.completed; its token
// usage so far is read from the session log codex keeps in its home.
func TestCodexUsageFromSessionLog(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "11", "10")
	os.MkdirAll(dir, 0o755)
	log := strings.Join([]string{
		`{"type":"session_meta","payload":{}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":null}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":50,"output_tokens":7,"reasoning_output_tokens":3}}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300,"cached_input_tokens":200,"output_tokens":20,"reasoning_output_tokens":9}}}}`,
		`{"type":"event_msg","payload":{"type":"token_co`, // cut off by the kill
	}, "\n")
	os.WriteFile(filepath.Join(dir, "rollout-x.jsonl"), []byte(log), 0o644)
	u, ok := sessionUsage(home)
	if !ok || u != (codexUsage{Input: 300, Cached: 200, Output: 20, Reasoning: 9}) {
		t.Fatalf("usage %+v ok=%v", u, ok)
	}
	if _, ok := sessionUsage(t.TempDir()); ok {
		t.Fatal("usage from an empty home")
	}
}

// Running is true while the codex process runs and false once it exited, so
// the run loop does not end the window under a working agent. A codex killed
// at the deadline still reports the usage from its session log.
func TestCodexRunningAndUsageWhenKilled(t *testing.T) {
	scratch := t.TempDir()
	auth := filepath.Join(scratch, "auth.json")
	os.WriteFile(auth, []byte(`{}`), 0o600)
	codexDir := filepath.Join(scratch, "bin")
	os.MkdirAll(codexDir, 0o755)
	runner := func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		return []byte("x"), nil
	}
	op := &codexOp{name: "codex", announced: true, CodexDir: codexDir, AuthFile: auth, OutDir: filepath.Join(scratch, "out")}
	var _ Process = op
	var during bool
	streamer := func(ctx context.Context, stdin io.Reader, o, eo io.Writer, name string, args ...string) error {
		if name != "docker" || args[0] != "run" {
			return nil
		}
		during = op.Running()
		for i, a := range args {
			if a == "-v" && strings.HasSuffix(args[i+1], ":/codex-home") {
				d := filepath.Join(strings.TrimSuffix(args[i+1], ":/codex-home"), "sessions", "2026")
				os.MkdirAll(d, 0o755)
				os.WriteFile(filepath.Join(d, "rollout-y.jsonl"), []byte(`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4242,"cached_input_tokens":0,"output_tokens":17,"reasoning_output_tokens":0}}}}`+"\n"), 0o644)
			}
		}
		io.WriteString(o, `{"type":"item.started","item":{"type":"command_execution","command":"bash -lc 'kubectl get pods'"}}`+"\n")
		<-ctx.Done() // killed at the deadline, no turn.completed
		return ctx.Err()
	}
	e := env.Env{Namespace: "cx-test"}.WithDefaults().WithRunner(runner).WithStreamer(streamer)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := op.Run(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !during {
		t.Error("not running while codex ran")
	}
	if op.Running() {
		t.Error("still running after codex exited")
	}
	var all []string
	for _, a := range op.Actions() {
		all = append(all, a.Detail)
	}
	if s := strings.Join(all, "\n"); !strings.Contains(s, "input_tokens=4242") || !strings.Contains(s, "output_tokens=17") {
		t.Errorf("usage of a killed run lost:\n%s", s)
	}
}
