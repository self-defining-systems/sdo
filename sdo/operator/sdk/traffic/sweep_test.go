package traffic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// leakyRecords is a synthetic application that creates named records and
// lists them oldest first. Every third DELETE answers 500 (a dependency
// restarting), so cleanups fail now and then.
type leakyRecords struct {
	mu      sync.Mutex
	clock   *manualClock
	next    int
	deletes int
	records map[string]leakyRecord
}

type leakyRecord struct {
	name    string
	created time.Time
}

func (a *leakyRecords) Do(r *http.Request) (*http.Response, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodPost && len(parts) == 1:
		body, _ := io.ReadAll(r.Body)
		var created struct{ Name string }
		_ = json.Unmarshal(body, &created)
		a.next++
		id := strconv.Itoa(a.next)
		a.records[id] = leakyRecord{name: created.Name, created: a.clock.Now()}
		return reply(201, fmt.Sprintf(`{"id":"%s"}`, id))
	case r.Method == http.MethodGet && len(parts) == 1:
		type item struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Created string `json:"created_at"`
		}
		var items []item
		for id, record := range a.records {
			items = append(items, item{ID: id, Name: record.name, Created: record.created.Format(time.RFC3339)})
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Created < items[j].Created })
		encoded, _ := json.Marshal(items)
		return reply(200, string(encoded))
	case r.Method == http.MethodGet && len(parts) == 2:
		record, ok := a.records[parts[1]]
		if !ok {
			return reply(404, `{}`)
		}
		return reply(200, fmt.Sprintf(`{"name":"%s"}`, record.name))
	case r.Method == http.MethodDelete && len(parts) == 2:
		a.deletes++
		if a.deletes%3 == 0 {
			return reply(500, `{"error":"dependency unavailable"}`)
		}
		delete(a.records, parts[1])
		return reply(204, ``)
	}
	return reply(400, `{}`)
}

func (a *leakyRecords) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.records)
}

func (a *leakyRecords) has(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, record := range a.records {
		if record.name == name {
			return true
		}
	}
	return false
}

func leakyScenario(sweep bool) Scenario {
	scenario := Scenario{
		ID: "records", Target: Target{Service: "web", Port: 80}, Marker: "sdoprobe", SideEffect: SideEffectWriteWithCleanup,
		Steps: []Step{
			{Name: "create", Endpoint: POST("/records", nil).WithJSON(`{"name":"{name}"}`, Params{"name": Unique("sdoprobe-p-")}).Status(201).SaveJSON("id", "id")},
			{Name: "read", Endpoint: GET("/records/{id}", nil).Status(200)},
		},
		Cleanup: []Step{{Name: "delete", Endpoint: DELETE("/records/{id}", nil).Status(204, 404)}},
	}
	if sweep {
		scenario.Sweep = &Sweep{
			List: GET("/records", nil), Items: "", ID: "id", Name: "name", Created: "created_at", Prefix: "sdoprobe-p-",
			Delete: []Step{{Name: "sweep-delete", Endpoint: DELETE("/records/{"+SweepIDKey+"}", nil).Status(204, 404)}},
		}
	}
	return scenario
}

func leakyEngine(t *testing.T, scenario Scenario, app Doer, clock Clock) *Engine {
	t.Helper()
	workload := Workload{APIVersion: APIVersion, Kind: WorkloadKind, Name: "probe-records", Purpose: PurposeHealthProbe,
		Scenarios: []WorkloadScenario{{ID: scenario.ID}}}
	engine, err := NewEngine(workload, Catalog{scenario}, app, func(Target) string { return "http://web:80" }, clock)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

// Probe data must stay bounded however cleanups fail. Cleanups fail now and
// then and the prober restarts every 20 iterations, losing what it meant to
// retry, so retries alone leave records behind for good; the scenario's sweep
// removes its own stale per-iteration records (bounded, oldest first) after
// every iteration, so the count never grows past a small bound.
func TestASweepKeepsProbeRecordsBoundedWhenCleanupsFail(t *testing.T) {
	run := func(sweep bool) (int, int) {
		clock := &manualClock{now: time.Date(2026, 11, 29, 19, 0, 0, 0, time.UTC)}
		app := &leakyRecords{clock: clock, records: map[string]leakyRecord{}}
		most := 0
		var engine *Engine
		for iteration := uint64(0); iteration < 300; iteration++ {
			if iteration%20 == 0 {
				engine = leakyEngine(t, leakyScenario(sweep), app, clock)
			}
			engine.Iterate(context.Background(), iteration)
			most = max(most, app.count())
			clock.advance(10 * time.Second)
		}
		return most, app.count()
	}
	if _, left := run(false); left < 10 {
		t.Fatalf("the fixture must leak without a sweep (%d left); the test proves nothing otherwise", left)
	}
	most, left := run(true)
	if most > 2*MaxSweepDeletesPerIteration+2 || left > 2*MaxSweepDeletesPerIteration+2 {
		t.Fatalf("with a sweep the probe kept up to %d records (%d at the end); want a small bound", most, left)
	}
}

// A sweep removes only what is surely the scenario's own leftover: a record
// whose name starts with its per-iteration prefix and that is older than any
// iteration in flight (another prober may be running the same scenario), and
// never a value its setup saved (a fixture).
func TestASweepSparesFixturesAndRecordsInFlight(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 11, 29, 19, 0, 0, 0, time.UTC)}
	app := &leakyRecords{clock: clock, records: map[string]leakyRecord{}}
	app.records["90"] = leakyRecord{name: "sdoprobe-p-fixture", created: clock.Now().Add(-time.Hour)}
	app.records["91"] = leakyRecord{name: "user-project", created: clock.Now().Add(-time.Hour)}
	app.records["92"] = leakyRecord{name: "sdoprobe-p-stale", created: clock.Now().Add(-time.Hour)}
	app.records["93"] = leakyRecord{name: "sdoprobe-p-in-flight", created: clock.Now().Add(-time.Second)}
	scenario := leakyScenario(true)
	scenario.Setup = []Step{{Name: "fixture", Endpoint: GET("/records/90", nil).Status(200).SaveJSON("name", "fixture")}}
	engine := leakyEngine(t, scenario, app, clock)
	_, sample := engine.Iterate(context.Background(), 0)
	if app.has("sdoprobe-p-stale") || !app.has("sdoprobe-p-fixture") || !app.has("user-project") || !app.has("sdoprobe-p-in-flight") {
		t.Fatalf("sweep removed the wrong records: %+v (sample %+v)", app.records, sample)
	}
	if sample.SweepStale != 1 || sample.SweepRemoved != 1 {
		t.Fatalf("sweep counts: stale %d removed %d", sample.SweepStale, sample.SweepRemoved)
	}
}
