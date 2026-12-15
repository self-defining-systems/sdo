package conformance

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// ClusterCase runs an action against a real throwaway namespace.
type ClusterCase struct {
	Action action.Action
	Args   action.Args
	App    action.App
	// Setup creates what the action acts on in namespace e.Namespace.
	Setup func(ctx context.Context, e env.Env) error
	// Observe reads the state the action changes (compared before and after).
	Observe func(ctx context.Context, e env.Env) (string, error)
}

// RunCluster checks rules 1-4 on the cluster. It is skipped unless
// SDOBENCH_CONFORMANCE_NS names a namespace the test may create, use and delete
// (SDOBENCH_KIND_CLUSTER picks the kind cluster, default sdobench).
func RunCluster(t *testing.T, c ClusterCase) {
	ns := os.Getenv("SDOBENCH_CONFORMANCE_NS")
	if ns == "" {
		t.Skip("set SDOBENCH_CONFORMANCE_NS to run cluster conformance")
	}
	ctx := context.Background()
	dir := t.TempDir()
	e := env.Env{KindCluster: os.Getenv("SDOBENCH_KIND_CLUSTER"), Namespace: ns, StateDir: dir}.WithDefaults()
	if _, err := e.Exec(ctx, "kubectl", "--context", e.KubeContext, "create", "namespace", ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.Exec(context.Background(), "kubectl", "--context", e.KubeContext, "delete", "namespace", ns, "--wait=false")
	})
	if err := c.Setup(ctx, e); err != nil {
		t.Fatalf("setup: %v", err)
	}
	call := action.Call{Args: c.Action.Spec().WithDefaults(c.Args), State: filepath.Join(dir, "state.json"), App: c.App}
	observe := func() string {
		s, err := c.Observe(ctx, e)
		if err != nil {
			t.Fatalf("observe: %v", err)
		}
		return s
	}
	before := observe()
	if err := c.Action.Undo(ctx, e, call); err != nil {
		t.Fatalf("rule 1: Undo before Inject: %v", err)
	}
	if err := c.Action.Inject(ctx, e, call); err != nil {
		t.Fatalf("Inject: %v", err)
	}
	injected := observe()
	if on, err := c.Action.Active(ctx, e, call); err != nil || !on {
		t.Fatalf("rule 4: Active after Inject = %v, %v", on, err)
	}
	if err := c.Action.Inject(ctx, e, call); err != nil {
		t.Fatalf("rule 3: second Inject: %v", err)
	}
	if got := observe(); got != injected {
		t.Fatalf("rule 3: second Inject changed more: %s -> %s", injected, got)
	}
	if err := c.Action.Undo(ctx, e, call); err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if on, err := c.Action.Active(ctx, e, call); err != nil || on {
		t.Fatalf("rule 4: Active after Undo = %v, %v", on, err)
	}
	if got := observe(); got != before {
		t.Fatalf("rule 2: Undo did not restore: %s -> %s", before, got)
	}
}
