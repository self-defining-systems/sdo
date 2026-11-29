package journeycheck

import (
	"context"
	"errors"
	"time"

	"sdo.dev/operator/sdk/traffic"
)

// Options is the input of the generated journey-check program.
type Options struct {
	Namespace string
	SeedPath  string
	Only      []string
	Alter     bool
	// Soak runs passing scenarios for this long; 0 skips it.
	Soak time.Duration
	// Cadence runs every scheduled scenario on its schedule for CadenceRun
	// instead of the one-shot checks: what the installed soak sees first,
	// such as the application's rate limits.
	Cadence bool
	// Plan reads the schedule only: no cluster, nothing sent.
	Plan            bool
	Once            bool
	Verbose         bool
	DetectionTarget time.Duration
}

// CadenceRun is how long a cadence run lasts: twice the per-minute window
// rate limiters use, so a probe schedule that exceeds a per-minute limit is
// refused within it.
const CadenceRun = 2 * time.Minute

// CadenceWorkloads is every health-probe workload with scenarios, as the
// installed controller schedules them; none when the schedule exceeds its
// budget, which the budget item reports red.
func CadenceWorkloads(workloads []traffic.Workload, report Report) []traffic.Workload {
	if report.PlannedRate > report.Cap {
		return nil
	}
	var out []traffic.Workload
	for _, w := range workloads {
		if w.Purpose == traffic.PurposeHealthProbe && len(w.Scenarios) > 0 {
			out = append(out, w)
		}
	}
	return out
}

// ProvisionUsers waits until every probe user the catalog declares is
// provisioned, or failed, or maxIdentityWait passed.
func ProvisionUsers(ctx context.Context, catalog traffic.Catalog, users traffic.Passwords, wait func(context.Context, time.Duration) error) {
	pending := map[string]bool{}
	for _, scenario := range catalog {
		for _, user := range scenario.Users {
			pending[user.Name] = true
		}
	}
	for waited := time.Duration(0); len(pending) > 0 && waited < maxIdentityWait; waited += identityPoll {
		for user := range pending {
			var provisioning *traffic.IdentityPendingError
			if _, err := users.Password(ctx, user); !errors.As(err, &provisioning) {
				delete(pending, user)
			}
		}
		if len(pending) > 0 && wait(ctx, identityPoll) != nil {
			return
		}
	}
}
