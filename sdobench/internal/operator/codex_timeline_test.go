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

func TestCodexPromptAsksForTheTimeline(t *testing.T) {
	p := codexPrompt(true, "cx-shop", 8*time.Minute)
	for _, w := range []string{"$SDOBENCH_TIMELINE", `"reach"`, "out-of-reach", "in-scope", "detected_at", "mitigated_at", `"causes"`, `"event"`} {
		if !strings.Contains(p, w) {
			t.Errorf("prompt lacks %q:\n%s", w, p)
		}
	}
	args := strings.Join(codexDockerArgs("n", "img", "/c", "/h", "/w", "m", "e", "kind", 1, 1), " ")
	if !strings.Contains(args, "SDOBENCH_TIMELINE=/work/timeline.jsonl") {
		t.Errorf("docker args lack the timeline path: %s", args)
	}
}

// The report and the timeline reach the run's report path while the agent
// still runs, so sdobench can stamp when each statement was made.
func TestCodexCopiesReportAndTimelineLive(t *testing.T) {
	scratch := t.TempDir()
	auth := filepath.Join(scratch, "auth.json")
	os.WriteFile(auth, []byte(`{}`), 0o600)
	codexDir := filepath.Join(scratch, "bin")
	os.MkdirAll(codexDir, 0o755)
	reportDir := t.TempDir()
	report := filepath.Join(reportDir, "report.json")
	runner := func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		return []byte("tok\n"), nil
	}
	var midReport, midTimeline []byte
	streamer := func(ctx context.Context, stdin io.Reader, o, eo io.Writer, name string, args ...string) error {
		if name != "docker" || args[0] != "run" {
			return nil
		}
		for i, a := range args {
			if a == "-v" && strings.HasSuffix(args[i+1], ":/work") {
				w := strings.TrimSuffix(args[i+1], ":/work")
				os.WriteFile(filepath.Join(w, "timeline.jsonl"), []byte(`{"event":"detected"}`+"\n"), 0o644)
				os.WriteFile(filepath.Join(w, "report.json"), []byte(`{"component":"deploy/api"}`), 0o644)
			}
		}
		time.Sleep(2500 * time.Millisecond) // the agent keeps working
		midReport, _ = os.ReadFile(report)
		midTimeline, _ = os.ReadFile(filepath.Join(reportDir, "timeline.jsonl"))
		return nil
	}
	e := env.Env{Namespace: "cx-test", ReportPath: report}.WithDefaults().WithRunner(runner).WithStreamer(streamer)
	op := &codexOp{name: "codex", announced: true, CodexDir: codexDir, AuthFile: auth, OutDir: filepath.Join(scratch, "out")}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := op.Run(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(midReport), "deploy/api") || !strings.Contains(string(midTimeline), "detected") {
		t.Fatalf("not copied while running: report %q timeline %q", midReport, midTimeline)
	}
	if _, err := os.Stat(filepath.Join(scratch, "out", "timeline.jsonl")); err != nil {
		t.Errorf("timeline not kept with the transcript: %v", err)
	}
}
