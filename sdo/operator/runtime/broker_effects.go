package runtime

import (
	"context"
	"errors"
	"fmt"
	"google.golang.org/protobuf/proto"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"log/slog"
	"net"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/runtime/internal/lifecycleio"
	"sdo.dev/operator/runtime/lifecyclecore"
	"sdo.dev/operator/sdk"
	"slices"
	"sort"
	"strings"
	"time"
)

type WorkspaceEffect struct {
	IncidentID string
}

type ClosureEffect struct {
	Identity string
	Closure  IncidentClosure
	// Freeze marks an unfrozen closure: its recheck runs once, and the closure
	// with the recheck's notes is persisted as the incident's terminal
	// identity before the broker receives it.
	Freeze bool
}

// committedClosureBroker recovers the receipt of an already committed closure,
// so a replay fetches it instead of deciding the closure again.
type committedClosureBroker interface {
	committedClosureReceipt(context.Context, IncidentClosure, *ClosureReceipt) (ClosureReceipt, bool, error)
}

// A committed outcome is historical evidence. Resuming its unfinished broker
// bookkeeping cannot authorize a new repair or another outcome classification.
type committedOutcomeClosureBroker interface {
	committedOutcomeClosure(context.Context, IncidentClosure, *ClosureReceipt) (bool, error)
}

type ClosureAcknowledgmentEffect struct {
	Identity string
	Receipt  ClosureReceipt
}

func (c *Controller) PendingWorkspaceEffect() (WorkspaceEffect, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broker == nil || c.dispatchState != contracts.DispatchState_DISPATCH_STATE_WORKSPACE_PENDING || c.currentIncidentRequest == nil {
		return WorkspaceEffect{}, false
	}
	return WorkspaceEffect{IncidentID: c.currentIncidentRequest.IncidentID}, true
}

