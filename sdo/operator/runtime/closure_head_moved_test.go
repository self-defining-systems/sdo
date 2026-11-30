package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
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
	headMu sync.Mutex
	head   string
}

func (b *headMovedBroker) AcceptedHead(context.Context) (string, error) {
	b.headMu.Lock()
	defer b.headMu.Unlock()
	return b.head, nil
}

func (b *headMovedBroker) moveHead(head string) {
	b.headMu.Lock()
	defer b.headMu.Unlock()
	b.head = head
}

// servingOnlyTheHead stands in for the memory host build, which refuses any
// commit but the accepted branch head.
func servingOnlyTheHead(c *Controller, head func() string) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) {
		if c.CurrentAcceptedCommit() != head() {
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
	restarted.memoryRefresh = servingOnlyTheHead(restarted, func() string { return head })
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
// The "closure committed" restart is a restart-consistency guard: the
// restored controller is launched at the head, so it acknowledges the
// committed closure whatever the receipt names.
func TestAClosureAfterTheAcceptedHeadMovedNeverHoldsTheNextIncident(t *testing.T) {
	type variant struct{ restartAt, broker string }
	for _, v := range []variant{{"incident open", "reads head"}, {"incident open", "frozen receipt only"}, {"closure committed (restart guard)", "reads head"}} {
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

// reflectingBroker is a headMovedBroker with one earlier incident's reflection
// queued: processing it publishes a new accepted head, once released.
type reflectingBroker struct {
	headMovedBroker
	release   chan struct{}
	published atomic.Bool
	mu        sync.Mutex
	queued    []string
}

func (b *reflectingBroker) QueuedReflections() ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.queued...), nil
}

func (b *reflectingBroker) ProcessQueuedReflection(_ context.Context, id string) error {
	<-b.release
	b.moveHead("reflection-published")
	b.mu.Lock()
	b.queued = nil
	b.mu.Unlock()
	b.published.Store(true)
	return nil
}

func (b *reflectingBroker) AbandonQueuedReflection(context.Context, string, string) error { return nil }
func (b *reflectingBroker) QueuedReflectionRolloutPending(string) (bool, error)           { return false, nil }
func (b *reflectingBroker) QueuedReflectionServingCommit(context.Context, string) (string, error) {
	return "", nil
}

// An earlier incident's queued reflection publishes a new accepted head after
// this incident's closure committed and before its acknowledgment ran (the
// memory host was still building). The acknowledgment activates memory at the
// head it reads then, so the closure is acknowledged and the next failing
// user test opens an incident.
func TestAReflectionPublishedBeforeTheAcknowledgmentNeverHoldsTheNextIncident(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newLateWorld(t, false)
		w.c.incidentDetectedAt = w.now.Add(-AlertJoinWindow - time.Second) // past the join window
		w.c.currentIncidentRequest.RepositoryBaseCommit = "accepted"
		w.c.config.SourceCommit = "accepted"
		broker := &reflectingBroker{release: make(chan struct{}), queued: []string{"earlier"}}
		broker.head = "accepted"
		w.c.broker = broker
		w.c.reflections.rescan = true
		building := true
		serve := servingOnlyTheHead(w.c, func() string { head, _ := broker.AcceptedHead(context.Background()); return head })
		w.c.memoryRefresh = func(ctx context.Context) (bool, error) {
			if building {
				return false, nil
			}
			return serve(ctx)
		}
		first := w.incidentID()
		w.drive(60, func() bool {
			w.c.mu.Lock()
			defer w.c.mu.Unlock()
			return w.c.closureReceipt != nil
		})
		close(broker.release)
		w.drive(30, func() bool { return broker.published.Load() })
		if !broker.published.Load() {
			t.Fatal("the queued reflection never published")
		}
		building = false
		w.drive(60, func() bool { return len(w.closed) > 0 && !w.closureBlocks() })
		if w.closureBlocks() {
			w.c.mu.Lock()
			defer w.c.mu.Unlock()
			t.Fatalf("the closure of %s still holds the next incident: state %v, accepted commit %q", first, w.c.closureState, w.c.config.SourceCommit)
		}
		w.late.failing.Store(true)
		w.drive(30, func() bool { return w.incidentID() != "" && w.incidentID() != first })
		if id := w.incidentID(); id == "" || id == first {
			t.Fatal("no incident opened on the failing user test after the closure")
		}
	})
}
