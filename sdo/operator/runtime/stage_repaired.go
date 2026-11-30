package runtime

import (
	"context"
	"strings"
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
)

// repairedStageAlerts are the alert set's alerts still failing once the
// automatic stage did all it can: its writes settled (applied, rolled out and
// Ready for a stability window) and every playbook it applied, diagnosed again
// live with the bindings it applied, answers NoMatch, so the condition each
// repairs is gone. An alert counts once it fires past the later of a stability
// window and its detector's clearing horizon after the settle, so a repair
// still reaching users through a rolling window waits. A user test is not
// among them: it hands off once it fails a full window of samples taken after
// the settle (userTestsStillFailing), whatever the diagnoses. Under after_playbook agent
// such an alert starts the agent at once (EXIT_REASON_REPAIRED). While a
// playbook's diagnosis still matches, or answers nothing, recovery may just be
// slow and the stage keeps its bound. runs are the fresh NoMatch diagnoses.
func (c *Controller) repairedStageAlerts(ctx context.Context, now time.Time, view sdk.DetectionContext, request IncidentRequest, loop *ResponderLoop) (keys []string, runs []ProgramRun) {
	report := deterministicStageReport(request.PriorStages)
	if loop == nil || !playbookWrote(report) || !learnedPlanBound(report) || report.GetStabilityDeadline() != nil {
		return nil, nil
	}
	c.mu.Lock()
	settled, checked := c.stageSettledAt, c.stageRepairCheckedAt
	stability := c.config.ClosureStabilityWindow
	if settled.IsZero() || !agentMayFollowPlaybook(c.config.AfterPlaybook, request.PriorStages) ||
		!checked.IsZero() && now.Before(checked.Add(stability)) {
		c.mu.Unlock()
		return nil, nil
	}
	var due []string
	for _, key := range alertKeys(&request) {
		id, _, _ := strings.Cut(key, "\x00")
		detector := c.detectors[id]
		if detector == nil || !c.alertBeyondStageLocked(now, request, []string{key}) {
			continue
		}
		if _, _, user := openingUserTest(request, key); user {
			continue // userTestsStillFailing judges a user test on its own fresh window
		}
		if !now.Before(settled.Add(max(stability, detectorClearingHorizon(detector, view)))) {
			due = append(due, key)
		}
	}
	if len(due) > 0 {
		c.stageRepairCheckedAt = now
	}
	c.mu.Unlock()
	if len(due) == 0 {
		return nil, nil
	}
	runs, repaired := loop.stageRepairDiagnoses(ctx, report)
	if !repaired {
		return nil, nil
	}
	return due, runs
}

// stageRepairDiagnoses runs again, on a fresh view, the Diagnose of every
// playbook whose stage attempt wrote and was not rolled back, with the
// bindings it applied. repaired is true only when each answered NoMatch. A
// loop busy with an operation (a restore, a write) answers nothing now.
func (l *ResponderLoop) stageRepairDiagnoses(ctx context.Context, report *contracts.StageReport) (runs []ProgramRun, repaired bool) {
	ctx, closeMemory := withMemoryScope(ctx)
	defer closeMemory()
	if !l.operationMu.TryLock() {
		return nil, false
	}
	defer l.operationMu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.Programs == nil {
		return nil, false
	}
	var attempts []*contracts.StageMitigation
	for _, attempt := range report.GetMitigations() {
		if receipt := attempt.GetApplyReceipt(); stageReceiptWrote(receipt) && !receipt.GetRolledBack() {
			attempts = append(attempts, attempt)
		}
	}
	if len(attempts) == 0 {
		return nil, false
	}
	view, err := l.snapshotView(ctx)
	if err != nil {
		return nil, false
	}
	repaired = true
	for _, attempt := range attempts {
		diagnoser, ok := l.Programs.Diagnoser(attempt.GetPlaybookId())
		if !ok {
			return nil, false
		}
		bindings := programBindingsState(attempt.GetBindings())
		started := l.clock()
		verdict := program.RunDiagnose(ctx, diagnoser, view, bindings, l.deadline())
		runs = append(runs, ProgramRun{ProgramID: attempt.GetPlaybookId(), ProgramRevision: attempt.GetProgramRevision(), Bindings: cloneProgramBindings(bindings), Verdict: verdict, Duration: l.clock().Sub(started)})
		repaired = repaired && verdict.Result == program.NoMatch
	}
	l.stampProgramRuns(runs)
	l.runs = append(l.runs, runs...)
	return runs, repaired
}

// stampRepairDiagnoses records on each attempt the fresh NoMatch diagnosis
// that showed its repair took, as its post-apply diagnosis.
func stampRepairDiagnoses(report *contracts.StageReport, runs []ProgramRun) {
	for _, attempt := range report.GetMitigations() {
		for _, run := range runs {
			if run.ProgramID == attempt.GetPlaybookId() && run.Bindings.Equal(programBindingsState(attempt.GetBindings())) {
				attempt.PostApplyDiagnose = programRunContract(run)
			}
		}
	}
}
