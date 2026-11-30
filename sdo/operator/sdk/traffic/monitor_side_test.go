package traffic

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// limitedHooks is a synthetic application whose hook create answers 422
// "maximum number of hooks exceeded" once full, and whose hook delete fails
// while failDeletes is set.
type limitedHooks struct {
	mu          sync.Mutex
	full        bool
	failDeletes bool
}

func (a *limitedHooks) Do(r *http.Request) (*http.Response, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/hooks"):
		if a.full {
			return reply(422, `{"error":"Maximum number of project hooks (100) exceeded"}`)
		}
		return reply(201, `{"id":"7"}`)
	case r.Method == http.MethodGet:
		return reply(200, `{"url":"sdoprobe-hook"}`)
	case r.Method == http.MethodDelete:
		if a.failDeletes {
			return reply(500, `{}`)
		}
		return reply(204, ``)
	}
	return reply(400, `{}`)
}

func limitedHooksScenario() Scenario {
	return Scenario{
		ID: "webhooks", Target: Target{Service: "web", Port: 80}, Marker: "sdoprobe", SideEffect: SideEffectWriteWithCleanup,
		Steps: []Step{
			{Name: "create", Endpoint: POST("/fixture/hooks", nil).WithJSON(`{"url":"sdoprobe-hook"}`, nil).Status(201).SaveJSON("id", "hook")},
			{Name: "read", Endpoint: GET("/fixture/hooks/{hook}", nil).Status(200)},
		},
		Cleanup: []Step{{Name: "delete", Endpoint: DELETE("/fixture/hooks/{hook}", nil).Status(204, 404)}},
	}
}

// A limit the probe's own leftovers filled is the monitor's failure, not the
// application's: once the probe has failed cleanups on record, a journey
// step's 4xx that names a limit is an invalid sample (DefectProbeLimit), so it
// neither fails the user test nor holds an incident open. Without such a
// record the same answer stays an application failure: a limit set too low
// hurts users too.
func TestALimitTheProbesLeftoversFilledIsMonitorSide(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 11, 29, 21, 0, 0, 0, time.UTC)}
	fresh := &limitedHooks{full: true}
	_, sample := hookedLimitEngine(t, fresh, clock).Iterate(context.Background(), 0)
	if sample.Outcome != OutcomeError || sample.Defect != "" {
		t.Fatalf("a limit with no probe leftovers on record must stay an application failure: %+v", sample)
	}

	app := &limitedHooks{failDeletes: true}
	engine := hookedLimitEngine(t, app, clock)
	if _, sample := engine.Iterate(context.Background(), 0); sample.CleanupPending != 1 {
		t.Fatalf("setup: the failed cleanup must be kept: %+v", sample)
	}
	app.mu.Lock()
	app.full = true
	app.mu.Unlock()
	clock.advance(time.Second)
	_, sample = engine.Iterate(context.Background(), 1)
	if sample.Outcome != OutcomeInvalid || sample.Defect != DefectProbeLimit || sample.Step != "create" {
		t.Fatalf("a limit the probe's leftovers filled must be monitor-side: %+v", sample)
	}
	verdict := Evaluate("webhooks", SLO{Window: 5, MinSamples: 1, MaxErrorRate: 0.1, MaxAge: Duration(time.Hour)}, []Sample{sample}, clock.Now())
	if !verdict.Healthy {
		t.Fatalf("a monitor-side sample must not fail the user test: %+v", verdict)
	}
}

// A setup step the application refuses with a 4xx (the probe's own fixture or
// credential) is the monitor's failure; a 5xx or no answer stays the
// application's.
func TestARefusedSetupIsMonitorSideAndABrokenOneIsNot(t *testing.T) {
	for _, c := range []struct {
		status int
		want   Outcome
		defect string
	}{{403, OutcomeInvalid, DefectProbeSetup}, {503, OutcomeError, ""}} {
		status := c.status
		app := doerFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
		})
		scenario := Scenario{
			ID: "fixture-read", Target: Target{Service: "web", Port: 80}, Marker: "sdoprobe", SideEffect: SideEffectRead,
			Setup: []Step{{Name: "fixture", Endpoint: POST("/fixtures", nil).WithJSON(`{"name":"sdoprobe-fx"}`, nil).Status(201)}},
			Steps: []Step{{Name: "read", Endpoint: GET("/fixtures/sdoprobe-fx", nil).Status(200)}},
		}
		workload := Workload{APIVersion: APIVersion, Kind: WorkloadKind, Name: "probe-fixture", Purpose: PurposeHealthProbe, Scenarios: []WorkloadScenario{{ID: scenario.ID}}}
		engine, err := NewEngine(workload, Catalog{scenario}, app, func(Target) string { return "http://web:80" }, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, sample := engine.Iterate(context.Background(), 0)
		if sample.Outcome != c.want || sample.Defect != c.defect {
			t.Fatalf("setup answered %d: outcome %s defect %q, want %s %q", status, sample.Outcome, sample.Defect, c.want, c.defect)
		}
	}
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func hookedLimitEngine(t *testing.T, app Doer, clock Clock) *Engine {
	t.Helper()
	workload := Workload{APIVersion: APIVersion, Kind: WorkloadKind, Name: "probe-webhooks", Purpose: PurposeHealthProbe,
		Scenarios: []WorkloadScenario{{ID: "webhooks"}}}
	engine, err := NewEngine(workload, Catalog{limitedHooksScenario()}, app, func(Target) string { return "http://web:80" }, clock)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}
