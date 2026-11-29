package journeycheck

import (
	"strings"
	"testing"
	"time"

	"sdo.dev/operator/sdk/traffic"
)

func listingWindow(marked ...int) map[string]traffic.Window {
	o := traffic.ScenarioObservations{Scenario: traffic.Descriptor{ID: "read-existing"}, Qualified: true}
	for _, n := range marked {
		o.Samples = append(o.Samples, traffic.Sample{Outcome: traffic.OutcomeOK, ExistingRecords: traffic.ExistingRecordsExercised, ExistingMarked: n})
	}
	return map[string]traffic.Window{"probe-read": {Scenarios: []traffic.ScenarioObservations{o}}}
}

// Probe data left behind (a delete the application only scheduled) shows up
// as more and more probe-marked records in a list users read, though every
// sample passes: the healthy run is red, because the pile crowds users' own
// records off what they see.
func TestProbeRecordsPilingUpInAUsersListAreRed(t *testing.T) {
	got := Soaked(listingWindow(0, 1, 3, 5, 8))
	if len(got) != 1 || got[0].Status != Red || !strings.Contains(got[0].Detail, "probe-marked") {
		t.Fatalf("%+v", got)
	}
}

// A fixed fixture and the objects of iterations in flight are bounded.
func TestBoundedProbeRecordsInAUsersListAreGreen(t *testing.T) {
	if got := Soaked(listingWindow(1, 2, 1, 3, 1, 2)); len(got) != 1 || got[0].Status != Green {
		t.Fatalf("%+v", got)
	}
}

func TestSoakKeepsPassingScenariosWhenAnotherIsRedOrUnselected(t *testing.T) {
	w := traffic.Workload{
		Name: "probe", Purpose: traffic.PurposeHealthProbe, RatePerSecond: 0.3,
		Scenarios: []traffic.WorkloadScenario{{ID: "ready"}, {ID: "broken"}, {ID: "unchecked"}},
	}.WithDefaults()
	report := Report{Results: []Result{
		{Item: ItemPasses, Subject: "ready", Status: Green},
		{Item: ItemPasses, Subject: "broken", Status: Green},
		{Item: ItemAltered, Subject: "broken", Status: Red},
	}}
	got := SoakWorkloads([]traffic.Workload{w}, report)
	if len(got) != 1 || len(got[0].Scenarios) != 1 || got[0].Scenarios[0].ID != "ready" {
		t.Fatalf("soak scheduled %v, want only the passing scenario", got)
	}
	if got[0].ScenarioArrival("ready") != w.ScenarioArrival("ready") {
		t.Fatalf("scoped soak changed cadence from %s to %s", w.ScenarioArrival("ready"), got[0].ScenarioArrival("ready"))
	}
	if len(w.Scenarios) != 3 {
		t.Fatal("soak changed the original schedule")
	}
}

func TestSoakReportsSlowAndLeakingScenariosIndependently(t *testing.T) {
	workload := traffic.Workload{
		SLO: traffic.SLO{MaxLatency: traffic.Duration(time.Second)},
	}.WithDefaults()
	window := traffic.Window{Workload: workload}
	for id, sample := range map[string]traffic.Sample{
		"fast":  {Outcome: traffic.OutcomeOK, Latency: time.Second},
		"slow":  {Outcome: traffic.OutcomeOK, Latency: 2 * time.Second},
		"leaks": {Outcome: traffic.OutcomeOK, CleanupError: "record is still visible"},
	} {
		window.Scenarios = append(window.Scenarios, traffic.ScenarioObservations{
			Scenario: traffic.Descriptor{ID: id}, Qualified: true, Samples: []traffic.Sample{sample},
		})
	}
	want := map[string]string{"probe/fast": Green, "probe/slow": Red, "probe/leaks": Red}
	got := Soaked(map[string]traffic.Window{"probe": window})
	if len(got) != len(want) {
		t.Fatalf("expected one verdict per scenario: %+v", got)
	}
	for _, verdict := range got {
		if verdict.Status != want[verdict.Subject] {
			t.Errorf("unexpected verdict: %+v", verdict)
		}
	}
}

func TestSoakDoesNotRunAnOverBudgetSchedule(t *testing.T) {
	w := traffic.Workload{Purpose: traffic.PurposeHealthProbe, Scenarios: []traffic.WorkloadScenario{{ID: "ready"}}}
	report := Report{PlannedRate: 4, Cap: 3, Results: []Result{{Item: ItemPasses, Subject: "ready", Status: Green}}}
	if got := SoakWorkloads([]traffic.Workload{w}, report); len(got) != 0 {
		t.Fatalf("an over-budget schedule should not soak: %v", got)
	}
}

