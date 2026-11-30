package journeycheck

import (
	"strings"
	"testing"

	"sdo.dev/operator/memory/appmap"
	"sdo.dev/operator/sdk/traffic"
)

// coverageFixture is a synthetic goal of two journeys on a store that holds
// users' data, each probed by one passing scenario.
func coverageFixture() ([]appmap.GivenJourney, appmap.Map, Report) {
	given := []appmap.GivenJourney{{ID: "browse", What: "browse items"}, {ID: "status", What: "service status"}}
	m := appmap.Map{
		Components: []appmap.Component{{Name: "web"}, {Name: "db", HoldsData: true}},
		Operations: []appmap.Operation{
			{ID: "list-items", Journey: "browse", Path: []string{"web", "db"}},
			{ID: "ping", Journey: "status", Path: []string{"web"}},
		},
		Probes: []appmap.Probe{
			{Scenario: "s-items", Kind: appmap.KindCall, Operations: []string{"list-items"}},
			{Scenario: "s-ping", Kind: appmap.KindCall, Operations: []string{"ping"}},
		},
	}
	r := Report{Cap: 3,
		Results: []Result{{ItemPasses, "s-items", Green, ""}, {ItemPasses, "s-ping", Green, ""}},
		Schedules: []Schedule{
			{Scenario: "s-items", Workloads: []string{"probe-call"}, Requests: 2, Cost: 0.05, Every: 30, Typical: 20, Worst: 40},
			{Scenario: "s-ping", Workloads: []string{"probe-call"}, Requests: 1, Cost: 0.03, Every: 30, Typical: 20, Worst: 40},
		},
		Coverage: []traffic.ScenarioCoverage{{Scenario: "s-items"}, {Scenario: "s-ping"}},
	}
	return given, m, r
}

// A journey on a store of users' data whose probes read only their own
// fixtures is a coverage gap that makes the run red; a journey whose path
// holds no data is not asked to read users' records.
func TestAJourneyWhoseProbesReadOnlyFixturesIsACoverageGap(t *testing.T) {
	given, m, r := coverageFixture()
	r.AddChecklist(given, m)
	browse, status := r.Journeys[0], r.Journeys[1]
	if browse.Status != JourneyCoverageGap || len(browse.Gaps) != 1 || !strings.HasPrefix(browse.Gaps[0], GapRealData) || !strings.Contains(browse.Gaps[0], "SampleSaved") {
		t.Fatalf("browse = %+v, want a real-data gap naming how to read a sampled record", browse)
	}
	if status.Status != JourneyPassed || len(status.Gaps) != 0 {
		t.Fatalf("status touches no store: %+v", status)
	}
	if !r.Red() || !strings.Contains(r.Text(), "coverage-gap browse") {
		t.Fatalf("a coverage gap makes the run red and is listed:\n%s", r.Text())
	}
}

// Reading one sampled user record closes the gap; a recorded reason, or a map
// that records users keep no records, turns it into a note.
func TestARealRecordReadOrARecordedReasonClosesTheRealDataGap(t *testing.T) {
	given, m, r := coverageFixture()
	r.Coverage[0].UsersRecordReads = []string{"detail"}
	r.AddChecklist(given, m)
	if j := r.Journeys[0]; j.Status != JourneyPassed || len(j.Gaps) != 0 {
		t.Fatalf("a sampled user-record read covers the journey: %+v", j)
	}

	given, m, r = coverageFixture()
	m.Reasons = []appmap.Reason{{Item: GapRealData, Subject: "browse", Reason: "items are private to each user"}}
	r.AddChecklist(given, m)
	if j := r.Journeys[0]; j.Status != JourneyPassed || len(j.Gaps) != 0 || !strings.Contains(j.Detail, "items are private to each user") {
		t.Fatalf("a recorded reason is a note: %+v", j)
	}

	given, m, r = coverageFixture()
	m.NoUserRecords = "a stateless converter"
	r.AddChecklist(given, m)
	if j := r.Journeys[0]; j.Status != JourneyPassed {
		t.Fatalf("no_user_records excuses the journey: %+v", j)
	}
}

// A plan run (nothing sent) still reports the gap: it is read from the
// declared steps, so it costs no probe time.
func TestAPlanReportsEveryScenarioCoverage(t *testing.T) {
	catalog := traffic.Catalog{{ID: "s-items", Target: traffic.Target{Service: "web", Port: 80}, Steps: []traffic.Step{{Name: "list", Endpoint: traffic.GET("/items", nil).Contains("items")}}}}
	r := Run(t.Context(), Config{Catalog: catalog, Plan: true})
	if len(r.Coverage) != 1 || r.Coverage[0].Scenario != "s-items" {
		t.Fatalf("coverage = %+v", r.Coverage)
	}
}

