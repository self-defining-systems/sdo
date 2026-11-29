package runtime

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/sdk"
)

// refusingBroker refuses every closure, the way a broker refuses one whose
// state a reinstall removed.
type refusingBroker struct {
	riskBroker
	attempts atomic.Int32
}

func (b *refusingBroker) ProcessClosure(context.Context, IncidentClosure) (ClosureReceipt, error) {
	b.attempts.Add(1)
	return ClosureReceipt{}, errors.New("synthetic broker refusal")
}

// A closure the broker keeps refusing never stops detection: a user test that
// starts failing while the closure waits for its next retry opens the next
// incident at once, and the refused closure is archived as failed with its
// evidence, as an exhausted one would be.
func TestAUserTestOpensTheNextIncidentWhileAClosureRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newLateWorld(t, false)
		w.c.incidentDetectedAt = w.now.Add(-AlertJoinWindow - time.Second) // past the join window
		// Far more attempts than the test runs, so only the new incident can end the retries.
		w.c.config.ClosureRetry = ClosureRetryPolicy{MaxAttempts: 1000, InitialBackoff: 5 * time.Second, MaxBackoff: time.Minute}
		broker := &refusingBroker{}
		w.c.broker = broker
		first := w.incidentID()
		w.drive(30, func() bool { return broker.attempts.Load() > 0 })
		if broker.attempts.Load() == 0 {
			t.Fatal("the first incident's closure never reached the broker")
		}
		w.late.failing.Store(true)
		w.drive(30, func() bool { return w.incidentID() != "" && w.incidentID() != first })
		if id := w.incidentID(); id == "" || id == first {
			t.Fatalf("no incident opened on the failing user test while the closure retried (%d attempts)", broker.attempts.Load())
		}
		if got := w.openingKeys(); !slices.Equal(got, findingKeys([]sdk.Finding{w.late.finding()})) {
			t.Fatalf("next incident opening keys = %v", got)
		}
		w.c.mu.Lock()
		defer w.c.mu.Unlock()
		archived := slices.ContainsFunc(w.c.failedClosures, func(record *contracts.FailedIncidentClosure) bool {
			return record.GetFailure().GetIncidentId() == first && record.GetFailure().GetPermanent()
		})
		if !archived {
			t.Fatalf("the refused closure of %s was not archived as failed: %v", first, w.c.failedClosures)
		}
	})
}
