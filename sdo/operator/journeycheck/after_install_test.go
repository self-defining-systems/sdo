package journeycheck

import (
	"strings"
	"testing"
	"time"

	"sdo.dev/operator/sdk/traffic"
)

func soakSample(at time.Time, iteration uint64, outcome traffic.Outcome) traffic.Sample {
	return traffic.Sample{At: at, Iteration: iteration, Outcome: outcome}
}

// The controller's prober windows are bounded and slide; the installed soak
// keeps every sample since it began, once, and judges them all at the end
// with the same judgement as the in-session healthy run.
func TestInstalledSoakJudgesEverySampleSinceItBeganOnce(t *testing.T) {
	began := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	soak := NewInstalledSoak(began, 5*time.Minute)
	workload := traffic.Workload{Name: "probe-call", Purpose: traffic.PurposeHealthProbe}.WithDefaults()
	window := func(samples ...traffic.Sample) map[string]traffic.Window {
		return map[string]traffic.Window{"probe-call": {Workload: workload, Scenarios: []traffic.ScenarioObservations{
			{Scenario: traffic.Descriptor{ID: "sign-in"}, Qualified: true, Samples: samples},
		}}}
	}
	before := soakSample(began.Add(-time.Second), 1, traffic.OutcomeError)
	flake := soakSample(began.Add(time.Minute), 2, traffic.OutcomeError)
	soak.Observe(window(before, flake))
	// The failed sample slid out of the window; the soak still has it.
	soak.Observe(window(soakSample(began.Add(2*time.Minute), 3, traffic.OutcomeOK), soakSample(began.Add(3*time.Minute), 4, traffic.OutcomeOK)))
	soak.Observe(window(flake, soakSample(began.Add(2*time.Minute), 3, traffic.OutcomeOK)))
	if soak.Due(began.Add(4 * time.Minute)) {
		t.Fatal("due before its duration")
	}
	record := soak.Judge(began.Add(5 * time.Minute))
	red := record.Red()
	if len(red) != 1 || red[0].Subject != "probe-call/sign-in" || !strings.Contains(red[0].Detail, "1 of 3 samples failed") {
		t.Fatalf("want one red counting the in-soak samples once: %+v", record)
	}
	message := SoakFollowUp(record)
	if !strings.Contains(message, "probe-call/sign-in") || !strings.Contains(message, "one line") || len(message) > 2600 {
		t.Fatalf("follow-up message:\n%s", message)
	}
}

func TestGreenInstalledSoakSendsNoFollowUp(t *testing.T) {
	began := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	soak := NewInstalledSoak(began, time.Minute)
	soak.Observe(map[string]traffic.Window{"probe-call": {Workload: traffic.Workload{Purpose: traffic.PurposeHealthProbe}.WithDefaults(),
		Scenarios: []traffic.ScenarioObservations{{Scenario: traffic.Descriptor{ID: "home"}, Qualified: true,
			Samples: []traffic.Sample{soakSample(began.Add(time.Second), 7, traffic.OutcomeOK)}}}}})
	record := soak.Judge(began.Add(time.Minute))
	if len(record.Red()) != 0 || SoakFollowUp(record) != "" || len(record.Results) != 1 {
		t.Fatalf("%+v", record)
	}
}

// Only health-probe workloads soak: link probes are not user journeys.
func TestInstalledSoakIgnoresOtherWorkloads(t *testing.T) {
	began := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	soak := NewInstalledSoak(began, time.Minute)
	soak.Observe(map[string]traffic.Window{"link": {Workload: traffic.Workload{Purpose: traffic.PurposeLinkProbe},
		Scenarios: []traffic.ScenarioObservations{{Scenario: traffic.Descriptor{ID: "a-b"},
			Samples: []traffic.Sample{soakSample(began.Add(time.Second), 1, traffic.OutcomeError)}}}}})
	if record := soak.Judge(began.Add(time.Minute)); len(record.Results) != 0 {
		t.Fatalf("%+v", record)
	}
}

// Many red lines are bounded; the count of the rest is named.
func TestSoakFollowUpIsBounded(t *testing.T) {
	record := SoakRecord{Duration: traffic.Duration(5 * time.Minute)}
	for i := 0; i < 200; i++ {
		record.Results = append(record.Results, Result{ItemSoak, "probe/s" + strings.Repeat("x", i%7) + string(rune('a'+i%26)), Red, strings.Repeat("failed ", 20)})
	}
	message := SoakFollowUp(record)
	if len(message) > 2600 || !strings.Contains(message, "more red") {
		t.Fatalf("%d bytes:\n%s", len(message), message)
	}
}