func soakWindow(samples map[string][]traffic.Outcome) map[string]traffic.Window {
	window := traffic.Window{Workload: traffic.Workload{}.WithDefaults()}
	for id, outcomes := range samples {
		o := traffic.ScenarioObservations{Scenario: traffic.Descriptor{ID: id}}
		for _, outcome := range outcomes {
			o.Samples = append(o.Samples, traffic.Sample{Outcome: outcome})
			o.Qualified = o.Qualified || outcome == traffic.OutcomeOK
		}
		window.Scenarios = append(window.Scenarios, o)
	}
	return map[string]traffic.Window{"probe": window}
}

// The healthy run may stop early once every scenario is decided: red already,
// or SoakGreens samples in a row with none failed. One undecided scenario
// keeps it running.
func TestSoakSettlesWhenEveryScenarioIsRedOrHasEnoughGreens(t *testing.T) {
	ok, failed := traffic.OutcomeOK, traffic.OutcomeError
	greens := make([]traffic.Outcome, SoakGreens)
	for i := range greens {
		greens[i] = ok
	}
	if !SoakSettled(soakWindow(map[string][]traffic.Outcome{"steady": greens, "flaky": {ok, failed}})) {
		t.Fatal("a red and a long-green scenario are both decided")
	}
	if SoakSettled(soakWindow(map[string][]traffic.Outcome{"steady": greens, "young": greens[:SoakGreens-1]})) {
		t.Fatal("a scenario with too few samples is not decided")
	}
	if SoakSettled(map[string]traffic.Window{}) {
		t.Fatal("an empty run has decided nothing")
	}
}

// A scenario whose workload sets no maxLatency is not judged against the
// default bound in the soak: SDO calibrates its bound from the soak's healthy
// samples instead. A bound the author wrote is still judged.
func TestSoakCalibratesTheLatencyBoundsTheAuthorLeftOut(t *testing.T) {
	workload := traffic.Workload{Name: "probe-call", Purpose: traffic.PurposeHealthProbe, IterationTimeout: traffic.Duration(20 * time.Second),
		Scenarios: []traffic.WorkloadScenario{{ID: "simulate"}, {ID: "bounded", SLO: &traffic.SLO{MaxLatency: traffic.Duration(time.Second)}}}}
	began := time.Date(2026, 11, 28, 5, 0, 0, 0, time.UTC)
	samples := func(latencies ...time.Duration) []traffic.Sample {
		var out []traffic.Sample
		for i, latency := range latencies {
			out = append(out, traffic.Sample{At: began.Add(time.Duration(i+1) * 10 * time.Second), Iteration: uint64(i + 1), Outcome: traffic.OutcomeOK, Latency: latency})
		}
		return out
	}
	soak := NewInstalledSoak(began, 5*time.Minute)
	soak.Observe(map[string]traffic.Window{"probe-call": {Workload: workload, Scenarios: []traffic.ScenarioObservations{
		{Scenario: traffic.Descriptor{ID: "simulate"}, Qualified: true, Samples: samples(1300*time.Millisecond, 2740*time.Millisecond, 1400*time.Millisecond)},
		{Scenario: traffic.Descriptor{ID: "bounded"}, Qualified: true, Samples: samples(400*time.Millisecond, 1200*time.Millisecond)},
	}}})
	record := soak.Judge(began.Add(5 * time.Minute))
	red := record.Red()
	if len(red) != 1 || red[0].Subject != "probe-call/bounded" {
		t.Fatalf("red = %+v, want only the authored bound judged", red)
	}
	bounds := record.LatencyBoundsByScenario()
	if len(bounds) != 1 || bounds["probe-call/simulate"] != 8300*time.Millisecond {
		t.Fatalf("calibrated = %v, want simulate at 3x its slowest 2.74s", bounds)
	}
}

