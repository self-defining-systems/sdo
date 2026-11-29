//go:build integration

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A reinstall over a running install (or a lost workspace volume) removes the
// incident's prepared proposal checkout and the broker ledger, while the
// controller state keeps the incident open. Its closure still commits the
// outcome: the lost checkout is recorded, never a closure that retries until
// it fails. Both repair policies close.
func TestAClosureWhoseWorkspaceWasWipedStillCommitsItsOutcome(t *testing.T) {
	for _, policy := range []string{"commit", "recorded-actions"} {
		t.Run(policy, func(t *testing.T) {
			w := newRepairClosureWorld(t, &recordedRepairer{result: SourceRepair{Deployed: true}}, "committed")
			closure := sessionClosure(w, policy)
			// What the installer's repository seed does to the controller's worktree root.
			root := filepath.Dir(w.native.LedgerRoot)
			for _, dir := range []string{filepath.Join(root, "proposals"), w.native.LedgerRoot} {
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			before := w.head(t)
			receipt, err := w.native.ProcessClosure(ctx, closure)
			if err != nil {
				t.Fatalf("closure after the workspace was wiped: %v", err)
			}
			if receipt.OutcomeCommit == "" || receipt.ProposalCommit != "" {
				t.Fatalf("receipt = %+v, want an outcome and no repair commit", receipt)
			}
			if err := w.native.AcknowledgeClosure(ctx, receipt); err != nil {
				t.Fatal(err)
			}
			if err := w.native.ProcessQueuedReflection(ctx, "incident-1"); err != nil {
				t.Fatalf("queued work after the acknowledgment: %v", err)
			}
			ledger, err := w.native.readLedger("incident-1")
			if err != nil {
				t.Fatal(err)
			}
			if ledger.GetSourceRepair() != sourceNone || ledger.GetSourceDetail() != proposalLostDetail {
				t.Fatalf("source repair %q (%q), want none with the lost checkout named", ledger.GetSourceRepair(), ledger.GetSourceDetail())
			}
			if ledger.GetRequiresReflection() || ledger.GetReflectionSkippedReason() != proposalLostReason {
				t.Fatalf("requires reflection %v, skipped %q; want no closing turn without the checkout", ledger.GetRequiresReflection(), ledger.GetReflectionSkippedReason())
			}
			if w.head(t) == before {
				t.Fatal("no outcome commit reached the accepted repository")
			}
		})
	}
}