func (c *Controller) ExecuteWorkspaceEffect(ctx context.Context, effect WorkspaceEffect) error {
	actionCtx, cancel, err := c.actionContext(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.broker == nil || c.dispatchState != contracts.DispatchState_DISPATCH_STATE_WORKSPACE_PENDING || c.currentIncidentRequest == nil ||
		c.currentIncidentRequest.IncidentID != effect.IncidentID {
		c.mu.Unlock()
		cancel()
		return fmt.Errorf("workspace effect is not pending")
	}
	if err := c.requireDurableLocked("incident worktree preparation", func(state *contracts.ControllerState) bool {
		return state.IncidentOpen && state.DispatchState == contracts.DispatchState_DISPATCH_STATE_WORKSPACE_PENDING && state.IncidentRequest != nil &&
			state.IncidentRequest.IncidentId == effect.IncidentID
	}); err != nil {
		c.mu.Unlock()
		cancel()
		return err
	}
	broker := c.broker
	base := c.currentIncidentRequest.RepositoryBaseCommit
	c.dispatchState = contracts.DispatchState_DISPATCH_STATE_WORKSPACE_RUNNING
	c.mu.Unlock()
	c.goBackground(func() {
		defer cancel()
		started := lifecycleio.Now()
		slog.Info("incident_workspace_preparing", "incident_id", effect.IncidentID, "bound_commit", base)
		var workspace IncidentWorkspace
		var prepareErr error
		if bound, ok := broker.(revisionBoundIncidentBroker); ok {
			workspace, prepareErr = bound.PrepareIncidentAt(actionCtx, effect.IncidentID, base)
		} else {
			workspace, prepareErr = broker.PrepareIncident(actionCtx, effect.IncidentID)
		}
		slog.Info("incident_workspace_prepared", "incident_id", effect.IncidentID, "bound_commit", base, "base_commit", workspace.BaseCommit, "duration_ms", lifecycleio.Since(started).Milliseconds(), "error", prepareErr)
		c.workspaceResults <- workspaceCompletion{workspace: workspace, err: prepareErr}
	})
	return nil
}

func (c *Controller) PendingClosureEffect() (ClosureEffect, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broker == nil || c.earlyReportPendingLocked() {
		return ClosureEffect{}, false
	}
	effects, err := c.closureEffectsLocked()
	if err != nil {
		return ClosureEffect{}, false
	}
	for _, effect := range effects {
		if effect.Kind == lifecyclecore.ProcessClosure || effect.Kind == lifecyclecore.FreezeClosure {
			return ClosureEffect{Identity: effect.ID, Closure: incidentClosureState(effect.Closure), Freeze: effect.Kind == lifecyclecore.FreezeClosure}, true
		}
	}
	return ClosureEffect{}, false
}

func (c *Controller) ExecuteClosureEffect(ctx context.Context, effect ClosureEffect) error {
	// The committed-receipt and committed-outcome lookups talk to the broker,
	// which can be busy for minutes with another incident's reflection. They
	// read only the closure's own durable evidence, so they run before the
	// observation lock is taken: a broker wait must never hold the detector
	// loop. The lock covers only the controller's own live recheck below.
	// Receipt replay is bookkeeping for a closure already committed by the
	// native broker. Adoption can change observation generations, but must not
	// turn fetching that exact receipt into another repair/closure decision.
	var recovered *ClosureReceipt
	c.mu.Lock()
	configuredBroker := c.broker
	c.mu.Unlock()
	if proof, ok := configuredBroker.(committedClosureBroker); ok {
		receipt, found, err := proof.committedClosureReceipt(ctx, effect.Closure, nil)
		if err != nil {
			return err
		}
		if found {
			recovered = &receipt
		}
	}
	committedOutcome := false
	if proof, ok := configuredBroker.(committedOutcomeClosureBroker); ok {
		var err error
		committedOutcome, err = proof.committedOutcomeClosure(ctx, effect.Closure, nil)
		if err != nil {
			return err
		}
	}
	defer c.lockObservation("closure_effect")()
	if err := c.requireAdoptedHealth(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	valid := c.pendingClosure != nil && c.closureState == contracts.ClosureState_CLOSURE_STATE_PENDING && sameIncidentClosure(*c.pendingClosure, effect.Closure)
	c.mu.Unlock()
	if !valid {
		return fmt.Errorf("closure effect is not pending")
	}
	// Only closures without an accepted outcome can make a new success decision.
	// The recheck runs under the detectors now in force, whatever scope the
	// incident began with.
	var snapshot sdk.DetectionContext
	var verificationErr error
	// An unconfirmed closure makes no health claim. Requiring the unavailable
	// observation again here would prevent the very receipt that records it.
	needsRecheck := recovered == nil && !committedOutcome && effect.Closure.UnconfirmedReason == contracts.ClosureUnconfirmedReason_CLOSURE_UNCONFIRMED_REASON_UNSPECIFIED
	if needsRecheck {
		var err error
		snapshot, err = c.provider.Snapshot(ctx)
		if err != nil {
			return fmt.Errorf("verify closure observation scope: %w", err)
		}
	}
	actionCtx, cancel, err := c.actionContext(ctx)
	if err != nil {
		return err
	}
	unconfirmed, denied := "", ""
	var unconfirmedReason contracts.ClosureUnconfirmedReason
	var unconfirmedStates []DetectorEvaluation
	var verification *contracts.RecoveryVerification
	var recovery recoveryCheck
	// Notes are evidence of this one recheck. Only freezing records them; a
	// frozen closure's retry rechecks for contradiction and never adds notes.
	var notes []string
	var recoveryStates []DetectorEvaluation
	var expiredHealth *closureHealthObservation
	if needsRecheck && verificationErr == nil {
		recheckStart := c.clock()
		recheck := c.revalidateClosure(actionCtx, snapshot, effect.Closure)
		slog.Info("closure_recheck_timing", "incident_id", effect.Closure.Request.IncidentID, "recheck_ms", c.clock().Sub(recheckStart).Milliseconds())
		scope := newRecoveryScope(alertKeys(&effect.Closure.Request))
		now := c.clock()
		for _, observation := range recheck.Observations {
			if effect.Closure.ClosureStabilityWindow == 0 && observation.Status == DetectorEvaluationClear {
				continue
			}
			c.recordRecoveryObservation(actionCtx, observation.ID, now, observation.Findings, observation.Status, observation.Error, observation.Reason, scope)
		}
		c.mu.Lock()
		resumed := c.pendingClosure == nil
		c.mu.Unlock()
		if resumed {
			cancel()
			return c.PersistState(ctx)
		}
		if len(effect.Closure.FinalDetectorStates) > 0 {
			c.mu.Lock()
			response := ToolResponse{Command: "verify", Summary: recheck.Reason, DetectorStates: cloneEvaluations(recheck.States)}
			if response.Summary == "" {
				response.Summary = recoveryStabilitySummary
			}
			for _, observation := range recheck.Observations {
				for _, finding := range observation.Findings {
					if finding.Status == sdk.FindingActive {
						response.Findings = append(response.Findings, finding)
					}
				}
			}
			c.cachedIncidentID = effect.Closure.Request.IncidentID
			c.cacheVerificationLocked(response)
			c.mu.Unlock()
		}
		notes = append(notes, recheck.DriftNotes...)
		if !effect.Freeze && recheck.Verdict == closureRecheckIncomplete {
			// The frozen identity was verified when it froze. "Not yet" after a
			// restart cannot change it, and only a contradiction can retire it.
			recheck.Verdict = closureRecheckConfirmed
		}
		if effect.Freeze && recheck.SourceOnly {
			_ = c.closureRecheckWaitExpired(effect.Identity, recheck.Bound)
		}
		recovery = c.closureRecoveryCheck(actionCtx, snapshot, effect.Closure)
		verification = recovery.record
		if recheck.Verdict != closureRecheckConfirmed && !recheck.SourceOnly || recovery.verdict == recoveryPending {
			c.resetEarlyStability()
		}
		if len(effect.Closure.FinalDetectorStates) > 0 && effect.Closure.ClosureStabilityWindow > 0 && (recheck.Verdict == closureRecheckConfirmed || recheck.SourceOnly) && recovery.verdict == recoveryVerified {
			// One instant decides the proof, whether its window is running and
			// the deadline: a window this pass restarted starts at now, so it is
			// not running and cannot hold the closure past the deadline.
			c.mu.Lock()
			now := c.clock()
			clear := c.recoveryTrackersClear(effect.Closure.Request)
			since := effect.Closure.VerifiedAt.Add(-effect.Closure.ClosureStabilityWindow)
			if settled := recovery.record.GetSince(); settled.IsValid() && settled.AsTime().After(since) {
				since = settled.AsTime()
			}
			stable := clear && c.recoveryProofForEpochLocked(now, recheck.States, true, since)
			if !clear {
				c.closureStableSince = time.Time{}
			}
			windowRunning := clear && c.recoveryWindowRunningLocked(now)
			c.mu.Unlock()
			if !stable {
				if !windowRunning && !now.Before(c.closureVerificationDeadline(effect.Closure)) {
					if effect.Freeze {
						cancel()
						return c.resumeClosureVerification(ctx, effect)
					}
					if _, ok := configuredBroker.(unverifiedClosureBroker); ok {
						expiredHealth = closureObservation(c.clock(), recheck)
					} else {
						cancel()
						return fmt.Errorf("broker cannot finalize an expired frozen recovery observation")
					}
				}
				if expiredHealth == nil {
					c.scheduleClosureRecheck()
					cancel()
					return c.PersistState(ctx)
				}
			}
		}
		if len(effect.Closure.FinalDetectorStates) > 0 && expiredHealth == nil && (recheck.Verdict == closureRecheckConfirmed || recheck.SourceOnly) {
			c.mu.Lock()
			response := ToolResponse{Command: "verify", Healthy: true, Summary: "controller independently verified healthy", DetectorStates: cloneEvaluations(recheck.States)}
			c.cachedIncidentID = effect.Closure.Request.IncidentID
			c.cacheVerificationLocked(response)
			c.mu.Unlock()
		}
		if expiredHealth != nil {
			recheck.Verdict = closureRecheckConfirmed
		}
		switch recheck.Verdict {
		case closureRecheckConfirmed:
			// The Recovered wait below keeps its own timer across passes.
			recoveryStates = recheck.States
		case closureRecheckRecovering:
			// A live SLO is evidence to observe, not a broker rejection. The
			// same proof owner now requires a new continuous clear window.
			c.mu.Lock()
			c.closureStableSince = time.Time{}
			c.mu.Unlock()
			if !c.clock().Before(c.closureVerificationDeadline(effect.Closure)) {
				if effect.Freeze {
					cancel()
					return c.resumeClosureVerification(ctx, effect)
				}
				if _, ok := configuredBroker.(unverifiedClosureBroker); ok {
					expiredHealth = closureObservation(c.clock(), recheck)
				} else {
					cancel()
					return fmt.Errorf("broker cannot finalize an expired frozen recovery observation")
				}
			}
			if expiredHealth == nil {
				c.scheduleClosureRecheck()
				cancel()
				return c.PersistState(ctx)
			}
		case closureRecheckContradicted:
			c.clearClosureRecheckWait()
			verificationErr = errors.New(recheck.Reason)
		case closureRecheckIncomplete:
			// "Not yet" is never a contradiction: wait for the window, bounded by
			// the detectors' own clearing horizons, then commit unconfirmed.
			if !c.closureRecheckWaitExpired(effect.Identity, recheck.Bound) {
				c.scheduleClosureRecheck()
				cancel()
				return nil
			}
			if recheck.SourceOnly {
				// Health alone verified the closure; the source checks that
				// never became available are information on the outcome.
				c.clearClosureRecheckWait()
				notes = append(notes, recheck.SourceNotes...)
				recoveryStates = recheck.States
				slog.Warn("closure_source_check_unavailable", "incident_id", effect.Closure.Request.IncidentID, "notes", recheck.SourceNotes)
				break
			}
			unconfirmed, unconfirmedReason = recheck.Reason, recheck.Unconfirmed
			unconfirmedStates = recheck.IncompleteStates
		case closureRecheckDenied:
			c.clearClosureRecheckWait()
			denied = recheck.Reason
		default:
			cancel()
			return fmt.Errorf("closure recheck returned unknown verdict %d", recheck.Verdict)
		}
	}
	if err := actionCtx.Err(); err != nil {
		cancel()
		return err
	}
	if effect.Freeze && needsRecheck && unconfirmed == "" && denied == "" && verificationErr == nil && expiredHealth == nil {
		dataEffects := c.closureDataEffects(actionCtx, snapshot, effect.Closure)
		if len(dataEffects) > 0 {
			slog.Info("closure_data_effects", "incident_id", effect.Closure.Request.IncidentID, "effects", dataEffects)
			notes = append(notes, dataEffects...)
		}
		// The same Recovered predicate closure used: the opening user tests
		// still pass after SDO's last write settled. Only a closure that
		// claims health waits on it. One that makes no claim (an escalated
		// handover, a terminal dispatch failure, an unverified page) closed
		// because Recovered did not hold, so waiting for it would hold the
		// closure, and admission of the next incident, until the alerts clear.
		if claimsHealth(effect.Closure) && recovery.verdict == recoveryPending {
			if !c.recoveredWaitExpired(effect.Identity, recovery.horizon+effect.Closure.ClosureStabilityWindow) {
				c.scheduleClosureRecheck()
				cancel()
				return nil
			}
			unconfirmed = "not recovered by the verification bound: " + recovery.reason
			unconfirmedReason = contracts.ClosureUnconfirmedReason_CLOSURE_UNCONFIRMED_REASON_OBSERVATION_INCOMPLETE
		}
		if unconfirmed != "" {
			slog.Warn("closure_recovery_unverified", "incident_id", effect.Closure.Request.IncidentID, "reason", unconfirmed)
		}
	}
	effectKind := lifecyclecore.ProcessClosure
	if effect.Freeze {
		effectKind = lifecyclecore.FreezeClosure
	}
	c.mu.Lock()
	if c.broker == nil || c.closureState != contracts.ClosureState_CLOSURE_STATE_PENDING || c.pendingClosure == nil ||
		effect.Identity != lifecyclecore.Identity(c.pendingClosure.Request.IncidentID, c.pendingClosure.Request.RepositoryBaseCommit, effectKind) ||
		c.pendingClosure.Request.IncidentID != effect.Closure.Request.IncidentID || !sameIncidentClosure(*c.pendingClosure, effect.Closure) {
		c.mu.Unlock()
		cancel()
		return fmt.Errorf("closure effect is not pending")
	}
	if err := c.requireDurableLocked("incident closure", func(state *contracts.ControllerState) bool {
		return state.ClosureState == contracts.ClosureState_CLOSURE_STATE_PENDING && state.PendingClosure != nil &&
			sameIncidentClosure(incidentClosureState(state.PendingClosure), effect.Closure)
	}); err != nil {
		c.mu.Unlock()
		cancel()
		return err
	}
	var noop error
	if unconfirmed != "" {
		_, stepErr := c.stepClosureLocked(lifecyclecore.Event{Kind: lifecyclecore.Unconfirmed, At: c.clock(), Error: unconfirmed, UnconfirmedReason: unconfirmedReason, UnconfirmedStates: evaluationsContract(unconfirmedStates), Verification: verification})
		if errors.Is(stepErr, errUnconfirmedNoop) {
			// Deciding again on the next pass would change nothing either:
			// report it once and commit the closure as recorded below.
			noop, unconfirmed = stepErr, ""
		} else {
			c.mu.Unlock()
			cancel()
			c.clearClosureRecheckWait()
			if stepErr != nil {
				return stepErr
			}
			slog.Warn("closure_unconfirmed", "incident_id", effect.Closure.Request.IncidentID, "reason", unconfirmed)
			// The next driver pass processes the unverified closure durably.
			return c.PersistState(ctx)
		}
	}
	if verificationErr != nil || denied != "" {
		// Retirement uses the existing durable archive path. Do not reopen the
		// responder or reset its original verification deadline on each restart.
		event := lifecyclecore.Event{Kind: lifecyclecore.ObserverDenied, At: c.clock(), Error: denied}
		if verificationErr != nil {
			event = lifecyclecore.Event{Kind: lifecyclecore.Superseded, At: c.clock(), Error: verificationErr.Error()}
		}
		_, retireErr := c.stepClosureLocked(event)
		failure := cloneClosureFailure(c.closureFailure)
		c.mu.Unlock()
		cancel()
		if retireErr != nil {
			return retireErr
		}
		if err := c.PersistState(ctx); err != nil {
			return err
		}
		if failure != nil {
			c.reportBrokerError("retire unverified closure", *failure)
			if c.OnClosureFailed != nil {
				c.OnClosureFailed(*failure)
			}
		}
		return nil
	}
	if effect.Freeze {
		frozen, err := c.freezeClosureLocked(ctx, effect.Identity, notes, recoveryStates, verification)
		if err != nil {
			c.mu.Unlock()
			cancel()
			return err
		}
		effect = frozen
	}
	broker := c.broker
	effects, stepErr := c.stepClosureLocked(lifecyclecore.Event{Kind: lifecyclecore.Drive, At: c.clock(), EffectID: effect.Identity})
	if stepErr != nil || len(effects) != 1 || effects[0].ID != effect.Identity || effects[0].Kind != lifecyclecore.ProcessClosure {
		c.mu.Unlock()
		cancel()
		return fmt.Errorf("closure effect changed before execution: %v", stepErr)
	}
	// The broker receives the reducer's payload for this identity: the durable
	// frozen closure, never a copy the driver rewrote.
	closure := incidentClosureState(effects[0].Closure)
	c.mu.Unlock()
	if noop != nil {
		c.reportBrokerError("unconfirm closure", noop)
	}
	slog.Info("closure_handoff", "incident_id", closure.Request.IncidentID, "verified_to_handoff_ms", c.clock().Sub(closure.VerifiedAt).Milliseconds())
	c.goBackground(func() {
		defer cancel()
		var receipt ClosureReceipt
		var processErr error
		if recovered != nil {
			receipt = *recovered
		} else if expiredHealth != nil {
			if finalizer, ok := broker.(unverifiedClosureBroker); ok {
				receipt, processErr = finalizer.processUnverifiedClosure(actionCtx, closure, *expiredHealth)
			} else {
				processErr = errors.New("broker cannot finalize an expired frozen recovery observation")
			}
		} else {
			receipt, processErr = broker.ProcessClosure(actionCtx, closure)
		}
		c.closureResults <- closureCompletion{effectID: effect.Identity, receipt: receipt, err: processErr}
	})
	return nil
}

// freezeClosureLocked records the recheck's notes on the pending closure,
// persists it, and returns the frozen closure's broker effect. Callers hold
// c.mu; it is released while the state is saved.
func (c *Controller) freezeClosureLocked(ctx context.Context, identity string, notes []string, recoveryStates []DetectorEvaluation, verification *contracts.RecoveryVerification) (ClosureEffect, error) {
	event := lifecyclecore.Event{Kind: lifecyclecore.Freeze, At: c.clock(), EffectID: identity, SourceCheckNotes: notes, Verification: verification}
	if c.pendingClosure != nil && c.pendingClosure.ClosureStabilityWindow > 0 && len(recoveryStates) > 0 {
		proof := *cloneIncidentClosure(c.pendingClosure)
		proof.VerifiedAt = c.clock()
		proof.FinalDetectorStates = cloneEvaluations(recoveryStates)
		proof.HealthClearedAt = c.healthClearedAtLocked(recoveryStates)
		var err error
		event.Closure, err = incidentClosureContract(proof)
		if err != nil {
			return ClosureEffect{}, err
		}
	}
	if _, err := c.stepClosureLocked(event); err != nil {
		return ClosureEffect{}, err
	}
	if c.pendingClosure == nil || !c.pendingClosure.Frozen {
		return ClosureEffect{}, fmt.Errorf("closure effect changed before freezing")
	}
	frozen := *cloneIncidentClosure(c.pendingClosure)
	c.mu.Unlock()
	err := c.PersistState(ctx)
	c.mu.Lock()
	if err != nil {
		return ClosureEffect{}, fmt.Errorf("persist frozen closure: %w", err)
	}
	effects, err := c.closureEffectsLocked()
	if err != nil {
		return ClosureEffect{}, err
	}
	for _, effect := range effects {
		if effect.Kind == lifecyclecore.ProcessClosure && sameIncidentClosure(incidentClosureState(effect.Closure), frozen) {
			if err := c.requireDurableLocked("frozen incident closure", func(state *contracts.ControllerState) bool {
				return state.ClosureState == contracts.ClosureState_CLOSURE_STATE_PENDING && proto.Equal(state.PendingClosure, effect.Closure)
			}); err != nil {
				return ClosureEffect{}, err
			}
			return ClosureEffect{Identity: effect.ID, Closure: frozen}, nil
		}
	}
	return ClosureEffect{}, fmt.Errorf("frozen closure has no broker effect")
}

// closureRecheckVerdict is the only result of the closure-time recheck, so a
// caller cannot collapse an incomplete observation into a contradiction.
type closureRecheckVerdict uint8

const (
	closureRecheckConfirmed closureRecheckVerdict = iota + 1
	// closureRecheckIncomplete is "not yet" or "unknown": a detector's
	// observation window is still filling, or its observer is unavailable
	// (timeout, API 5xx, unsynced). It never retires the closure.
	closureRecheckIncomplete
	// closureRecheckDenied means the recheck is denied its observation scope
	// (RBAC, undeclared or unsupported dependency): a misconfiguration that
	// fails the closure with a typed reason, never a contradicted repair.
	closureRecheckDenied
	// closureRecheckContradicted means the repair did not hold: an active
	// finding, unexplained inventory, unrestored source fields, or a detector
	// the adopted policy no longer has.
	closureRecheckContradicted
	// Recovery is still in progress under the incident verification budget.
	closureRecheckRecovering
)

type closureRecheck struct {
	Observations []recoveryObservation
	States       []DetectorEvaluation
	// IncompleteStates preserve named blockers in the accepted outcome history.
	IncompleteStates []DetectorEvaluation
	Verdict          closureRecheckVerdict
	Reason           string
	// Unconfirmed is the typed reason an incomplete recheck commits with at
	// its bound: an unavailable observer outranks an incomplete window.
	Unconfirmed contracts.ClosureUnconfirmedReason
	// Bound is how long an incomplete recheck may wait: the longest clearing
	// horizon of the incomplete detectors plus two of their cadences.
	Bound time.Duration
	// Skipped lists learned detectors the adopted policy no longer has. They
	// are not evidence either way; the detectors in force decided.
	Skipped []string
	// SourceNotes lists source checks that could not run (the accepted source
	// would not render, the inventory is not loaded, the dry-run failed).
	// They are information: they wait for the bound, never contradict, and
	// never downgrade a closure that health alone has verified.
	SourceNotes []string
	// SourceOnly marks an incomplete recheck whose only gap is SourceNotes.
	SourceOnly bool
	// DriftNotes lists objects that still differ from the accepted source.
	// They are recorded on the outcome and never hold or contradict a closure.
	DriftNotes []string
}

// driftNote describes one object that still differs from the accepted source.
func driftNote(finding sdk.Finding) string {
	return fmt.Sprintf("unexplained drift remains on %s/%s: %s", finding.PrimaryResource.Kind, finding.PrimaryResource.Name, finding.Summary)
}

// closureInventoryLoadBound is how long a closure waits for the accepted-source
// checks (inventory, field comparison) to become available before it commits
// on health alone, with the unavailable checks noted.
const closureInventoryLoadBound = 30 * time.Second

// revalidateClosure checks live dependencies and admitted source fields, rather
// than treating a matching policy generation as proof of continued recovery.
// Alert owners prove recovery. A new opener outside the alert set opens the
// next incident and never holds this closure.
// Source and render checks can add notes to the outcome.
func (c *Controller) revalidateClosure(ctx context.Context, snapshot sdk.DetectionContext, closure IncidentClosure) (result closureRecheck) {
	var observations []recoveryObservation
	var states []DetectorEvaluation
	defer func() {
		result.Observations, result.States = observations, states
	}()
	confirmed := closureRecheck{Verdict: closureRecheckConfirmed}
	if !claimsHealth(closure) || closure.DispatchError != "" {
		// Already unverified; the outcome
		// still records what differs from the accepted source.
		driftNotes, _, _ := c.closureDriftNotes(ctx, snapshot, closure)
		confirmed.DriftNotes = driftNotes
		return confirmed
	}
	contradicted := func(format string, args ...any) closureRecheck {
		return closureRecheck{Verdict: closureRecheckContradicted, Reason: fmt.Sprintf(format, args...)}
	}
	ids := map[string]bool{}
	owners := alertDetectorOwners(closure.Request)
	for _, state := range closure.FinalDetectorStates {
		if owners[state.DetectorID] {
			ids[state.DetectorID] = true
		}
	}
	for _, id := range c.alertSetHealthDetectors(closure.Request) {
		ids[id] = true
	}
	ordered := make([]string, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	var incomplete, sourceNotes []string
	var incompleteStates []DetectorEvaluation
	var bound, sourceBound time.Duration
	unconfirmed := contracts.ClosureUnconfirmedReason_CLOSURE_UNCONFIRMED_REASON_OBSERVATION_INCOMPLETE
	wait := func(detector sdk.Detector, reason string) {
		incomplete = append(incomplete, reason)
		incompleteStates = append(incompleteStates, DetectorEvaluation{DetectorID: detector.Spec().ID, EvaluatedAt: c.clock(), Status: DetectorEvaluationPending, Reason: reason})
		bound = max(bound, detectorClearingHorizon(detector, snapshot)+2*detector.Spec().Interval)
	}
	var denied, gone []string
	evaluated := 0
	var active []string
	var toRead []sdk.Detector
	for _, id := range ordered {
		if detector := c.detectors[id]; detector != nil {
			toRead = append(toRead, detector)
		}
	}
	scope := newRecoveryScope(alertKeys(&closure.Request))
	reads := readRecoveryDetectors(ctx, toRead, snapshot, scope)
	for _, id := range ordered {
		detector := c.detectors[id]
		if detector == nil && !slices.Contains(c.healthDetectorIDs, id) {
			// The adopted policy no longer has this learned detector. The
			// repository moving is not evidence about the cluster; the
			// detectors in force still decide, provided one remains.
			gone = append(gone, id)
			continue
		}
		if detector == nil {
			return contradicted("closure observation detector %s is unavailable", id)
		}
		read := reads[id]
		findings, status, err := read.findings, read.status, read.err
		observations = append(observations, recoveryObservation{ID: id, Findings: findings, Status: status, Error: err, Reason: detectorConfirmationReasonIn(detector, snapshot, scope)})
		evaluated++
		state := DetectorEvaluation{DetectorID: id, EvaluatedAt: c.clock(), Status: status, Fingerprints: findingFingerprints(scope.blocking(findings)), Reason: detectorConfirmationReasonIn(detector, snapshot, scope)}
		if err != nil {
			state.Error = err.Error()
		}
		states = append(states, state)
		if err != nil {
			reason := fmt.Sprintf("closure observation detector %s: %v", id, err)
			if observerDenied(detector, snapshot, err) {
				denied = append(denied, reason)
			} else {
				wait(detector, reason)
				unconfirmed = contracts.ClosureUnconfirmedReason_CLOSURE_UNCONFIRMED_REASON_OBSERVER_UNAVAILABLE
			}
			continue
		}
		if status == DetectorEvaluationFiring {
			active = append(active, fmt.Sprintf("closure observation detector %s is active", id))
		}

		if !detectorConfirmedIn(detector, snapshot, scope) {
			wait(detector, fmt.Sprintf("closure observation detector %s is unconfirmed: %s", id, detectorConfirmationReasonIn(detector, snapshot, scope)))
		}
	}
	if len(active) > 0 {
		return closureRecheck{Verdict: closureRecheckRecovering, Reason: strings.Join(active, "; "), States: states}
	}
	if len(gone) > 0 && evaluated == 0 {
		return contradicted("closure observation detector %s is unavailable", gone[0])
	}
	if len(gone) > 0 {
		slog.Warn("closure_detector_skipped", "incident_id", closure.Request.IncidentID, "detectors", gone, "reason", "removed by the adopted policy")
	}
	driftNotes, sourceNotes, sourceBound := c.closureDriftNotes(ctx, snapshot, closure)
	if len(denied) > 0 {
		return closureRecheck{Verdict: closureRecheckDenied, Reason: strings.Join(denied, "; "), Skipped: gone}
	}
	if len(incomplete) > 0 {
		return closureRecheck{Verdict: closureRecheckIncomplete, IncompleteStates: incompleteStates, Reason: strings.Join(incomplete, "; "), Bound: max(bound, sourceBound), Unconfirmed: unconfirmed, Skipped: gone, SourceNotes: sourceNotes, DriftNotes: driftNotes}
	}
	if len(sourceNotes) > 0 {
		return closureRecheck{Verdict: closureRecheckIncomplete, Reason: strings.Join(sourceNotes, "; "), Bound: sourceBound, Skipped: gone, SourceNotes: sourceNotes, SourceOnly: true, DriftNotes: driftNotes}
	}
	confirmed.States = states
	confirmed.Skipped = gone
	confirmed.DriftNotes = driftNotes
	return confirmed
}

// closureDriftNotes compares the accepted source with the live namespace for a
// closure. driftNotes lists objects that still differ. sourceNotes lists checks
// that were not available, and sourceBound is how long a closure may wait for
// them. Neither is a verdict on health.
func (c *Controller) closureDriftNotes(ctx context.Context, snapshot sdk.DetectionContext, closure IncidentClosure) (driftNotes, sourceNotes []string, sourceBound time.Duration) {
	c.mu.Lock()
	inventoryAvailable := c.drift == nil || !c.drift.Inventory || c.sourceInventoryAvailableLocked()
	if inventoryAvailable {
		_, remaining := c.verifySourceInventoryLocked(closure.Result)
		for _, finding := range remaining {
			driftNotes = append(driftNotes, driftNote(finding))
		}
	}
	c.mu.Unlock()
	if !inventoryAvailable {
		// After a restart the inventory is rebuilt from accepted source on the
		// next pass. Not loaded yet is not a contradiction of the repair.
		sourceNotes = append(sourceNotes, "accepted source inventory is loading")
		sourceBound = closureInventoryLoadBound
	}
	for _, finding := range closure.Request.Findings {
		if inventoryFinding(finding) || !strings.HasPrefix(finding.DetectorID, "drift.") {
			continue
		}
		events := driftEventsForFindings(nil, []sdk.Finding{finding})
		if len(events) != 1 || len(events[0].Fields) == 0 {
			continue
		}
		restored, err := c.closureSourceRestored(ctx, snapshot, finding, events)
		if err != nil {
			// A source that cannot be rendered or compared is not a
			// contradiction; only a comparison that shows the field still
			// differs is.
			sourceNotes = append(sourceNotes, fmt.Sprintf("source fields for %s/%s were not compared: %v", finding.PrimaryResource.Kind, finding.PrimaryResource.Name, err))
			sourceBound = closureInventoryLoadBound
		} else if !restored {
			driftNotes = append(driftNotes, driftNote(finding))
		}
	}
	return driftNotes, sourceNotes, sourceBound
}

// observerDenied separates a permanent scope denial from an observer that is
// only unavailable: RBAC refusals, and watched dependencies that are
// undeclared, forbidden or unsupported. A timeout, throttle or server error is
// unavailable whatever the detector watches, so it waits within the bound.
func observerDenied(detector sdk.Detector, snapshot sdk.DetectionContext, err error) bool {
	if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
		return true
	}
	if observerTransient(err) {
		return false
	}
	source, scoped := snapshot.(sdk.ScopedObservationSource)
	for _, watch := range detector.Spec().Watches {
		cluster := watch.Kind == "MutatingWebhookConfiguration" || watch.Kind == "ValidatingWebhookConfiguration"
		if !cluster && (watch.Namespace == "" || watch.Namespace == snapshot.Namespace()) {
			continue
		}
		declared := false
		if scoped {
			for _, status := range source.ObservationStatuses() {
				if status.Target.APIVersion != watch.APIVersion || status.Target.Kind != watch.Kind || status.Target.Namespace != watch.Namespace {
					continue
				}
				declared = true
				if status.State == "forbidden" || status.State == "unsupported" {
					return true
				}
			}
		}
		if !declared {
			return true
		}
	}
	return false
}

// observerTransient reports an error that a later observation can clear.
func observerTransient(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return true
	}
	if apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || apierrors.IsTooManyRequests(err) || apierrors.IsUnexpectedServerError(err) {
		return true
	}
	var status apierrors.APIStatus
	return errors.As(err, &status) && status.Status().Code >= 500
}

// recoveredWaitExpired is closureRecheckWaitExpired for the wait on the
// Recovered predicate. It has its own timer, so neither a confirmed recheck nor
// the incomplete-observation and source waits restart it; only a different
// closure does.
func (c *Controller) recoveredWaitExpired(identity string, bound time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if c.closureRecoveredIdentity != identity || c.closureRecoveredSince.IsZero() {
		c.closureRecoveredIdentity, c.closureRecoveredSince = identity, now
	}
	return now.Sub(c.closureRecoveredSince) >= bound
}

// closureRecheckWaitExpired records when this closure's recheck first saw an
// incomplete window and reports whether the bound has passed. The wait is
// process-local: a restart re-observes and waits at most one more bound.
func (c *Controller) closureRecheckWaitExpired(identity string, bound time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if c.closureRecheckIdentity != identity || c.closureRecheckSince.IsZero() {
		c.closureRecheckIdentity, c.closureRecheckSince = identity, now
	}
	return now.Sub(c.closureRecheckSince) >= bound
}

// A pending observation owns its next wake in both active and maintenance
// modes. Waiting for application events can strand paused closure work.
func (c *Controller) scheduleClosureRecheck() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closureRecheckRetryAt = c.clock().Add(time.Second)
}

