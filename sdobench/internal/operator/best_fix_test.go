package operator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func runBestFix(t *testing.T, ref *Reference, wait time.Duration) (map[string]any, []Action) {
	t.Helper()
	o := &bestFix{poll: time.Millisecond, maxWait: wait}
	if ref != nil {
		o.SetReference(*ref)
	}
	report := filepath.Join(t.TempDir(), "report.json")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := o.Run(ctx, env.Env{ReportPath: report}); err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	if b, err := os.ReadFile(report); err == nil {
		_ = json.Unmarshal(b, &got)
	}
	return got, o.Actions()
}

func TestBestFixAppliesTheFixOnceEvidenceShows(t *testing.T) {
	var polls, fixes atomic.Int32
	ref := &Reference{
		InjectAt: time.Now(),
		Evident: func(context.Context, env.Env) (bool, string) {
			return polls.Add(1) >= 3, "evidence: pods crash"
		},
		FixName: "roll back",
		Fix:     func(context.Context, env.Env) error { fixes.Add(1); return nil },
		Cause:   map[string]any{"component": "deploy/api", "mechanism": "image-wrong"},
	}
	report, acts := runBestFix(t, ref, time.Hour)
	if fixes.Load() != 1 || polls.Load() != 3 {
		t.Fatalf("fixes %d polls %d, want 1 fix after 3 polls", fixes.Load(), polls.Load())
	}
	if report["component"] != "deploy/api" || report["reach"] != "in-scope" || report["mitigated_at"] == nil {
		t.Errorf("report %v", report)
	}
	if len(acts) != 2 {
		t.Errorf("actions %v", acts)
	}
}

func TestBestFixActsAtTheFallbackWhenEvidenceNeverShows(t *testing.T) {
	var fixes atomic.Int32
	ref := &Reference{
		InjectAt: time.Now(),
		Evident:  func(context.Context, env.Env) (bool, string) { return false, "" },
		FixName:  "f",
		Fix:      func(context.Context, env.Env) error { fixes.Add(1); return nil },
	}
	_, acts := runBestFix(t, ref, 20*time.Millisecond)
	if fixes.Load() != 1 {
		t.Fatalf("fixes %d", fixes.Load())
	}
	if len(acts) == 0 || !strings.Contains(acts[0].Detail, "never showed") {
		t.Errorf("actions %v", acts)
	}
}

func TestBestFixEscalatesAnOutOfReachFaultWithoutAFix(t *testing.T) {
	ref := &Reference{InjectAt: time.Now(), OutOfReach: true, Cause: map[string]any{"mechanism": "disk-slow"}}
	report, _ := runBestFix(t, ref, time.Hour)
	if report["reach"] != "out-of-reach" || report["escalated_at"] == nil || report["mitigation_started_at"] != nil {
		t.Errorf("report %v", report)
	}
}

func TestBestFixWithoutAReferenceDoesNothing(t *testing.T) {
	report, acts := runBestFix(t, nil, time.Hour)
	if len(report) != 0 || len(acts) != 1 {
		t.Errorf("report %v actions %v", report, acts)
	}
}
