package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/memory"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
	"sdo.dev/operator/sdk/requestmetrics"
)

// routeFix is a learned playbook for one symptom: it links the findings that
// name it as a playbook hint and does nothing else.
type routeFix struct{ id string }

func (p routeFix) Spec() program.ProgramSpec { return program.ProgramSpec{ID: p.id} }
func (p routeFix) Diagnose(context.Context, program.ReadView, program.Bindings) (program.Verdict, error) {
	return program.Verdict{Result: program.Match}, nil
}
func (p routeFix) Mitigate(context.Context, program.ReadView, program.Bindings) (program.Plan, error) {
	return program.Plan{}, nil
}

// routeErrors is the real-traffic alert of the fault's own route, naming the
// learned playbook.
func routeErrors(t *testing.T, playbook string) sdk.Finding {
	t.Helper()
	finding := sdk.Finding{DetectorID: memory.RequestMetricsDetectorID, RuleID: requestmetrics.RuleErrors, Status: sdk.FindingActive,
		Severity: sdk.SeverityWarning, Summary: "operation commit-file: 9 of 20 requests failed", Evidence: "synthetic",
		PrimaryResource: sdk.ObjectRef{APIVersion: "v1", Kind: "Service", Namespace: "demo", Name: "web"}, Playbooks: []string{playbook}}
	finding.Fingerprint = FindingFingerprint(finding)
	return finding
}

// churnController is an incident that opened on routine churn, whose automatic stage
// is checking recovery with the learned playbook loaded. Each automatic pass attempt
// shows as one count of the health check that guards it.
func churnController(t *testing.T, now time.Time) (*Controller, *atomic.Int32) {
	t.Helper()
	c, _ := alertSetController(t, now, &switchedProbe{id: memory.TrafficDetectorPrefix + "opening", scenario: "ssh"})
	c.config.RequestMetricsOpens = true
	c.responderDone = true
	c.dispatchState = contracts.DispatchState_DISPATCH_STATE_COMPLETED
	c.currentIncidentResult = &IncidentResult{ResolutionPath: "deterministic"}
	c.currentIncidentRequest.PriorStages = []*contracts.StageReport{{
		Stage: "deterministic", RecoveryDeadline: contractTimestamp(now.Add(time.Minute)),
		Mitigations: []*contracts.StageMitigation{{ApplyReceipt: &contracts.PlanApplication{Applied: true}}},
	}}
	c.codePath = &CodePath{Selection: CodePathSelection{ResponseStages: []string{"deterministic", "agent"}}}
	registry, err := program.NewRegistry([]program.Diagnoser{routeFix{id: "route-fix"}}, []program.Mitigator{routeFix{id: "route-fix"}})
	if err != nil {
		t.Fatal(err)
	}
	c.responderLoop = &ResponderLoop{Programs: registry}
	passes := new(atomic.Int32)
	c.CheckHealth = func(context.Context) error {
		passes.Add(1)
		return errors.New("synthetic: stop after counting the pass")
	}
	return c, passes
}

// The fault's own symptom joins the alert set after a churn alert opened the
// incident. The learned playbook for it is evaluated when it joins.
func TestJoinedAlertIsEvaluatedAgainstLearnedPlaybooks(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	c, passes := churnController(t, now)
	c.admitActivation(context.Background(), routeErrors(t, "route-fix"), now, sdk.DetectorSpec{})
	c.resumePendingLearnedPass(t.Context())
	c.Wait()
	if len(c.currentIncidentRequest.JoinedKeys) != 1 {
		t.Fatalf("the symptom did not join the alert set: %v", c.currentIncidentRequest.JoinedKeys)
	}
	if passes.Load() != 1 {
		t.Fatalf("automatic passes = %d, want one for the joined symptom", passes.Load())
	}
}

// A pass that found nothing to do settles the stage; a symptom that joins
// later is new evidence, so the stage looks again.
func TestNewJoinedSymptomReopensAfterAnEarlierPass(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	c, passes := churnController(t, now)
	c.midStage.passes = 1
	c.admitActivation(context.Background(), routeErrors(t, "route-fix"), now, sdk.DetectorSpec{})
	c.resumePendingLearnedPass(t.Context())
	c.Wait()
	if passes.Load() != 1 {
		t.Fatalf("automatic passes = %d, want one: a settled stage ignored a new symptom", passes.Load())
	}
}

