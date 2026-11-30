package runtime

import (
	"slices"
	"strings"
	"testing"
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
)

// repairedWorld is a two-cause incident: the stage's learned restart of api
// repairs one cause (the request stall clears 3 s after the write), and the
// store's condition, a second cause no playbook covers, keeps failing. The
// store calls api, so its alert depends on the written component and the
// writes' reach alone cannot tell that it is beyond them.
func repairedWorld(t *testing.T, blind bool, policy string) (*Controller, *settlingWorld, string) {
	t.Helper()
	c, world, store, _ := beyondWorld(t, settlingCase{healAfter: 3 * time.Second, blind: blind}, policy)
	c.gitRead = storeMap("{from: store, to: api}", true)
	return c, world, joinStore(t, c, world, store)
}

// Once the stage's writes settled and its playbook's own diagnosis no longer
// matches, an alert still failing has another cause: the agent starts within
// the stability window, not at the stage's bound, and is told which part the
// stage repaired.
func TestARepairedPlaybookHandsOffTheRestPromptly(t *testing.T) {
	c, world, key := repairedWorld(t, false, settings.AfterPlaybookAgent)
	bound := autoReport(c).GetRecoveryDeadline().AsTime()
	start := world.clock.Now()
	for range 30 {
		if autoReport(c).GetHandoffSelected() {
			break
		}
		stepSeconds(t, c, world, 1)
	}
	report := autoReport(c)
	if !report.GetHandoffSelected() {
		t.Fatalf("no handoff by %s (bound %s)", world.clock.Now().Sub(start), bound.Sub(start))
	}
	if elapsed := world.clock.Now().Sub(start); elapsed > 15*time.Second {
		t.Fatalf("handed off after %s, want within the settle and a stability window", elapsed)
	}
	if got := report.GetRecoveryWait().GetExitReason(); got != contracts.RecoveryWait_EXIT_REASON_REPAIRED {
		t.Fatalf("exit reason = %s", got)
	}
	if !slices.Contains(report.GetHandoffKeys(), key) {
		t.Fatalf("handoff keys %q lack the failing store alert", report.GetHandoffKeys())
	}
	attempt := report.GetMitigations()[0]
	if attempt.GetPostApplyDiagnose().GetVerdict().GetResult() != contracts.Verdict_RESULT_NO_MATCH ||
		report.GetHandoffState().GetPostApplyDiagnose() != contracts.HandoffState_POST_APPLY_DIAGNOSE_NO_MATCH {
		t.Fatalf("post-apply diagnose = %v, handoff state %v", attempt.GetPostApplyDiagnose(), report.GetHandoffState())
	}
	lines := strings.Join(stageReportLines(c.currentIncidentRequest.PriorStages), "\n")
	if !strings.Contains(lines, "playbook api-request-stall") || !strings.Contains(lines, "repaired its cause") {
		t.Fatalf("stage lines do not say what the stage repaired:\n%s", lines)
	}
	if stageHandedOffAfterApply(c.currentIncidentRequest.PriorStages) {
		t.Fatal("a playbook that repaired its own cause counts a failure")
	}
}

// While the playbook's own diagnosis still matches, recovery may just be
// slow: the stage keeps its whole bound. after_playbook wait keeps its bound
// whatever the diagnosis says.
func TestAPlaybookStillMatchingKeepsTheBound(t *testing.T) {
	for name, tc := range map[string]struct {
		blind  bool
		policy string
	}{
		"its diagnosis still matches": {blind: true, policy: settings.AfterPlaybookAgent},
		"after_playbook wait":         {policy: settings.AfterPlaybookWait},
	} {
		t.Run(name, func(t *testing.T) {
			c, world, _ := repairedWorld(t, tc.blind, tc.policy)
			bound := autoReport(c).GetRecoveryDeadline().AsTime()
			for world.clock.Now().Before(bound.Add(-time.Second)) {
				stepSeconds(t, c, world, 1)
			}
			if autoReport(c).GetHandoffSelected() {
				t.Fatalf("the agent started at %s, bound %s", world.clock.Now(), bound)
			}
		})
	}
}