// contentFixture is one journey whose write probe sends a generated short name
// and reads it back at once.
func contentFixture() ([]appmap.GivenJourney, appmap.Map, Report) {
	given := []appmap.GivenJourney{{ID: "notes", What: "write notes"}}
	m := appmap.Map{
		Components: []appmap.Component{{Name: "web"}},
		Operations: []appmap.Operation{{ID: "create-note", Journey: "notes", Writes: true, Path: []string{"web"}}},
		Probes:     []appmap.Probe{{Scenario: "s-note", Kind: appmap.KindWriteRead, Operations: []string{"create-note"}}},
	}
	r := Report{Cap: 3,
		Results:   []Result{{ItemPasses, "s-note", Green, ""}},
		Schedules: []Schedule{{Scenario: "s-note", Workloads: []string{"probe-write"}, Requests: 3, Cost: 0.1, Every: 30, Typical: 20, Worst: 40}},
		Coverage:  []traffic.ScenarioCoverage{{Scenario: "s-note", GeneratedWrites: []string{"create"}}},
	}
	return given, m, r
}

// A journey that writes generated values but never text the size and shape
// users write, or never reads its write again later, has those coverage gaps;
// Text and Later close them.
func TestAWriteJourneyWithoutUserTextOrALaterReadIsACoverageGap(t *testing.T) {
	given, m, r := contentFixture()
	r.AddChecklist(given, m)
	j := r.Journeys[0]
	if j.Status != JourneyCoverageGap || len(j.Gaps) != 2 || !strings.HasPrefix(j.Gaps[0], GapUserContent) || !strings.Contains(j.Gaps[0], "traffic.Text") ||
		!strings.HasPrefix(j.Gaps[1], GapDelayedRead) || !strings.Contains(j.Gaps[1], "traffic.Later") {
		t.Fatalf("notes = %+v", j)
	}
	given, m, r = contentFixture()
	r.Coverage[0].TextWrites, r.Coverage[0].LaterReads = []string{"create"}, []string{"read-later"}
	r.AddChecklist(given, m)
	if j := r.Journeys[0]; j.Status != JourneyPassed {
		t.Fatalf("Text and Later cover the journey: %+v", j)
	}
	given, m, r = contentFixture()
	r.Coverage[0].GeneratedWrites = nil
	r.AddChecklist(given, m)
	if j := r.Journeys[0]; j.Status != JourneyPassed {
		t.Fatalf("a journey that writes nothing generated has no content gap: %+v", j)
	}
}

// The map must list the identities real clients use, or say why it has none,
// and each listed identity needs a read-only credential-health check unless
// the map says why it cannot have one: an application-level coverage gap.
func TestRealClientIdentitiesNeedACredentialHealthCheck(t *testing.T) {
	given, m, r := coverageFixture()
	m.NoUserRecords = "synthetic"
	r.AddChecklist(given, m)
	if len(r.Gaps) != 1 || !strings.HasPrefix(r.Gaps[0], GapRealIdentities) || !r.Red() || !strings.Contains(r.Text(), "coverage-gap "+GapRealIdentities) {
		t.Fatalf("an undeclared set of client identities is a gap: %v\n%s", r.Gaps, r.Text())
	}
	m.ClientIdentities = []appmap.ClientIdentity{{Name: "build-bot", Kind: "api-token", Evidence: "config"}, {Name: "sync", Kind: "account", Evidence: "observed", Unchecked: "no read shows it"}}
	r.AddChecklist(given, m)
	if len(r.Gaps) != 1 || !strings.Contains(r.Gaps[0], "build-bot") || !strings.Contains(r.Gaps[0], "ChecksIdentity") || strings.Contains(r.Gaps[0], "sync") {
		t.Fatalf("an unchecked identity without a reason is a gap: %v", r.Gaps)
	}
	r.Coverage[1].IdentityChecks = []string{"build-bot"}
	r.AddChecklist(given, m)
	if len(r.Gaps) != 0 || r.Red() {
		t.Fatalf("every identity checked or excused: %v", r.Gaps)
	}
	m.ClientIdentities, m.NoClientIdentities = nil, "no client uses its own account"
	r.AddChecklist(given, m)
	if len(r.Gaps) != 0 {
		t.Fatalf("a recorded reason closes the declaration gap: %v", r.Gaps)
	}
}