// A playbook's restart makes the opening workload alert re-fire after the
// stage first saw it clear, and the verification grace runs out while the
// alerts are already clear and only the stability window is still counting.
// A fresh session follows a return before Recovered; Recovered is holding,
// so the incident must close success instead.
func TestIncidentDoesNotRestartItsSessionWhileTheStabilityWindowRuns(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	condition := &switchedProbe{id: memory.KubernetesConditionDetectorIDs()[0], scenario: "not-ready"}
	c, closed := alertSetController(t, now, condition)
	opening := sdk.Finding{DetectorID: condition.id, RuleID: "workload-container-not-ready", Status: sdk.FindingActive, Severity: sdk.SeverityCritical,
		Summary: "web not ready", Evidence: "synthetic", PrimaryResource: sdk.ObjectRef{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "demo", Name: "web"}}
	opening.Fingerprint = FindingFingerprint(opening)
	c.currentIncidentRequest.Findings, c.currentIncidentRequest.OpeningKeys = []sdk.Finding{opening}, findingKeys([]sdk.Finding{opening})
	c.incidentFindingKeys = findingKeys([]sdk.Finding{opening})
	c.config.ClosureStabilityWindow = 20 * time.Second
	c.config.VerificationTimeout = 5 * time.Second
	for range 40 {
		if err := c.Step(ctx, now, nil); err != nil {
			t.Fatal(err)
		}
		if c.currentIncidentRequest != nil && c.currentIncidentRequest.SessionGeneration != 0 {
			t.Fatalf("restarted the session at %s with clear alerts and a running stability window (completed %s)", now, c.responderCompletedAt)
		}
		now = now.Add(time.Second)
	}
	if closed.Result == nil || closed.Result.Status != IncidentCompleted {
		t.Fatalf("the incident did not close after the window: %+v", closed.Result)
	}
}

// A symptom that joins while the first response pipeline is running is not
// lost: one pass evaluates it when the pipeline ends.
func TestSymptomJoiningDuringThePipelineIsEvaluatedAfterIt(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	c, passes := churnController(t, now)
	c.currentIncidentRequest.PriorStages = nil
	c.responderDone = false
	c.dispatchState = contracts.DispatchState_DISPATCH_STATE_RUNNING
	c.responseStagesRunning = true
	c.admitActivation(context.Background(), routeErrors(t, "route-fix"), now, sdk.DetectorSpec{})
	c.resumePendingLearnedPass(t.Context())
	c.Wait()
	if passes.Load() != 0 {
		t.Fatalf("a pass ran while the pipeline was still running: %d", passes.Load())
	}
	c.mu.Lock()
	c.responseStagesRunning = false
	c.responderDone = true
	c.dispatchState = contracts.DispatchState_DISPATCH_STATE_COMPLETED
	c.currentIncidentRequest.PriorStages = []*contracts.StageReport{{Stage: "deterministic",
		RecoveryWait: &contracts.RecoveryWait{ExitReason: contracts.RecoveryWait_EXIT_REASON_NOTHING_APPLIED}}}
	report := deterministicStageReport(c.currentIncidentRequest.PriorStages)
	c.automaticRecoveryLocked(now, report, false, recoveryCheck{}, nil)
	if report.GetHandoffSelected() {
		c.mu.Unlock()
		t.Fatal("handoff selected while the pipeline's joined symptom still needed evaluation")
	}
	c.mu.Unlock()
	c.resumePendingLearnedPass(t.Context())
	c.Wait()
	if passes.Load() != 1 {
		t.Fatalf("automatic passes = %d, want one after the pipeline ended", passes.Load())
	}
}

// A symptom that joins while a pass is running queues one more pass, and the
// running pass finding nothing does not settle the stage over it.
func TestSymptomJoiningDuringAPassQueuesOneMorePass(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	c, _ := churnController(t, now)
	c.midStage.running = true
	c.admitActivation(context.Background(), routeErrors(t, "route-fix"), now, sdk.DetectorSpec{})
	if !c.midStage.dirty {
		t.Fatal("the joined symptom queued no pass behind the running one")
	}
}

