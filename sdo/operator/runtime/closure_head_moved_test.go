package runtime

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"sdo.dev/operator/sdk"
)

// frozenReceiptBroker is a frozen-memory broker: its receipts name the
// incident's base, which publishes nothing.
type frozenReceiptBroker struct{ riskBroker }

func (b *frozenReceiptBroker) ProcessClosure(ctx context.Context, closure IncidentClosure) (ClosureReceipt, error) {
	receipt, err := b.riskBroker.ProcessClosure(ctx, closure)
	receipt.BaseCommit = closure.Request.RepositoryBaseCommit
	receipt.OutcomeCommit, receipt.AckToken = closure.Request.RepositoryBaseCommit, "synthetic-ack"
	return receipt, err
}

// headMovedBroker is a frozenReceiptBroker whose accepted branch moved after
// the incident's checkout was prepared, the way a reinstall with a new export
// moves it, and that reads its accepted head.
type headMovedBroker struct {
	frozenReceiptBroker
	head string
}

func (b *headMovedBroker) AcceptedHead(context.Context) (string, error) { return b.head, nil }

// servingOnlyTheHead stands in for the memory host build, which refuses any
// commit but the accepted branch head.
func servingOnlyTheHead(c *Controller, head string) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) {
		if c.CurrentAcceptedCommit() != head {
			return false, errors.New("accepted revision changed before host staging")
		}
		return true, nil
	}
}

// restartWithAcceptedHead replaces the world's controller with one restored
// from its state and launched at a new accepted commit, the way a reinstall
// with a new export restarts the controller.
func (w *lateWorld) restartWithAcceptedHead(broker IncidentBroker, head string) {
	w.t.Helper()
	state, err := w.c.ExportState()
	if err != nil {
		w.t.Fatal(err)
	}
	config := w.c.config
	config.SourceCommit, config.DeployedCommit = head, head
	restarted, err := NewController(config, []sdk.Detector{w.cond, w.late}, staticProvider{}, &recordingDispatcher{}, w.now)
	if err != nil {
		w.t.Fatal(err)
	}
	restarted.now = func() time.Time { return w.now }
	restarted.OnIncidentClosed = w.c.OnIncidentClosed
	if err := restarted.RestoreState(state); err != nil {
		w.t.Fatal(err)
	}
	restarted.broker = broker
	restarted.memoryRefresh = servingOnlyTheHead(restarted, head)
	w.c = restarted
}

func (w *lateWorld) closureBlocks() bool {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	return w.c.closureBlocksNextLocked()
}

// An incident stays open while a reinstall moves the accepted branch to a new
// export and restarts the controller. Its closure is processed against the
// incident's old base, so its receipt names that commit; the closure is still
// acknowledged, the controller keeps serving the accepted head, and the next
// failing user test opens an incident at once. A broker that cannot read its
// head still never sets the controller back to a commit it did not publish.
func TestAClosureAfterTheAcceptedHeadMovedNeverHoldsTheNextIncident(t *testing.T) {
	type variant struct{ restartAt, broker string }
	for _, v := range []variant{{"incident open", "reads head"}, {"incident open", "frozen receipt only"}, {"closure committed", "reads head"}} {
		t.Run(v.restartAt+"/"+v.broker, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const head = "after-reinstall"
				w := newLateWorld(t, false)
				w.c.incidentDetectedAt = w.now.Add(-AlertJoinWindow - time.Second) // past the join window
				w.c.currentIncidentRequest.RepositoryBaseCommit = "before-reinstall"
				w.c.config.SourceCommit = "before-reinstall"
				var broker IncidentBroker = &headMovedBroker{head: head}
				if v.broker == "frozen receipt only" {
					broker = &frozenReceiptBroker{}
				}
				w.c.broker = broker
				first := w.incidentID()
				if v.restartAt == "incident open" {
					w.restartWithAcceptedHead(broker, head)
				} else {
					w.c.memoryRefresh = func(context.Context) (bool, error) { return false, nil }
					w.drive(60, func() bool {
						w.c.mu.Lock()
						defer w.c.mu.Unlock()
						return w.c.closureReceipt != nil
					})
					w.restartWithAcceptedHead(broker, head)
				}
				w.drive(60, func() bool { return len(w.closed) > 0 && !w.closureBlocks() })
				if len(w.closed) == 0 {
					t.Fatalf("the incident %s never closed", first)
				}
				if w.closureBlocks() {
					w.c.mu.Lock()
					defer w.c.mu.Unlock()
					t.Fatalf("the closure of %s still holds the next incident: state %v, accepted commit %q", first, w.c.closureState, w.c.config.SourceCommit)
				}
				if got := w.c.CurrentAcceptedCommit(); got != head {
					t.Fatalf("accepted commit = %q after the closure, want the accepted head %q", got, head)
				}
				w.late.failing.Store(true)
				w.drive(30, func() bool { return w.incidentID() != "" && w.incidentID() != first })
				if id := w.incidentID(); id == "" || id == first {
					t.Fatal("no incident opened on the failing user test after the closure")
				}
			})
		})
	}
}