func (c *Controller) clearClosureRecheckWait() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closureRecheckIdentity, c.closureRecheckSince = "", time.Time{}
	c.closureRecheckRetryAt = time.Time{}
}

func (c *Controller) PendingClosureAcknowledgmentEffect() (ClosureAcknowledgmentEffect, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broker == nil {
		return ClosureAcknowledgmentEffect{}, false
	}
	effects, err := c.closureEffectsLocked()
	if err != nil {
		return ClosureAcknowledgmentEffect{}, false
	}
	for _, effect := range effects {
		if effect.Kind == lifecyclecore.AcknowledgeClosure {
			return ClosureAcknowledgmentEffect{Identity: effect.ID, Receipt: *closureReceiptState(effect.Receipt)}, true
		}
	}
	return ClosureAcknowledgmentEffect{}, false
}

func (c *Controller) ExecuteClosureAcknowledgmentEffect(
	ctx context.Context,
	effect ClosureAcknowledgmentEffect,
) error {
	if c.memoryRefresh != nil {
		c.followAcceptedHead(ctx)
		ready, err := c.memoryRefresh(ctx)
		if err != nil {
			c.reportBrokerError("memory activation", err)
			return nil
		}
		if !ready {
			return nil
		}
	}

	actionCtx, cancel, err := c.actionContext(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.broker == nil || c.closureState != contracts.ClosureState_CLOSURE_STATE_COMMITTED || c.closureReceipt == nil ||
		*c.closureReceipt != effect.Receipt {
		c.mu.Unlock()
		cancel()
		return fmt.Errorf("closure acknowledgment effect is not pending")
	}
	if err := c.requireDurableLocked("closure acknowledgment", func(state *contracts.ControllerState) bool {
		return state.ClosureState == contracts.ClosureState_CLOSURE_STATE_COMMITTED && state.ClosureReceipt != nil &&
			*closureReceiptState(state.ClosureReceipt) == effect.Receipt
	}); err != nil {
		c.mu.Unlock()
		cancel()
		return err
	}
	broker := c.broker
	if rolloutBroker, ok := broker.(rolloutPendingBroker); ok {
		pending, err := rolloutBroker.RolloutPending(effect.Receipt)
		if err != nil {
			c.mu.Unlock()
			cancel()
			return fmt.Errorf("check controller rollout before acknowledgment: %w", err)
		}
		if pending {
			c.mu.Unlock()
			cancel()
			return nil
		}
	}
	effects, stepErr := c.stepClosureLocked(lifecyclecore.Event{Kind: lifecyclecore.Drive, At: c.clock(), EffectID: effect.Identity})
	if stepErr != nil || len(effects) != 1 || effects[0].ID != effect.Identity {
		c.mu.Unlock()
		cancel()
		return fmt.Errorf("closure acknowledgment changed before execution: %v", stepErr)
	}
	c.mu.Unlock()
	c.goBackground(func() {
		defer cancel()
		ackErr := broker.AcknowledgeClosure(actionCtx, effect.Receipt)
		c.acknowledgmentResults <- acknowledgmentCompletion{effectID: effect.Identity, deployedRevision: c.readAcceptedDeployment(ctx), err: ackErr}
	})
	return nil
}

func (c *Controller) processBrokerCompletions() {
	for {
		select {
		case completion := <-c.workspaceResults:
			c.handleWorkspaceCompletion(completion)
		default:
			goto closures
		}
	}

closures:
	for {
		select {
		case completion := <-c.closureResults:
			c.handleClosureCompletion(completion)
		default:
			goto acknowledgments
		}
	}

acknowledgments:
	for {
		select {
		case completion := <-c.acknowledgmentResults:
			c.handleAcknowledgmentCompletion(completion)
		default:
			goto reflections
		}
	}

reflections:
	for {
		select {
		case completion := <-c.reflectionResults:
			c.handleReflectionCompletion(completion)
		default:
			return
		}
	}
}

func (c *Controller) handleWorkspaceCompletion(completion workspaceCompletion) {
	c.mu.Lock()
	if completion.err != nil {
		c.dispatchState = contracts.DispatchState_DISPATCH_STATE_WORKSPACE_PENDING
		c.mu.Unlock()
		c.reportBrokerError("prepare incident worktree", completion.err)
		return
	}
	if c.currentIncidentRequest == nil || completion.workspace.IncidentID != c.currentIncidentRequest.IncidentID ||
		completion.workspace.Worktree == "" || completion.workspace.BaseCommit == "" {
		c.dispatchState = contracts.DispatchState_DISPATCH_STATE_WORKSPACE_PENDING
		c.mu.Unlock()
		c.reportBrokerError("prepare incident worktree", fmt.Errorf("broker returned invalid workspace"))
		return
	}
	c.currentIncidentRequest.useWorkspace(completion.workspace)
	c.dispatchState = contracts.DispatchState_DISPATCH_STATE_PENDING
	c.emitLifecycleLocked(&contracts.LifecycleEvent{
		Event: PhaseWorkspacePrepared, RecordedAt: contractTimestamp(c.clock()), IncidentId: completion.workspace.IncidentID,
		Worktree: completion.workspace.Worktree, BaseCommit: completion.workspace.BaseCommit,
	})
	c.mu.Unlock()
}

func (c *Controller) handleClosureCompletion(completion closureCompletion) {
	c.mu.Lock()
	if (c.closureState != contracts.ClosureState_CLOSURE_STATE_PROCESSING && c.closureState != contracts.ClosureState_CLOSURE_STATE_PENDING) || c.pendingClosure == nil || completion.effectID != lifecyclecore.Identity(c.pendingClosure.Request.IncidentID, c.pendingClosure.Request.RepositoryBaseCommit, lifecyclecore.ProcessClosure) {
		c.mu.Unlock()
		return
	}
	event := lifecyclecore.Event{Kind: lifecyclecore.Committed, At: c.clock(), EffectID: completion.effectID, Receipt: closureReceiptContract(&completion.receipt)}
	if completion.err != nil {
		event.Kind = lifecyclecore.Rejected
		event.Error = completion.err.Error()
		var terminal interface{ NonRetryable() bool }
		event.NonRetryable = errors.As(completion.err, &terminal) && terminal.NonRetryable()
		if errors.Is(completion.err, context.DeadlineExceeded) {
			event.Kind = lifecyclecore.AgentTimeout
		}
		if errors.Is(completion.err, context.Canceled) {
			event.Kind = lifecyclecore.Canceled
		}
	}
	_, err := c.stepClosureLocked(event)
	if err != nil {
		c.mu.Unlock()
		c.reportBrokerError("closure transition", err)
		return
	}
	if c.closureState != contracts.ClosureState_CLOSURE_STATE_COMMITTED {
		failure := cloneClosureFailure(c.closureFailure)
		c.mu.Unlock()
		if completion.err != nil {
			c.reportBrokerError("process incident closure", completion.err)
		} else if failure != nil {
			c.reportBrokerError("process incident closure", fmt.Errorf("%s", failure.LastError))
		}
		if failure != nil && failure.Permanent {
			c.reportBrokerError("give up incident closure", *failure)
			if c.OnClosureFailed != nil {
				c.OnClosureFailed(*failure)
			}
		}
		return
	}
	c.config.SourceCommit = acceptedCommitAfterClosure(c.config.SourceCommit, completion.receipt)
	c.emitLifecycleLocked(&contracts.LifecycleEvent{Event: PhaseClosureCommitted, RecordedAt: contractTimestamp(c.clock()), IncidentId: completion.receipt.IncidentID, Worktree: completion.receipt.Worktree, BaseCommit: completion.receipt.BaseCommit, ProposalCommit: completion.receipt.ProposalCommit, OutcomeCommit: completion.receipt.OutcomeCommit, ReflectionCommit: completion.receipt.ReflectionCommit})
	c.mu.Unlock()
}

// acceptedCommitAfterClosure is the controller's accepted memory commit once a
// closure committed: only a commit the closure published moves it. A frozen
// receipt names the incident's base, which after the accepted branch moved
// under the open incident (a reinstall with a new export, an engineer's push)
// is no longer accepted. The acknowledgment follows the accepted head itself
// (followAcceptedHead).
func acceptedCommitAfterClosure(current string, receipt ClosureReceipt) string {
	if receipt.ReflectionCommit != "" {
		return receipt.ReflectionCommit
	}
	if receipt.OutcomeCommit != "" && receipt.OutcomeCommit != receipt.BaseCommit {
		return receipt.OutcomeCommit
	}
	return current
}

// followAcceptedHead sets the controller's accepted memory commit to the
// accepted branch head before memory is activated at it. The memory host
// builds only the head, and the head moves without the controller: a queued
// reflection or another publication can commit between a closure's commit and
// its acknowledgment, and a closure's receipt names commits as of the
// incident's checkout. Activating at any other commit is refused on every
// attempt, so the acknowledgment that waits on it would never run and the
// committed closure would hold every later incident. A failed read leaves the
// commit as it was; the next attempt reads again.
func (c *Controller) followAcceptedHead(ctx context.Context) {
	c.mu.Lock()
	reader, ok := c.broker.(acceptedHeadBroker)
	c.mu.Unlock()
	if !ok {
		return
	}
	head, err := reader.AcceptedHead(ctx)
	if err != nil {
		c.reportBrokerError("read the accepted head", err)
		return
	}
	if head == "" {
		return
	}
	c.mu.Lock()
	c.config.SourceCommit = head
	c.mu.Unlock()
}

func (c *Controller) handleAcknowledgmentCompletion(completion acknowledgmentCompletion) {
	c.mu.Lock()
	if c.closureState != contracts.ClosureState_CLOSURE_STATE_ACKNOWLEDGING || c.closureReceipt == nil || completion.effectID != lifecyclecore.Identity(c.closureReceipt.IncidentID, c.closureReceipt.OutcomeCommit+"\x00"+c.closureReceipt.ReflectionCommit, lifecyclecore.AcknowledgeClosure) {
		c.mu.Unlock()
		return
	}
	event := lifecyclecore.Event{Kind: lifecyclecore.Acknowledged, At: c.clock(), EffectID: completion.effectID}
	if completion.err != nil {
		event.Kind = lifecyclecore.AcknowledgmentRejected
	}
	receipt := cloneClosureReceipt(c.closureReceipt)
	pending := cloneIncidentClosure(c.pendingClosure)
	_, err := c.stepClosureLocked(event)
	if err != nil {
		c.mu.Unlock()
		c.reportBrokerError("acknowledgment transition", err)
		return
	}
	c.acceptDeploymentLocked(completion.deployedRevision)
	if completion.err != nil {
		c.mu.Unlock()
		c.reportBrokerError("acknowledge incident closure", completion.err)
		return
	}
	c.reflections.rescan = true
	c.emitLifecycleLocked(&contracts.LifecycleEvent{Event: PhaseAcknowledged, RecordedAt: contractTimestamp(c.clock()), IncidentId: receipt.IncidentID, OutcomeCommit: receipt.OutcomeCommit})
	if pending != nil {
		states := c.tracker.Snapshot()
		var acknowledged []string
		for _, key := range findingKeys(pending.Request.Findings) {
			state, ok := states[key]
			// A new episode after this command's proof is residual work, even
			// when its fingerprint is identical to the original finding.
			if ok && state.Active && state.FirstSeenAt.After(pending.VerifiedAt) {
				continue
			}
			acknowledged = append(acknowledged, key)
		}
		c.batcher.RemoveKeys(acknowledged)
	}
	c.mu.Unlock()
}

// claimsHealth reports whether a closure claims its incident recovered: it
// carries final detector states or a health-cleared time. Every other closure
// records an incident that ended without Recovered.
func claimsHealth(closure IncidentClosure) bool {
	return len(closure.FinalDetectorStates) > 0 || closure.HealthClearedAt != nil
}

func (c *Controller) reportBrokerError(operation string, err error) {
	if c.OnError != nil {
		c.OnError(fmt.Errorf("%s: %w", operation, err))
	}
}