// The follow-up names every red scenario in one re-check command: each
// journeys call pays the build, the memory check and the probe users' setup
// again, while the scenarios of one call are judged at once.
func TestSoakFollowUpRechecksEveryRedScenarioInOneRun(t *testing.T) {
	record := SoakRecord{Duration: traffic.Duration(5 * time.Minute), Results: []Result{
		{Item: ItemSoak, Subject: "probe-call/sign-in", Status: Red, Detail: "1 of 3 samples failed"},
		{Item: ItemAltered, Subject: "issues", Status: Red, Detail: "checks nothing"},
		{Item: ItemSoak, Subject: "probe-read/issues", Status: Red, Detail: "never qualified"},
		{Item: ItemSoak, Subject: "probe-call/groups", Status: Green},
	}}
	message := SoakFollowUp(record)
	if !strings.Contains(message, "`onboarding journeys --only issues,sign-in --alter`") || !strings.Contains(message, "one run") {
		t.Fatalf("follow-up message:\n%s", message)
	}
}

func identityPending(at time.Time, iteration uint64) traffic.Sample {
	return traffic.Sample{At: at, Iteration: iteration, Outcome: traffic.OutcomeInvalid, Step: "probe-users",
		Error: "probe user sdoprobe-a: identity pending: procedure probe-user is provisioning the user", IdentityWait: time.Minute}
}

// A sample that could not run because SDO was still provisioning its probe
// user says nothing about the probe or the application: the soak's window
// starts once the scenario's identity is ready, and such samples are never red.
// A real failure in the same soak stays red.
func TestInstalledSoakStartsOnceProbeUsersAreProvisionedAndNeverCountsTheWait(t *testing.T) {
	began := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	soak := NewInstalledSoak(began, 5*time.Minute)
	workload := traffic.Workload{Name: "probe-call", Purpose: traffic.PurposeHealthProbe}.WithDefaults()
	var waiting, broken []traffic.Sample
	for i := range 8 {
		at := began.Add(time.Duration(i) * 20 * time.Second)
		waiting = append(waiting, identityPending(at, uint64(i)))
		broken = append(broken, soakSample(at, uint64(100+i), traffic.OutcomeError))
	}
	ready := waiting[len(waiting)-1].At
	for i := range 10 {
		waiting = append(waiting, soakSample(ready.Add(time.Duration(i+1)*30*time.Second), uint64(50+i), traffic.OutcomeOK))
	}
	soak.Observe(map[string]traffic.Window{"probe-call": {Workload: workload, Scenarios: []traffic.ScenarioObservations{
		{Scenario: traffic.Descriptor{ID: "browse"}, Qualified: true, Samples: waiting},
		{Scenario: traffic.Descriptor{ID: "tokens"}, Samples: broken},
	}}})
	if want := ready.Add(5 * time.Minute); !soak.Until().Equal(want) || soak.Due(began.Add(5*time.Minute)) {
		t.Fatalf("until %s, want the window to start once the probe user was ready (%s)", soak.Until(), want)
	}
	record := soak.Judge(soak.Until())
	red := record.Red()
	if len(red) != 1 || red[0].Subject != "probe-call/tokens" {
		t.Fatalf("want only the real failure red: %+v", record.Results)
	}
	for _, r := range record.Results {
		if r.Subject == "probe-call/browse" && (r.Status != Green || !strings.Contains(r.Detail, "10 samples")) {
			t.Fatalf("the provisioning wait counted against the probe: %+v", r)
		}
	}
}

// Provisioning that outlasts the bound ends the soak anyway; a scenario that
// never ran is reported skipped, SDO's to finish, never red.
func TestInstalledSoakReportsAScenarioStillWaitingForItsProbeUserAsSkipped(t *testing.T) {
	began := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	soak := NewInstalledSoak(began, 5*time.Minute)
	var samples []traffic.Sample
	for i := range 60 {
		samples = append(samples, identityPending(began.Add(time.Duration(i)*30*time.Second), uint64(i)))
	}
	soak.Observe(map[string]traffic.Window{"probe-call": {Workload: traffic.Workload{Purpose: traffic.PurposeHealthProbe}.WithDefaults(),
		Scenarios: []traffic.ScenarioObservations{{Scenario: traffic.Descriptor{ID: "browse"}, Samples: samples, IdentityWait: time.Minute}}}})
	if bound := began.Add(5*time.Minute + soakIdentityWait); !soak.Until().Equal(bound) {
		t.Fatalf("until %s, want the bound %s", soak.Until(), bound)
	}
	record := soak.Judge(soak.Until())
	if len(record.Red()) != 0 || len(record.Results) != 1 || record.Results[0].Status != Skipped || !strings.Contains(record.Results[0].Detail, "provisioning") {
		t.Fatalf("%+v", record.Results)
	}
}