// rateLimitedWindows is a healthy run in which the application refused one
// probe's request with HTTP 429 at its scheduled cadence: the probe then waits
// before it sends to that target again, so every other probe of the target
// records samples it did not send.
func rateLimitedWindows() map[string]traffic.Window {
	began := time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)
	at := func(i int) time.Time { return began.Add(time.Duration(i) * 20 * time.Second) }
	limited := traffic.Sample{Outcome: traffic.OutcomeInvalid, Status: 429, Defect: traffic.DefectRateLimited, Step: "test-hook",
		Request: "POST /api/hooks/7/test", Error: `rate_limited: step "test-hook" was refused with HTTP 429; the probe waits 1m0s`}
	paused := traffic.Sample{Outcome: traffic.OutcomeInvalid, Defect: traffic.DefectRateLimited, Step: "list",
		Request: "GET /api/items", Error: "rate_limited: not sent; the application asked the probe to wait (HTTP 429)"}
	ok := traffic.Sample{Outcome: traffic.OutcomeOK}
	series := func(samples ...traffic.Sample) []traffic.Sample {
		for i := range samples {
			samples[i].At, samples[i].Iteration = at(i), uint64(i+1)
		}
		return samples
	}
	window := traffic.Window{Workload: traffic.Workload{Name: "probe-call", Purpose: traffic.PurposeHealthProbe}.WithDefaults(), Scenarios: []traffic.ScenarioObservations{
		{Scenario: traffic.Descriptor{ID: "hooks"}, Qualified: true, Samples: series(ok, ok, limited, paused, ok, limited)},
		{Scenario: traffic.Descriptor{ID: "items"}, Qualified: true, Samples: series(ok, ok, ok, paused, paused, ok)},
	}}
	return map[string]traffic.Window{"probe-call": window}
}

// A request the application rate-limits at the probes' cadence is red with
// what to do about it, naming the step and request it refused, though a later
// sample of the same scenario was only paused.
func TestHealthyRunNamesTheRequestTheApplicationRateLimited(t *testing.T) {
	got := map[string]Result{}
	for _, r := range Soaked(rateLimitedWindows()) {
		got[r.Subject] = r
	}
	hooks := got["probe-call/hooks"]
	for _, want := range []string{"HTTP 429", "test-hook", "POST /api/hooks/7/test", "rate limit", "--cadence"} {
		if hooks.Status != Red || !strings.Contains(hooks.Detail, want) {
			t.Fatalf("hooks: want red naming %q: %+v", want, hooks)
		}
	}
}

// A probe that only waited out another probe's 429 is red too, but names the
// probe to fix instead of its own unsent request.
func TestHealthyRunBlamesAPausedProbeOnTheRateLimitedOne(t *testing.T) {
	for _, r := range Soaked(rateLimitedWindows()) {
		if r.Subject != "probe-call/items" {
			continue
		}
		if r.Status != Red || !strings.Contains(r.Detail, "hooks") || !strings.Contains(r.Detail, "test-hook") || !strings.Contains(r.Detail, "not sent") {
			t.Fatalf("items: want red blaming hooks/test-hook: %+v", r)
		}
		return
	}
	t.Fatal("no verdict for items")
}

// Failures that only begin after a while at the scheduled cadence and keep
// coming are what a request-rate or quota limit looks like even without a 429:
// the verdict says so.
func TestHealthyRunSaysFailuresThatGrowAtTheCadenceLookLikeALimit(t *testing.T) {
	began := time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)
	var samples []traffic.Sample
	for i := range 10 {
		s := traffic.Sample{At: began.Add(time.Duration(i) * 12 * time.Second), Iteration: uint64(i + 1), Outcome: traffic.OutcomeOK}
		if i >= 6 {
			s = traffic.Sample{At: s.At, Iteration: s.Iteration, Outcome: traffic.OutcomeError, Status: 403, Step: "create", Request: "POST /api/items", Error: "HTTP 403"}
		}
		samples = append(samples, s)
	}
	window := traffic.Window{Workload: traffic.Workload{Name: "probe-call"}.WithDefaults(), Scenarios: []traffic.ScenarioObservations{
		{Scenario: traffic.Descriptor{ID: "items"}, Qualified: true, Samples: samples}}}
	got := Soaked(map[string]traffic.Window{"probe-call": window})
	if len(got) != 1 || got[0].Status != Red || !strings.Contains(got[0].Detail, "limit") {
		t.Fatalf("want a red that names a rate or quota limit: %+v", got)
	}
	// Failures spread over the whole run are not called a limit.
	for i := range samples {
		if i%3 == 0 {
			samples[i].Outcome = traffic.OutcomeError
		} else {
			samples[i].Outcome = traffic.OutcomeOK
		}
	}
	window.Scenarios[0].Samples = samples
	if got := Soaked(map[string]traffic.Window{"probe-call": window}); len(got) != 1 || strings.Contains(got[0].Detail, "limit") {
		t.Fatalf("spread failures are not a limit: %+v", got)
	}
}
