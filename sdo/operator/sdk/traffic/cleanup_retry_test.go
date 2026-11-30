package traffic

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// hookedRecords is a synthetic application where a probe creates a record
// and a hook on it, and cleanup deletes both. While failing is set, every
// DELETE of a hook answers 500 (a dependency is down); records delete fine.
type hookedRecords struct {
	mu          sync.Mutex
	next        int
	records     map[string]bool
	hooks       map[string]bool
	failHooks   bool
	failRecords bool
	deletes     []string
}

func newHookedRecords() *hookedRecords {
	return &hookedRecords{records: map[string]bool{}, hooks: map[string]bool{}}
}

func (a *hookedRecords) Do(r *http.Request) (*http.Response, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodPost && len(parts) == 1:
		a.next++
		id := strconv.Itoa(a.next)
		a.records[id] = true
		return reply(201, fmt.Sprintf(`{"id":"%s"}`, id))
	case r.Method == http.MethodPost && len(parts) == 3:
		a.hooks[parts[1]] = true
		return reply(201, `{"hook":"sdoprobe-hook"}`)
	case r.Method == http.MethodGet && len(parts) == 2:
		if !a.records[parts[1]] {
			return reply(404, `{}`)
		}
		return reply(200, `{"name":"sdoprobe-record"}`)
	case r.Method == http.MethodDelete && len(parts) == 3:
		a.deletes = append(a.deletes, r.URL.Path)
		if a.failHooks {
			return reply(500, `{"error":"dependency unavailable"}`)
		}
		delete(a.hooks, parts[1])
		return reply(204, ``)
	case r.Method == http.MethodDelete && len(parts) == 2:
		a.deletes = append(a.deletes, r.URL.Path)
		if a.failRecords {
			return reply(500, `{"error":"dependency unavailable"}`)
		}
		delete(a.records, parts[1])
		return reply(204, ``)
	}
	return reply(400, `{}`)
}

func (a *hookedRecords) set(hooks bool, records bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failHooks, a.failRecords = hooks, records
}

func (a *hookedRecords) left() (int, int, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.records), len(a.hooks), append([]string(nil), a.deletes...)
}

func hookedScenario() Scenario {
	return Scenario{
		ID: "hooks", Target: Target{Service: "web", Port: 80}, Marker: "sdoprobe", SideEffect: SideEffectWriteWithCleanup,
		Steps: []Step{
			{Name: "create", Endpoint: POST("/records", nil).WithJSON(`{"name":"sdoprobe-record"}`, nil).Status(201).SaveJSON("id", "id")},
			{Name: "hook", Endpoint: POST("/records/{id}/hooks", nil).WithJSON(`{"url":"sdoprobe-hook"}`, nil).Status(201)},
		},
		Cleanup: []Step{
			{Name: "delete-hook", Endpoint: DELETE("/records/{id}/hooks", nil).Status(204, 404)},
			{Name: "delete-record", Endpoint: DELETE("/records/{id}", nil).Status(204, 404)},
		},
	}
}

func hookedEngine(t *testing.T, app Doer, clock Clock) *Engine {
	t.Helper()
	workload := Workload{APIVersion: APIVersion, Kind: WorkloadKind, Name: "probe-hooks", Purpose: PurposeHealthProbe,
		Scenarios: []WorkloadScenario{{ID: "hooks"}}}
	engine, err := NewEngine(workload, Catalog{hookedScenario()}, app, func(Target) string { return "http://web:80" }, clock)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

// A cleanup step that fails while the application is faulted (a 500 from a
// restarting dependency) is not the end of that cleanup: the later
// independent steps still run in the same iteration, and the failed rest is
// retried, with the values the iteration saved, by later iterations once its
// backoff has passed, so the fault's leftovers are removed after it clears.
// Without the retry every fault that hits a DELETE leaves one record behind
// forever, until the application's per-parent limits fail the probe itself.
func TestFailedCleanupIsRetriedLaterAndLaterStepsStillRun(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 11, 29, 19, 0, 0, 0, time.UTC)}
	app := newHookedRecords()
	engine := hookedEngine(t, app, clock)

	app.set(true, false)
	_, sample := engine.Iterate(context.Background(), 0)
	if sample.Outcome != OutcomeOK || !strings.HasPrefix(sample.CleanupError, "delete-hook") {
		t.Fatalf("the failed hook delete must be reported, the sample must pass: %+v", sample)
	}
	if sample.CleanupPending != 1 {
		t.Fatalf("the failed cleanup must be kept for a retry: pending %d", sample.CleanupPending)
	}
	if records, _, _ := app.left(); records != 0 {
		t.Fatalf("the record delete after the failed hook delete must still run: %d records left", records)
	}

	app.set(false, false)
	clock.advance(time.Second)
	_, sample = engine.Iterate(context.Background(), 1)
	if _, _, deletes := app.left(); countOf(deletes, "/records/1/hooks") != 1 || sample.CleanupPending != 1 {
		t.Fatalf("a retry before its backoff passed: deletes %v pending %d", deletes, sample.CleanupPending)
	}

	clock.advance(CleanupRetryBackoff)
	_, sample = engine.Iterate(context.Background(), 2)
	records, hooks, deletes := app.left()
	if records != 0 || hooks != 0 || sample.CleanupPending != 0 {
		t.Fatalf("the retry must finish the cleanup once the fault cleared: records %d hooks %d pending %d deletes %v", records, hooks, sample.CleanupPending, deletes)
	}
	if countOf(deletes, "/records/1/hooks") != 2 {
		t.Fatalf("the hook of iteration 0's record must be deleted again by the retry (the saved id): %v", deletes)
	}
}

// A long outage cannot pile up unbounded retries: the kept cleanups are
// capped (the oldest is dropped and counted), and one iteration retries at
// most a few of them, so the probe's own traffic stays bounded.
func TestCleanupRetriesAreBounded(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 11, 29, 19, 0, 0, 0, time.UTC)}
	app := newHookedRecords()
	engine := hookedEngine(t, app, clock)
	app.set(true, true)
	var sample Sample
	for iteration := uint64(0); iteration < MaxPendingCleanups+10; iteration++ {
		clock.advance(CleanupRetryMaxBackoff)
		_, _, before := app.left()
		_, sample = engine.Iterate(context.Background(), iteration)
		_, _, after := app.left()
		// Its own two cleanup steps plus at most MaxCleanupRetriesPerIteration
		// retries of two steps each.
		if sent := len(after) - len(before); sent > 2+2*MaxCleanupRetriesPerIteration {
			t.Fatalf("iteration %d sent %d cleanup requests", iteration, sent)
		}
	}
	if sample.CleanupPending != MaxPendingCleanups || sample.CleanupDropped != 10 {
		t.Fatalf("pending %d (cap %d), dropped %d (want 10)", sample.CleanupPending, MaxPendingCleanups, sample.CleanupDropped)
	}
}

func countOf(paths []string, path string) int {
	n := 0
	for _, sent := range paths {
		if sent == path {
			n++
		}
	}
	return n
}
