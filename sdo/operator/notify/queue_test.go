package notify_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"sdo.dev/operator/notify"
)

// afterClock adapts a bubble's time.After to notify.Clock; tests build it
// inside their synctest bubble, where time is virtual.
type afterClock func(time.Duration) <-chan time.Time

func (f afterClock) After(d time.Duration) <-chan time.Time { return f(d) }

type script struct {
	mu       sync.Mutex
	errs     []error // answer per call; nil after the script ends
	calls    []string
	attempts []time.Time
	block    chan struct{}
	now      func() time.Time
}

func (s *script) Name() string { return "script" }

func (s *script) Deliver(ctx context.Context, event notify.Event) error {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, event.ID)
	if s.now != nil {
		s.attempts = append(s.attempts, s.now())
	}
	if len(s.errs) == 0 {
		return nil
	}
	err := s.errs[0]
	s.errs = s.errs[1:]
	return err
}

func (s *script) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func run(t *testing.T, q *notify.Queue) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { q.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

// One notification per event: an ID the queue already took is not sent again.
func TestQueueSendsEachNotificationOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &script{}
		q := notify.NewQueue(afterClock(time.After), notify.Route{Deliverer: s, Policy: notify.Policy{Attempts: 1}})
		stop := run(t, q)
		q.Notify(notify.Event{ID: "a"})
		q.Notify(notify.Event{ID: "a"})
		q.Notify(notify.Event{ID: "b"})
		synctest.Wait()
		stop()
		if got := s.seen(); len(got) != 2 || got[0] != "a" || got[1] != "b" {
			t.Fatalf("deliveries = %v, want [a b]", got)
		}
		if stats := q.Stats()["script"]; stats.Delivered != 2 || stats.Failed != 0 {
			t.Fatalf("stats = %+v", stats)
		}
	})
}

// A transient failure is retried with doubling backoff capped at MaxBackoff;
// the attempts are bounded and the last failure is counted, not raised.
func TestQueueRetriesWithBackoffThenCountsTheFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transient := errors.New("connection refused")
		s := &script{errs: []error{transient, transient, transient, transient}, now: time.Now}
		q := notify.NewQueue(afterClock(time.After), notify.Route{Deliverer: s,
			Policy: notify.Policy{Attempts: 4, InitialBackoff: time.Second, MaxBackoff: 3 * time.Second}})
		stop := run(t, q)
		q.Notify(notify.Event{ID: "a"})
		time.Sleep(time.Minute)
		synctest.Wait()
		stop()
		if len(s.attempts) != 4 {
			t.Fatalf("attempts = %d, want 4", len(s.attempts))
		}
		want := []time.Duration{time.Second, 2 * time.Second, 3 * time.Second}
		for i, gap := range want {
			if got := s.attempts[i+1].Sub(s.attempts[i]); got != gap {
				t.Errorf("backoff %d = %v, want %v", i, got, gap)
			}
		}
		if stats := q.Stats()["script"]; stats.Failed != 1 || stats.Delivered != 0 {
			t.Fatalf("stats = %+v", stats)
		}
	})
}

func TestQueueDoesNotRetryAPermanentFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &script{errs: []error{notify.Permanent(errors.New("401 Unauthorized"))}}
		q := notify.NewQueue(afterClock(time.After), notify.Route{Deliverer: s, Policy: notify.Policy{Attempts: 5, InitialBackoff: time.Second}})
		stop := run(t, q)
		q.Notify(notify.Event{ID: "a"})
		time.Sleep(time.Minute)
		synctest.Wait()
		stop()
		if len(s.seen()) != 1 || q.Stats()["script"].Failed != 1 {
			t.Fatalf("a permanent failure must be tried once and counted: calls=%v stats=%+v", s.seen(), q.Stats())
		}
	})
}

// Notify never blocks the controller: with the deliverer stuck, a full route
// drops new notifications and counts them; a second route is unaffected.
func TestQueueNeverBlocksTheCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stuck := &script{block: make(chan struct{})}
		healthy := &script{}
		q := notify.NewQueue(afterClock(time.After),
			notify.Route{Deliverer: stuck, Policy: notify.Policy{Attempts: 1}},
			notify.Route{Deliverer: namedScript{healthy, "healthy"}, Policy: notify.Policy{Attempts: 1}})
		stop := run(t, q)
		const sent = 400
		for i := range sent {
			q.Notify(notify.Event{ID: time.Duration(i).String()})
			if i%100 == 99 {
				synctest.Wait()
			}
		}
		synctest.Wait()
		dropped, delivered := q.Stats()["script"].Dropped, len(healthy.seen())
		close(stuck.block)
		stop()
		if dropped == 0 || dropped >= sent {
			t.Fatalf("a stuck route must drop the overflow, dropped=%d", dropped)
		}
		if delivered != sent {
			t.Fatalf("the healthy route delivered %d of %d", delivered, sent)
		}
	})
}

type namedScript struct {
	*script
	name string
}

func (n namedScript) Name() string { return n.name }
