package journeycheck

import (
	"context"
	"testing"
	"time"

	"sdo.dev/operator/sdk/traffic"
)

type slowUsers struct{ calls map[string]int }

func (u *slowUsers) Password(_ context.Context, user string) (string, error) {
	u.calls[user]++
	if u.calls[user] < 3 {
		return "", &traffic.IdentityPendingError{Reason: "provisioning", Wait: time.Minute}
	}
	return "secret", nil
}

// A cadence run times the probes' schedule, so it first waits for every probe
// user its scenarios declare: samples that waited for provisioning would
// shorten the run that is meant to reach the application's rate limits.
func TestCadenceRunWaitsForEveryProbeUserFirst(t *testing.T) {
	catalog := traffic.Catalog{
		{ID: "a", Users: []traffic.ProbeUser{{Name: "owner"}}},
		{ID: "b", Users: []traffic.ProbeUser{{Name: "owner"}, {Name: "reader"}}},
	}
	users := &slowUsers{calls: map[string]int{}}
	waits := 0
	wait := func(context.Context, time.Duration) error { waits++; return nil }
	ProvisionUsers(context.Background(), catalog, users, wait)
	if users.calls["owner"] != 3 || users.calls["reader"] != 3 {
		t.Fatalf("calls = %v, want each user asked until ready", users.calls)
	}
	if waits == 0 {
		t.Fatal("never waited between attempts")
	}
}

func TestCadenceRunsEveryHealthProbeWorkloadUnlessOverBudget(t *testing.T) {
	probe := traffic.Workload{Name: "probe", Purpose: traffic.PurposeHealthProbe, Scenarios: []traffic.WorkloadScenario{{ID: "a"}}}
	empty := traffic.Workload{Name: "empty", Purpose: traffic.PurposeHealthProbe}
	if got := CadenceWorkloads([]traffic.Workload{probe, empty}, Report{PlannedRate: 1, Cap: 4}); len(got) != 1 || got[0].Name != "probe" {
		t.Fatalf("got %v", got)
	}
	if got := CadenceWorkloads([]traffic.Workload{probe}, Report{PlannedRate: 5, Cap: 4}); len(got) != 0 {
		t.Fatalf("an over-budget schedule runs: %v", got)
	}
}
