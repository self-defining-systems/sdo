//go:build integration

package worker_registry

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/internal/testutil"
)

func writeBindFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// acceptedCheckout is what the controller hands a standby pod: a checkout of
// an accepted commit.
func acceptedCheckout(t *testing.T) (checkout, base string) {
	t.Helper()
	accepted := t.TempDir()
	testutil.InitGit(t, accepted)
	writeBindFile(t, accepted, "registry/registry.go", "a\nb\nc\n")
	writeBindFile(t, accepted, "main.go", "m\n")
	testutil.Git(t, accepted, "add", "-A")
	testutil.Git(t, accepted, "commit", "-qm", "base")
	base = strings.TrimSpace(testutil.Git(t, accepted, "rev-parse", "HEAD"))
	checkout = filepath.Join(t.TempDir(), "checkout")
	testutil.Git(t, accepted, "clone", "-q", accepted, checkout)
	return checkout, base
}

// A real leftover edit made before the bind is neither hidden nor discarded.
func TestBindingAStandbyKeepsScratchEdits(t *testing.T) {
	ctx := context.Background()
	checkout, base := acceptedCheckout(t)
	writeBindFile(t, checkout, "main.go", "edited\n")
	if err := bindCheckout(ctx, checkout, &contracts.ProposalWorkspace{BaseCommit: base}); err != nil {
		t.Fatal(err)
	}
	if status := strings.TrimSpace(testutil.Git(t, checkout, "status", "--porcelain")); status != "M main.go" {
		t.Fatalf("status = %q; want only main.go modified", status)
	}
}

// A checkout that is not at the task's checkout commit is refused, not rewritten.
func TestBindingAStandbyRefusesAWrongCommit(t *testing.T) {
	checkout, base := acceptedCheckout(t)
	other := strings.Repeat("0", len(base))
	for _, workspace := range []*contracts.ProposalWorkspace{{BaseCommit: other}, {}, {BaseCommit: base, CheckoutCommit: other}} {
		if err := bindCheckout(context.Background(), checkout, workspace); err == nil {
			t.Fatalf("bind of a checkout at %s to %v must fail", base, workspace)
		}
	}
}

// An isolated incident checkout (playbooks off, findings hidden) is its own parentless commit, not the accepted
// commit: the standby binds the commit the task names for it, and refuses the accepted commit alone.
func TestBindingAStandbyAcceptsTheIsolatedCheckoutItsTaskNames(t *testing.T) {
	ctx := context.Background()
	_, base := acceptedCheckout(t)
	isolated := t.TempDir()
	testutil.InitGit(t, isolated)
	writeBindFile(t, isolated, "main.go", "m\n")
	testutil.Git(t, isolated, "add", "-A")
	testutil.Git(t, isolated, "commit", "-qm", "isolated")
	own := strings.TrimSpace(testutil.Git(t, isolated, "rev-parse", "HEAD"))
	if err := bindCheckout(ctx, isolated, &contracts.ProposalWorkspace{BaseCommit: base, CheckoutCommit: own}); err != nil {
		t.Fatal(err)
	}
	if err := bindCheckout(ctx, isolated, &contracts.ProposalWorkspace{BaseCommit: base}); err == nil {
		t.Fatal("an isolated checkout must not bind to the accepted commit alone")
	}
}
