package notify

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Clock is the part of an injected clock the queue's backoff needs.
type Clock interface {
	After(time.Duration) <-chan time.Time
}

const (
	// queueDepth bounds the notifications waiting on one route; a full route
	// drops (and counts) a new one instead of blocking the controller.
	queueDepth = 256
	// seenCap bounds the remembered notification IDs used to send each once.
	seenCap = 4096
)

// Stats counts one route's deliveries.
type Stats struct {
	Delivered, Failed, Dropped uint64
}

type route struct {
	Route
	pending                    chan Event
	delivered, failed, dropped atomic.Uint64
}

// Queue fans notifications out to routes. It sends each notification ID once
// per process; Notify never blocks, and each route delivers on its own
// goroutine once Run starts.
type Queue struct {
	clock  Clock
	routes []*route
	mu     sync.Mutex
	seen   map[string]bool
	order  []string
}

// NewQueue returns a queue over routes. Notifications sent before Run wait in
// each route's bounded buffer.
func NewQueue(clock Clock, routes ...Route) *Queue {
	q := &Queue{clock: clock, seen: map[string]bool{}}
	for _, r := range routes {
		if r.Policy.Attempts < 1 {
			r.Policy.Attempts = 1
		}
		q.routes = append(q.routes, &route{Route: r, pending: make(chan Event, queueDepth)})
	}
	return q
}

// Notify enqueues the notification on every route unless its ID was already
// sent. A full route drops it and counts the drop.
func (q *Queue) Notify(event Event) {
	if !q.first(event.ID) {
		return
	}
	for _, r := range q.routes {
		select {
		case r.pending <- event:
		default:
			r.dropped.Add(1)
			slog.Warn("incident_notification_dropped", "route", r.Deliverer.Name(), "notification_id", event.ID,
				"incident_id", event.IncidentID, "kind", string(event.Kind), "dropped", r.dropped.Load())
		}
	}
}

func (q *Queue) first(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if id == "" {
		return true
	}
	if q.seen[id] {
		return false
	}
	q.seen[id] = true
	q.order = append(q.order, id)
	if len(q.order) > seenCap {
		delete(q.seen, q.order[0])
		q.order = q.order[1:]
	}
	return true
}

// Run delivers until ctx ends. It returns once every route stopped.
func (q *Queue) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, r := range q.routes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.drain(ctx, r)
		}()
	}
	wg.Wait()
}

// Stats returns each route's counters by deliverer name.
func (q *Queue) Stats() map[string]Stats {
	out := map[string]Stats{}
	for _, r := range q.routes {
		out[r.Deliverer.Name()] = Stats{Delivered: r.delivered.Load(), Failed: r.failed.Load(), Dropped: r.dropped.Load()}
	}
	return out
}

func (q *Queue) drain(ctx context.Context, r *route) {
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-r.pending:
			q.deliver(ctx, r, event)
		}
	}
}

func (q *Queue) deliver(ctx context.Context, r *route, event Event) {
	backoff := r.Policy.InitialBackoff
	var err error
	for attempt := 1; attempt <= r.Policy.Attempts; attempt++ {
		err = q.attempt(ctx, r, event)
		if err == nil {
			r.delivered.Add(1)
			slog.Info("incident_notification_delivered", "route", r.Deliverer.Name(), "notification_id", event.ID,
				"incident_id", event.IncidentID, "kind", string(event.Kind), "attempt", attempt)
			return
		}
		if IsPermanent(err) || attempt == r.Policy.Attempts || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-q.clock.After(backoff):
		}
		backoff = min(2*backoff, r.Policy.MaxBackoff)
	}
	r.failed.Add(1)
	slog.Warn("incident_notification_failed", "route", r.Deliverer.Name(), "notification_id", event.ID,
		"incident_id", event.IncidentID, "kind", string(event.Kind), "error", err.Error(), "failed", r.failed.Load())
}

func (q *Queue) attempt(ctx context.Context, r *route, event Event) error {
	if r.Policy.Timeout <= 0 {
		return r.Deliverer.Deliver(ctx, event)
	}
	attemptCtx, cancel := context.WithTimeout(ctx, r.Policy.Timeout)
	defer cancel()
	return r.Deliverer.Deliver(attemptCtx, event)
}