func TestHandoffWaitsForRunningPassAndPreservesItsReport(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	c, _ := churnController(t, now)
	c.CheckHealth = nil
	c.currentIncidentRequest.ResponseDeadline = now.Add(time.Hour)
	c.tuneMidStage = func(stage *DeterministicResponseStage) {
		// Model a pass that produced no additional mitigation. The previous
		// apply receipt must remain even when only that pass can report it.
		stage.NewLoop = func(IncidentRequest) *ResponderLoop { return nil }
		c.mu.Lock()
		defer c.mu.Unlock()
		report := deterministicStageReport(c.currentIncidentRequest.PriorStages)
		c.automaticRecoveryLocked(c.automaticDeadlineLocked(report).Add(time.Second), report, false, recoveryCheck{}, nil)
		if report.GetHandoffSelected() {
			t.Error("handoff selected while an automatic pass was running")
		}
	}
	c.admitActivation(t.Context(), routeErrors(t, "route-fix"), now, sdk.DetectorSpec{})
	c.resumePendingLearnedPass(t.Context())
	c.Wait()
	c.mu.Lock()
	report := deterministicStageReport(c.currentIncidentRequest.PriorStages)
	if !playbookWrote(report) {
		c.mu.Unlock()
		t.Fatal("later pass lost the earlier apply receipt")
	}
	c.automaticRecoveryLocked(c.automaticDeadlineLocked(report).Add(time.Second), report, false, recoveryCheck{}, nil)
	if !report.GetHandoffSelected() || c.responseEntry(*c.currentIncidentRequest) != dispatchStagedHandoff {
		c.mu.Unlock()
		t.Fatal("drained automatic stage did not select responder handoff")
	}
	c.mu.Unlock()
	c.attachStageActivation(routeErrors(t, "route-fix"))
	c.resumePendingLearnedPass(t.Context())
	c.Wait()
	if c.midStage.passes != 1 {
		t.Fatalf("automatic pass count after handoff = %d, want 1", c.midStage.passes)
	}
}

// agentOwnedController is churnController after the stage handed the incident
// to the agent: the responder session is running and owns the repair.
func agentOwnedController(t *testing.T, now time.Time) (*Controller, *atomic.Int32) {
	t.Helper()
	c, passes := churnController(t, now)
	c.responderDone = false
	c.dispatchState = contracts.DispatchState_DISPATCH_STATE_RUNNING
	c.currentIncidentResult = nil
	c.currentIncidentRequest.ResponseDeadline = now.Add(time.Hour)
	c.currentIncidentRequest.PriorStages[0].HandoffSelected = true
	return c, passes
}

// A fault that arrives after the agent took over joins the alert set. A learned
// playbook that names it gets one bounded automatic pass, so a known cause is
// repaired by its program instead of waiting for the agent to find it.
func TestJoinerAfterHandoffGetsOneLearnedPass(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	c, passes := agentOwnedController(t, now)
	if c.learnedPassAllowedLocked() {
		t.Fatal("setup: the stage still owns the repair")
	}
	c.admitActivation(context.Background(), routeErrors(t, "route-fix"), now, sdk.DetectorSpec{})
	c.resumePendingLearnedPass(t.Context())
	c.Wait()
	if passes.Load() != 1 {
		t.Fatalf("automatic passes after handoff = %d, want one for the new joiner", passes.Load())
	}
	// The same symptom again is not new evidence.
	c.attachStageActivation(routeErrors(t, "route-fix"))
	c.resumePendingLearnedPass(t.Context())
	c.Wait()
	if passes.Load() != 1 {
		t.Fatalf("automatic passes = %d: a known finding asked again", passes.Load())
	}
}

// roleFix declares a Deployment role, so it links only a finding that binds one or names it.
type roleFix struct{ routeFix }

func (p roleFix) Spec() program.ProgramSpec {
	return program.ProgramSpec{ID: p.id, Params: []program.ParamSpec{{Name: "workload", Kind: "Deployment", Required: true}}}
}

// A finding no learned playbook links leaves the agent alone.
func TestJoinerAfterHandoffWithoutALinkedPlaybookRunsNoPass(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	c, passes := agentOwnedController(t, now)
	registry, err := program.NewRegistry([]program.Diagnoser{roleFix{routeFix{id: "route-fix"}}}, []program.Mitigator{roleFix{routeFix{id: "route-fix"}}})
	if err != nil {
		t.Fatal(err)
	}
	c.responderLoop = &ResponderLoop{Programs: registry}
	c.admitActivation(context.Background(), routeErrors(t, "other-fix"), now, sdk.DetectorSpec{})
	c.resumePendingLearnedPass(t.Context())
	c.Wait()
	if passes.Load() != 0 {
		t.Fatalf("automatic passes = %d for a finding no playbook links", passes.Load())
	}
}
