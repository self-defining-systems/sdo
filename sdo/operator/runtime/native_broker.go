package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	outcomeclass "sdo.dev/operator/contracts/outcome"
	"sdo.dev/operator/contracts/wire"
	"sdo.dev/operator/runtime/internal/lifecycleio"
	"sdo.dev/operator/runtime/lifecyclecore"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sdo.dev/operator/broker"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/lifecycle"
	"sdo.dev/operator/memory"
	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/memory/validate"
	"sdo.dev/operator/sdk/program"
	"sdo.dev/operator/sdk/sdktest"
	"sdo.dev/operator/shellpath"
)

// DerivedOutcome is produced from controller facts, not from a worker claim.
type DerivedOutcome struct {
	Record             *contracts.OutcomeRecord
	RequiresReflection bool
}

// OutcomeDeriver must independently check health and diagnosis evidence before
// issuing a success document. The broker will reject an absent deriver.
type OutcomeDeriver interface {
	Derive(context.Context, IncidentClosure, string, string, string) (DerivedOutcome, error)
}

type OutcomeDeriverFunc func(context.Context, IncidentClosure, string, string, string) (DerivedOutcome, error)

func (f OutcomeDeriverFunc) Derive(ctx context.Context, closure IncidentClosure, repairCommit, backend, model string) (DerivedOutcome, error) {
	return f(ctx, closure, repairCommit, backend, model)
}

// ReflectionWorker launches a registered agent with a fresh proposal checkout
// based on the committed outcome. Its reported paths are never authoritative.
type ReflectionWorker interface {
	Reflect(context.Context, IncidentClosure, IncidentWorkspace, *contracts.OutcomeRecord, string, string, ReflectionFeedback) (ReflectionDecision, error)
}

// ReflectionFeedback is Go's retry state for one reflection dispatch. Attempt
// is 1-based; after a broker rejection Diagnostics are that rejection's typed
// validator findings.
type ReflectionFeedback struct {
	DispatchAt  time.Time
	Attempt     uint32
	Diagnostics []*contracts.MemoryDiagnostic
	// Changes is the closing turn's change list (ClosingChangeLines), rendered by Go from the recording.
	Changes []string
}

type ReflectionDecision struct {
	LearningDecision string
	NoChangeReason   string
	DeclineReason    string
	PlaybookIDs      []string
	Error            string
	FailureReason    string
	SDKGaps          []*contracts.SdkGap
	Usage            *UsageMetrics
}

type ReflectionWorkerFunc func(context.Context, IncidentClosure, IncidentWorkspace, *contracts.OutcomeRecord, string, string, ReflectionFeedback) (ReflectionDecision, error)

func (f ReflectionWorkerFunc) Reflect(ctx context.Context, closure IncidentClosure, workspace IncidentWorkspace, outcome *contracts.OutcomeRecord, proposalCommit, outcomeCommit string, feedback ReflectionFeedback) (ReflectionDecision, error) {
	return f(ctx, closure, workspace, outcome, proposalCommit, outcomeCommit, feedback)
}

// NativeIncidentBroker is the restartable Go closure coordinator. It is only
// safe to select when a full OutcomeDeriver and ReflectionWorker are configured;
// no partial closure can be acknowledged.
type NativeIncidentBroker struct {
	// LiveCheck runs a closing turn's new playbook checks on the live cluster, read only, as part of its memory check; nil skips it.
	LiveCheck   LivePlaybookCheck
	Replay      string
	CodePath    CodePathConfig
	ShellReader shellpath.Reader

	Now              func() time.Time
	Repository       *broker.Broker
	LedgerRoot       string
	Deriver          OutcomeDeriver
	Reflector        ReflectionWorker
	ResponderBackend string
	ResponderModel   string
	SessionRoot      string
	SessionRetention time.Duration
	PhaseLog         io.Writer
	ForceReflection  bool
	FrozenMemory     bool
	Programs         program.ProgramRegistry

	// Repairs accepts the responder's source repair: a change to deployment
	// inputs is deployed and verified by the trusted Deployer first. A
	// configuration that cannot deploy declares PlainPublication; nil refuses
	// a deployment-input repair (held, ErrRepairerRequired names why).
	Repairs SourceRepairer

	// Cleaner asks the responder's session, after Recovered and before the source repair is accepted, to keep or
	// remove the app edits it left uncaptured, up to CleanupTurns times (response.cleanup_turns).
	Cleaner LeftoverCleaner
	// Recording is agent.recording: when false the closing turn carries no recorded changes and learns on any
	// success closure (ClosingLearns).
	Recording bool
	// PageOnly is response.page_only: the responder is a plain agent, so no closing, cleanup or learning turn runs.
	PageOnly bool
	// ClosingTurnOff is learning.closing_turn off: a closure commits its outcome as usual, but requires no
	// reflection (ClosingTurnOffReason), so no closing turn, cleanup turn or corpus capture follows its
	// acknowledgment; a committed source repair is still published.
	ClosingTurnOff bool
	CleanupTurns   int

	// SourceGate is the controller's view of its own activity, read before a
	// source deploy that runs after the closure. Nil is never busy.
	SourceGate *SourceGate
	// HeadHolds keeps the branch heads the cluster refused; nil disables the
	// head poll.
	HeadHolds lifecycle.HeadHolds
	// HeadPollInterval is source.poll_interval: how often the head poll looks.
	HeadPollInterval time.Duration
}

type ControllerRolloutExpectation struct {
	IncidentID                string
	ReflectionCommit          string
	BeforeDetectorFingerprint string
	AfterDetectorFingerprint  string
}

// ControllerRolloutReceipt comes from trusted installation code after build
// and observation of the restarted controller's detector revision.
type ControllerRolloutReceipt struct {
	Expectation                 ControllerRolloutExpectation
	BuildArtifact               string
	ControllerRevision          string
	ObservedDetectorFingerprint string
	Success                     bool
	VerifiedAt                  time.Time
}

// ControllerRolloutHandoff is durable evidence for the supervisor to restart
// from an accepted detector revision before acknowledging a closure.
type ControllerRolloutHandoff struct {
	Expectation ControllerRolloutExpectation
	Receipt     ClosureReceipt
}

// ClosureIdentityError reports a closure whose contents differ from the frozen
// closure the broker already stored for the incident. The controller hands the
// broker its durable frozen closure, so a retry cannot change the comparison.
type ClosureIdentityError struct {
	IncidentID string
	// Fields names the top-level IncidentClosure fields that differ.
	Fields []string
}

func (e *ClosureIdentityError) Error() string {
	return fmt.Sprintf("closure differs from persisted broker evidence in %s", strings.Join(e.Fields, ", "))
}

func (e *ClosureIdentityError) NonRetryable() bool { return true }

func differingFields(stored, projected proto.Message) []string {
	left, right := stored.ProtoReflect(), projected.ProtoReflect()
	fields := left.Descriptor().Fields()
	var names []string
	for index := 0; index < fields.Len(); index++ {
		field := fields.Get(index)
		only := func(message protoreflect.Message) proto.Message {
			copy := message.Type().New()
			if message.Has(field) {
				copy.Set(field, message.Get(field))
			}
			return copy.Interface()
		}
		if !proto.Equal(only(left), only(right)) {
			names = append(names, string(field.Name()))
		}
	}
	return names
}

type closurePhaseContextKey struct{}

func recordClosurePhase(ctx context.Context, phase string) error {
	observe, _ := ctx.Value(closurePhaseContextKey{}).(func(string) error)
	if observe != nil {
		return observe(phase)
	}
	return nil
}

func (n NativeIncidentBroker) recordPhase(ledger *contracts.BrokerLedger, phase string) error {
	if ledger.ClosurePhaseTimestamps == nil {
		ledger.ClosurePhaseTimestamps = make(map[string]*timestamppb.Timestamp)
	}
	if _, recorded := ledger.ClosurePhaseTimestamps[phase]; recorded {
		return nil
	}
	at := n.clock()
	ledger.ClosurePhaseTimestamps[phase] = contractTimestamp(at)
	if err := n.saveLedger(ledger); err != nil {
		return err
	}
	if n.PhaseLog != nil {
		_ = json.NewEncoder(n.PhaseLog).Encode(map[string]any{"incident_id": ledger.IncidentId, "closure_phase": phase, "at": at})
	}
	return nil
}

func (n NativeIncidentBroker) PrepareIncident(ctx context.Context, incidentID string) (IncidentWorkspace, error) {
	if n.Repository == nil {
		return IncidentWorkspace{}, errors.New("Go repository broker is not configured")
	}
	proposal, err := n.Repository.CreateProposal(ctx, incidentID)
	if err != nil {
		return IncidentWorkspace{}, err
	}
	return IncidentWorkspace{IncidentID: incidentID, Worktree: proposal.Path, BaseCommit: proposal.BaseCommit, CheckoutCommit: proposal.CheckoutBase}, nil
}

// PrepareIncidentAt keeps the incident's detector/program revision and its
// isolated memory checkout together, independently of peer publications.
func (n NativeIncidentBroker) PrepareIncidentAt(ctx context.Context, incidentID, base string) (IncidentWorkspace, error) {
	if n.Repository == nil {
		return IncidentWorkspace{}, errors.New("Go repository broker is not configured")
	}
	proposal, err := n.Repository.CreateProposalAt(ctx, incidentID, base)
	if err != nil {
		return IncidentWorkspace{}, err
	}
	return IncidentWorkspace{IncidentID: incidentID, Worktree: proposal.Path, BaseCommit: proposal.BaseCommit, CheckoutCommit: proposal.CheckoutBase}, nil
}

func (n NativeIncidentBroker) ProcessClosure(ctx context.Context, closure IncidentClosure) (ClosureReceipt, error) {
	return n.processClosure(ctx, closure, nil)
}

// The command identity remains frozen. Current controller health is a separate
// outcome fact: it may withdraw recovery before any outcome has been accepted.
func (n NativeIncidentBroker) processUnverifiedClosure(ctx context.Context, closure IncidentClosure, observation closureHealthObservation) (ClosureReceipt, error) {
	if !closure.Frozen || observation.At.IsZero() || observation.At.Before(closure.VerifiedAt) {
		return ClosureReceipt{}, errors.New("unverified closure requires a fresh controller observation of a frozen command")
	}
	return n.processClosure(ctx, closure, &observation)
}

func (n NativeIncidentBroker) processClosure(ctx context.Context, closure IncidentClosure, observation *closureHealthObservation) (ClosureReceipt, error) {
	if closure.Request.ExternalMessage != "" {
		if !n.FrozenMemory {
			return ClosureReceipt{}, errors.New("external completion requires private frozen evidence")
		}
		if len(closure.FinalDetectorStates) != 0 || closure.HealthClearedAt != nil || closure.VerifiedWhileResponderRunning || closure.UnconfirmedReason != contracts.ClosureUnconfirmedReason_CLOSURE_UNCONFIRMED_REASON_EXTERNAL_COMPLETION {
			return ClosureReceipt{}, errors.New("external completion cannot assert independent detector health")
		}
	}
	if n.FrozenMemory && n.ForceReflection {
		return ClosureReceipt{}, errors.New("frozen memory conflicts with force reflection")
	}
	if n.Repository == nil || n.Deriver == nil || n.ResponderBackend == "" || n.ResponderModel == "" {
		return ClosureReceipt{}, errors.New("native broker requires repository, outcome deriver, and responder identity")
	}
	if err := validateIncidentRequest(closure.Request); err != nil {
		return ClosureReceipt{}, fmt.Errorf("invalid closure request: %w", err)
	}
	if closure.Result != nil {
		if err := validateIncidentResultFor(*closure.Result, closure.Request); err != nil {
			return ClosureReceipt{}, fmt.Errorf("invalid responder result: %w", err)
		}
	}
	var receipt ClosureReceipt
	err := n.withLock(func() error {
		id := closure.Request.IncidentID
		ledger, err := n.readLedger(id)
		if err != nil {
			return err
		}
		if ledger.FrozenMemory != nil && ledger.GetFrozenMemory() != n.FrozenMemory {
			return errors.New("closure memory policy differs from durable broker state")
		}
		policy := n.FrozenMemory
		ledger.FrozenMemory = &policy
		if err := n.recordPhase(ledger, "closure_start"); err != nil {
			return err
		}
		ctx = context.WithValue(ctx, closurePhaseContextKey{}, func(phase string) error { return n.recordPhase(ledger, phase) })
		projected, err := incidentClosureContract(closure)
		if err != nil {
			return fmt.Errorf("project closure: %w", err)
		}
		if ledger.Closure != nil && !proto.Equal(ledger.Closure, projected) {
			return &ClosureIdentityError{IncidentID: id, Fields: differingFields(ledger.Closure, projected)}
		}
		prepared, err := n.Repository.ProposalInfo(id, broker.ProposalPhase)
		// A reinstall over a running install reseeds the worktree root (and a
		// lost volume loses it) while the controller state keeps the incident
		// open: the closure records the lost checkout and still commits the
		// outcome, never a retry that can only fail.
		lost := errors.Is(err, os.ErrNotExist)
		if err != nil && !lost && ledger.Receipt == nil {
			return fmt.Errorf("read prepared proposal: %w", err)
		}
		if err == nil && (closure.Request.RepositoryWorktree != prepared.Path || closure.Request.RepositoryBaseCommit != prepared.BaseCommit) {
			return errors.New("closure workspace does not match broker-prepared proposal")
		}
		if lost && ledger.Receipt == nil && ledger.SourceRepair == "" && ledger.ProposalCommit == "" {
			ledger.SourceRepair, ledger.SourceDetail = sourceNone, proposalLostDetail
			if err := n.recordPhase(ledger, proposalLostReason); err != nil {
				return err
			}
		}
		if ledger.Closure == nil {
			ledger.Closure = projected
			if closure.Result != nil {
			}
			if err := n.saveLedger(ledger); err != nil {
				return err
			}
		}
		if ledger.Receipt != nil {
			receipt = *closureReceiptState(ledger.Receipt)
			return nil
		}

		if ledger.GetFrozenMemory() {
			// Outcomes alter trust and prompts: retain evidence only in the private ledger.
			// The receipt names the unchanged accepted base, with no publication.
			if ledger.OutcomeDocument == nil {
				evidenceClosure := closure
				if observation != nil {
					evidenceClosure = observation.withoutRecovery(closure)
				}
				derived, err := n.Deriver.Derive(ctx, evidenceClosure, "", n.ResponderBackend, n.ResponderModel)
				if err != nil {
					return fmt.Errorf("derive private outcome: %w", err)
				}
				if derived.Record == nil || derived.Record.GetIncidentId() != id {
					return errors.New("outcome deriver returned invalid private record")
				}
				ledger.OutcomeDocument = proto.Clone(derived.Record).(*contracts.OutcomeRecord)
				ledger.OutcomeDocument.CodePath = codePathContract(n.CodePath)
				ledger.OutcomeDocument.ReflectionSkipReason = "frozen_memory"
				if err := n.makeOutcomeStorable(ctx, ledger); err != nil {
					return err
				}
			}
			ledger.OutcomeCommit = closure.Request.RepositoryBaseCommit
			ledger.RequiresReflection = false
			ledger.ReflectionSkippedReason = "frozen_memory"
			receipt = ClosureReceipt{IncidentID: id, Worktree: closure.Request.RepositoryWorktree, BaseCommit: closure.Request.RepositoryBaseCommit, OutcomeCommit: closure.Request.RepositoryBaseCommit}
			data, err := wire.Canonical(ledger.OutcomeDocument)
			if err != nil {
				return err
			}
			digest := sha256.Sum256(append([]byte(id+"\x00"+receipt.BaseCommit+"\x00"), data...))
			receipt.AckToken = fmt.Sprintf("%x", digest)
			ledger.Receipt = closureReceiptContract(&receipt)
			return n.saveLedger(ledger)
		}
		if observation != nil && ledger.OutcomeCommit == "" {
			// Recover an accepted write before considering a new health fact.
			// A lost ledger acknowledgement never rewrites a historical outcome.
			if accepted, ok, err := n.Repository.AcceptedCommit(ctx, id, broker.OutcomePhase); err != nil {
				return err
			} else if ok {
				ledger.OutcomeCommit = accepted.Commit
			}
			if ledger.OutcomeCommit == "" {
				closure = observation.withoutRecovery(closure)
				ledger.OutcomeDocument = nil
			}
		}

		if ledger.SourceRepair == "" && ledger.ProposalCommit == "" {
			// The source a responder keeps is published after the closure is
			// acknowledged (publishSource): a repair that cannot deploy or is
			// held must never cost the incident its outcome. The closure only
			// records that one is owed.
			status, detail, err := n.planSourceRepair(ctx, id, (len(closure.FinalDetectorStates) > 0 || closure.HealthClearedAt != nil), closure.Request.RepairPolicy == "commit")
			if err != nil {
				return err
			}
			ledger.SourceRepair, ledger.SourceDetail = status, detail
			if status == sourcePending {
				if err := n.recordPhase(ledger, "source_repair_pending"); err != nil {
					return err
				}
			}
			if err := n.saveLedger(ledger); err != nil {
				return err
			}
		}

		if ledger.OutcomeDocument == nil {
			derived, err := n.Deriver.Derive(ctx, closure, ledger.ProposalCommit, n.ResponderBackend, n.ResponderModel)
			if err != nil {
				return fmt.Errorf("derive independent outcome: %w", err)
			}
			if derived.Record == nil || derived.Record.GetIncidentId() != id {
				return errors.New("outcome deriver returned an invalid typed record")
			}
			ledger.OutcomeDocument = proto.Clone(derived.Record).(*contracts.OutcomeRecord)
			ledger.OutcomeDocument.CodePath = codePathContract(n.CodePath)
			ledger.RequiresReflection = derived.RequiresReflection
			if n.SessionRoot != "" {
				capture, captureErr := memory.IncidentCorpusDir(n.SessionRoot, id)
				if captureErr == nil {
					validate.ObservedRepairOwners(ledger.OutcomeDocument, capture)
					validate.DropReplacedOwnedPods(ledger.OutcomeDocument, capture)
					ledger.OutcomeDocument.UndetectedCauses = validate.CaptureUndetectedCauses(ledger.OutcomeDocument, capture)
				}
			}
			// Every verified closure settles current evidence before committing its
			// authoritative outcome. Prior repair text is never an eligibility proof.
			if derived.Record.GetClassification() == "success" {
				ledger.OutcomeDocument.ReflectionEligibility = n.prepareCauseWork(ctx, ledger.OutcomeDocument, IncidentWorkspace{IncidentID: id, Worktree: closure.Request.RepositoryWorktree, BaseCommit: closure.Request.RepositoryBaseCommit})
				ledger.RequiresReflection = true
			} else {
				indices := partialRepairCauses(ledger.OutcomeDocument)
				ledger.RequiresReflection = len(indices) > 0 || hasResponderSession(closure) || stageOnlyClosure(closure)
				if ledger.RequiresReflection {
					eligibility := n.prepareCauseWork(ctx, ledger.OutcomeDocument, IncidentWorkspace{IncidentID: id, Worktree: closure.Request.RepositoryWorktree, BaseCommit: closure.Request.RepositoryBaseCommit})
					ledger.OutcomeDocument.ReflectionEligibility = partialReflectionEligibility(eligibility, indices, false)
					ledger.OutcomeDocument.ReflectionEligibility.Unassigned = unverifiedCauseWork(ledger.OutcomeDocument, indices)
				} else {
					ledger.ReflectionDecision = &contracts.ReflectionDecision{LearningDecision: "no_change", NoChangeReason: "no_session"}
				}
			}
			if !hasResponderSession(closure) && !stageOnlyClosure(closure) {
				ledger.OutcomeDocument.ReflectionSkipReason = "no_session"
			}
			if ledger.SourceDetail == proposalLostDetail && ledger.RequiresReflection {
				// The closing turn edits the incident's checkout, which is gone.
				ledger.RequiresReflection = false
				ledger.ReflectionSkippedReason = proposalLostReason
			}
			if n.ClosingTurnOff && ledger.RequiresReflection {
				// Decided with the outcome and persisted, so a restart never changes it. The outcome document
				// itself is the one a learning closure commits: only the ledger says why nothing follows it.
				ledger.RequiresReflection = false
				ledger.ReflectionSkippedReason = ClosingTurnOffReason
			}
			if err := n.makeOutcomeStorable(ctx, ledger); err != nil {
				return err
			}
			if err := n.saveLedger(ledger); err != nil {
				return err
			}
		}
		if ledger.OutcomeCommit == "" {
			// A ledger an earlier build saved can hold a document the store refuses.
			if err := n.makeOutcomeStorable(ctx, ledger); err != nil {
				return err
			}
			accepted, err := n.Repository.RecordOutcome(ctx, id, proto.Clone(ledger.OutcomeDocument).(*contracts.OutcomeRecord))
			if err != nil {
				return err
			}
			ledger.OutcomeCommit = accepted.Commit
			if err := n.recordPhase(ledger, "outcome_write"); err != nil {
				return err
			}
			if err := n.recordPhase(ledger, "broker_commit"); err != nil {
				return err
			}
			if err := n.saveLedger(ledger); err != nil {
				return err
			}
		}

		// The persisted decision prevents a restart from changing learning policy.
		// Reflection is queued behind the acknowledgment, whatever the outcome:
		// the controller handles one incident at a time, and a reflection run
		// inside the closure held it pending for the agent's whole run, so a
		// fault that started meanwhile went unanswered.
		if (ledger.RequiresReflection && !ledger.ReflectionProcessed) || ledger.SourceRepair == sourcePending {
			if !ledger.ReflectionQueued {
				ledger.ReflectionQueued = true
				ledger.ReflectionQueuedAt = contractTimestamp(n.clock())
				if err := n.recordPhase(ledger, "reflection_queued"); err != nil {
					return err
				}
			}
		}
		if ledger.OutcomeCommit == "" {
			return errors.New("closure has no authoritative outcome commit")
		}
		receipt = ClosureReceipt{
			IncidentID: id, Worktree: closure.Request.RepositoryWorktree,
			BaseCommit: closure.Request.RepositoryBaseCommit, ProposalCommit: ledger.ProposalCommit,
			OutcomeCommit: ledger.OutcomeCommit, ReflectionCommit: ledger.ReflectionCommit,
		}
		digest := sha256.Sum256([]byte(strings.Join([]string{id, receipt.ProposalCommit, receipt.OutcomeCommit, receipt.ReflectionCommit}, "\x00")))
		receipt.AckToken = fmt.Sprintf("%x", digest)
		ledger.Receipt = closureReceiptContract(&receipt)
		return n.saveLedger(ledger)
	})
	return receipt, err
}

// makeOutcomeStorable replaces the ledger's outcome document with one the
// broker's store accepts when only its agent text made the store refuse it
// (storableOutcome). Any other refusal is returned for the closure retry.
func (n NativeIncidentBroker) makeOutcomeStorable(ctx context.Context, ledger *contracts.BrokerLedger) error {
	storable, repaired, err := storableOutcome(ledger.GetOutcomeDocument())
	if err != nil {
		return err
	}
	if repaired {
		slog.WarnContext(ctx, "outcome_agent_text_repaired", "incident_id", ledger.GetIncidentId(), "note", storable.GetAgentFindings()[len(storable.GetAgentFindings())-1].GetStatement())
		ledger.OutcomeDocument = storable
	}
	return nil
}

// acceptSourceRepair accepts the responder's source repair through Repairs
// (shell detectors and frozen memory declare a PlainPublication). Without
// any repairer only a repair that changes no deployment input is published;
// one that does is held (ErrRepairerRequired names the reason), never an
// undeployed publication and never a retried error.
func (n NativeIncidentBroker) acceptSourceRepair(ctx context.Context, id string, paths []string) (SourceRepair, error) {
	if n.Repairs != nil {
		// SDO's own repair is rebased onto the branch head, so a head the
		// cluster refused must not be deployed under it: hold the repair too.
		if n.HeadHolds != nil {
			if change, needed, err := n.Repository.HeadToDeploy(ctx); err != nil {
				return SourceRepair{}, err
			} else if needed {
				if detail, held, err := n.HeadHolds.Held(ctx, change); err != nil {
					return SourceRepair{}, err
				} else if held {
					return SourceRepair{Held: "head_held: " + detail}, nil
				}
			}
		}
		return n.Repairs.Repair(ctx, id)
	}
	if slices.ContainsFunc(paths, func(p string) bool { return !layout.IsMemoryPath(p) }) {
		// A configuration without a repairer stays without one on every retry:
		// the typed hold is recorded once, never an error that is retried.
		return SourceRepair{Held: fmt.Sprintf("repairer_required: incident %s: %s", id, ErrRepairerRequired)}, nil
	}
	accepted, err := n.Repository.Publish(ctx, id, broker.Responder, broker.ProposalPhase)
	return SourceRepair{Commit: accepted.Commit}, err
}

// reflectLocked runs reflection and records its typed SDK gaps and rejections
// through the broker. Reflection follows the original outcome commit; these
// appends never change incident evidence or the commit that identifies the
// reflection task across restarts. Callers hold the broker lock.
func (n NativeIncidentBroker) reflectLocked(ctx context.Context, ledger *contracts.BrokerLedger) error {
	id := ledger.IncidentId
	reflectionPaths, err := n.processReflection(ctx, ledger)
	if err != nil {
		return err
	}
	if err := n.setRolloutExpectation(ctx, ledger, reflectionPaths); err != nil {
		return err
	}
	ledger.ReflectionProcessed = true
	if reason := ledger.GetReflectionDecision().GetFailureReason(); reflectionSkipReasons[reason] {
		// A transport limit or a worker killed for memory never decides closure: health already did. The skip is
		// typed and not retried.
		ledger.ReflectionSkippedReason = reason
	}
	var gaps []*contracts.SdkGap
	for _, decision := range ledger.GetReflectionResults() {
		gaps = append(gaps, decision.GetSdkGaps()...)
	}
	gaps = append(gaps, ledger.GetReflectionDecision().GetSdkGaps()...)
	if len(gaps) > 0 {
		if _, err := n.Repository.RecordSDKGaps(ctx, id, gaps); err != nil {
			return fmt.Errorf("record reflection SDK gaps: %w", err)
		}
	}
	if len(ledger.ReflectionRejections) > 0 {
		if _, err := n.Repository.RecordReflectionRejections(ctx, id, ledger.ReflectionRejections); err != nil {
			return fmt.Errorf("record reflection rejections: %w", err)
		}
	}
	return nil
}

// QueuedReflections lists acknowledged incidents whose queued reflection has
// not finished or whose accepted detector change awaits its controller
// rollout, oldest first. Ledger writes are atomic renames, so this reads
// without the broker lock that a running reflection holds.
func (n NativeIncidentBroker) QueuedReflections() ([]string, error) {
	entries, err := os.ReadDir(n.LedgerRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var queued []*contracts.BrokerLedger
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(n.LedgerRoot, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		ledger, err := parseLedger(path, data)
		if err != nil {
			return nil, fmt.Errorf("broker ledger %s: %w", entry.Name(), err)
		}
		if ledger.ReflectionQueued && ledger.Acknowledged && (!ledger.ReflectionProcessed || reflectionRolloutPending(ledger) || ledger.SourceRepair == sourcePending) {
			queued = append(queued, ledger)
		}
	}
	slices.SortFunc(queued, func(a, b *contracts.BrokerLedger) int {
		if c := a.GetReflectionQueuedAt().AsTime().Compare(b.GetReflectionQueuedAt().AsTime()); c != 0 {
			return c
		}
		return strings.Compare(a.IncidentId, b.IncidentId)
	})
	ids := make([]string, len(queued))
	for i, ledger := range queued {
		ids[i] = ledger.IncidentId
	}
	return ids, nil
}

// ProcessQueuedReflection runs one acknowledged incident's queued reflection
// under the broker lock, so memory publication stays serialized with every
// closure. It is idempotent: a finished or unqueued ledger is a no-op.
func (n NativeIncidentBroker) ProcessQueuedReflection(ctx context.Context, incidentID string) error {
	if n.FrozenMemory {
		return errors.New("frozen memory cannot resume queued learning")
	}
	sourceOwed, err := n.reflectQueued(ctx, incidentID)
	if err != nil || !sourceOwed {
		return err
	}
	// The agent is asked once more, before anything is deployed, to commit or
	// remove what it left (closing turn; it never fails the publication).
	n.cleanupBeforePublish(ctx, incidentID)
	// The source publication deploys and verifies for as long as a build and a
	// rollout take: it holds the ledger lock only to read and write the ledger.
	return n.publishSource(ctx, incidentID)
}

// reflectQueued runs the queued reflection, when one is owed, and reports
// whether a source publication is still owed.
func (n NativeIncidentBroker) reflectQueued(ctx context.Context, incidentID string) (sourceOwed bool, err error) {
	err = n.withLockReleasable(ctx, func(ctx context.Context) error {
		ledger, err := n.readLedger(incidentID)
		if err != nil {
			return err
		}
		if !ledger.ReflectionQueued || !ledger.Acknowledged {
			return nil
		}
		sourceOwed = ledger.SourceRepair == sourcePending
		if ledger.ReflectionProcessed || !ledger.RequiresReflection {
			return nil
		}
		if err := n.reflectLocked(ctx, ledger); err != nil {
			return err
		}
		if err := n.Repository.ReleaseProposal(incidentID, broker.ReflectionPhase); err != nil {
			return err
		}
		phase, err := n.reflectionResultPhase(ctx, ledger)
		if err != nil {
			return err
		}
		if err := n.recordPhase(ledger, phase); err != nil {
			return err
		}
		return n.saveLedger(ledger)
	})
	return sourceOwed, err
}

// reflectionResultPhase names what a finished reflection left on the accepted
// branch. "reflection_committed" is recorded only after the broker finds the
// reflection commit in accepted ancestry; a no-op or a decision Go turned into
// a failure (for example README-only learning without a verified repaired
// cause) publishes nothing and says so.
func (n NativeIncidentBroker) reflectionResultPhase(ctx context.Context, ledger *contracts.BrokerLedger) (string, error) {
	if commit := ledger.GetReflectionCommit(); commit != "" {
		if _, ok, err := n.Repository.AcceptedCommitAt(ctx, ledger.IncidentId, broker.ReflectionPhase, commit); err != nil {
			return "", err
		} else if !ok {
			return "", fmt.Errorf("reflection commit %s is not on the accepted branch", commit)
		}
		return "reflection_committed", nil
	}
	if ledger.GetReflectionDecision().GetLearningDecision() == "failed" {
		return "reflection_failed", nil
	}
	return "reflection_without_commit", nil
}

// QueuedReflectionRolloutPending reports whether an incident's queued
// reflection accepted a detector change that no restarted controller has
// recorded yet. Like QueuedReflections, it reads without the broker lock.
func (n NativeIncidentBroker) QueuedReflectionRolloutPending(incidentID string) (bool, error) {
	ledger, err := n.readLedger(incidentID)
	if err != nil {
		return false, err
	}
	return ledger.ReflectionQueued && reflectionRolloutPending(ledger), nil
}

// QueuedReflectionServingCommit is the accepted commit the host must serve for
// a queued incident's reflection: the accepted HEAD once the reflection
// committed (it contains the reflection and anything accepted after it, such as
// another incident's outcome), or "" when reflection published nothing.
// AcceptedHead is the accepted branch tip, which a closure's receipt can trail
// when the branch moved under an open incident.
func (n NativeIncidentBroker) AcceptedHead(ctx context.Context) (string, error) {
	if n.Repository == nil {
		return "", errors.New("native broker requires a repository")
	}
	return n.Repository.AcceptedHead(ctx)
}

func (n NativeIncidentBroker) QueuedReflectionServingCommit(ctx context.Context, incidentID string) (string, error) {
	ledger, err := n.readLedger(incidentID)
	if err != nil || ledger.GetReflectionCommit() == "" {
		return "", err
	}
	return n.Repository.AcceptedHead(ctx)
}

func reflectionRolloutPending(ledger *contracts.BrokerLedger) bool {
	return ledger.RolloutExpectation != nil && !successfulRollout(rolloutReceiptsState(ledger.RolloutReceipts))
}

// AbandonQueuedReflection ends a queued reflection whose retries are spent.
// The outcome commit stands; the ledger records why no reflection followed.
func (n NativeIncidentBroker) AbandonQueuedReflection(ctx context.Context, incidentID, reason string) error {
	return n.withLock(func() error {
		ledger, err := n.readLedger(incidentID)
		if err != nil {
			return err
		}
		if !ledger.ReflectionQueued || (ledger.ReflectionProcessed && ledger.SourceRepair != sourcePending) {
			return nil
		}
		if ledger.SourceRepair == sourcePending {
			// The publication is spent too: say so on the outcome, so a source
			// fix that never reached the branch is never silent.
			ledger.SourceRepair, ledger.SourceDetail = sourceHeld, "queued source publication abandoned: "+reason
			if _, err := n.Repository.RecordSourceRepair(ctx, incidentID, sourceRepairContract(ledger)); err != nil {
				return err
			}
			if err := n.Repository.ReleaseProposal(incidentID, broker.ProposalPhase); err != nil {
				return err
			}
		}
		ledger.ReflectionProcessed = true
		ledger.ReflectionSkippedReason = "queued_reflection_abandoned: " + reason
		if err := n.Repository.ReleaseProposal(incidentID, broker.ReflectionPhase); err != nil {
			return err
		}
		if err := n.recordPhase(ledger, "reflection_abandoned"); err != nil {
			return err
		}
		return n.saveLedger(ledger)
	})
}

// processReflection is a driver: durable pure transitions choose every effect,
// and the private adapter performs repository/worker/validator I/O.
func (n NativeIncidentBroker) processReflection(ctx context.Context, ledger *contracts.BrokerLedger) ([]string, error) {
	update := func(event lifecyclecore.ReflectionEvent) error {
		next, _ := lifecyclecore.StepReflection(ledger, event)
		if proto.Equal(next, ledger) {
			return nil
		}
		proto.Reset(ledger)
		proto.Merge(ledger, next)
		return n.saveLedger(ledger)
	}
	if err := update(lifecyclecore.ReflectionEvent{Kind: lifecyclecore.ReflectionBegin, MaxRetries: broker.MaxValidationRetries}); err != nil {
		return nil, err
	}
	driver := lifecycleio.ReflectionDriver{Repository: n.Repository, SessionRoot: n.SessionRoot, Now: n.clock, Phase: func(phase string) error { return n.recordPhase(ledger, phase) }, Reflect: func(ctx context.Context, effect lifecyclecore.ReflectionEffect) (*contracts.ReflectionDecision, error) {
		workspace := IncidentWorkspace{IncidentID: effect.IncidentID, Worktree: effect.Workspace.GetCheckoutPath(), BaseCommit: effect.Workspace.GetBaseCommit()}
		if n.PageOnly {
			return noLearningDecision(effect.Outcome.GetClassification(), false), nil
		}
		selected, err := NewCodePathRegistry().Resolve(n.CodePath)
		if err != nil {
			return nil, err
		}
		if selected.Selection.MemoryValidation != "go" {
			if closedShell := incidentClosureState(effect.Closure); hasResponderSession(closedShell) && !closingLearnsFor(effect.Outcome.GetClassification(), closedShell, effect.Outcome, n.Recording) {
				return noLearningDecision(effect.Outcome.GetClassification(), false), nil
			}
			if n.Reflector == nil {
				return nil, errors.New("shell learning requires a registered reflection worker")
			}
			var decision ReflectionDecision
			err = n.outsideLock(ctx, effect.IncidentID, func() (err error) {
				decision, err = n.Reflector.Reflect(ctx, incidentClosureState(effect.Closure), workspace, effect.Outcome, effect.ProposalCommit, effect.OutcomeCommit, ReflectionFeedback{Attempt: effect.Attempt, Diagnostics: effect.Diagnostics, DispatchAt: controllerTime(effect.DispatchAt)})
				return err
			})
			if err != nil {
				return nil, err
			}
			return logicalReflectionDecision(decision), nil
		}

		// A session is provenance, not new corrective evidence. The shared
		// broker check below proves that accepted memory explains every write.
		capturedProposals := false
		if effect.Attempt == 1 && effect.Outcome.GetClassification() == outcomeclass.Success {
			// Proposals become patches only after independently verified
			// recovery, in the reflection checkout, so the broker validates
			// them as responder patches.
			created, skipped, err := memory.CaptureSourceProposals(ctx, workspace.Worktree, effect.IncidentID, outcomeSourceProposals(effect.Outcome))
			if err != nil {
				return nil, err
			}
			for _, reason := range skipped {
				slog.Warn("source_proposal_not_captured", "incident", effect.IncidentID, "reason", reason)
			}
			capturedProposals = len(created) > 0
		}
		closed := closureWithRecordedActions(incidentClosureState(effect.Closure), effect.Outcome)
		noLearning := hasResponderSession(closed) && !closingLearnsFor(effect.Outcome.GetClassification(), closed, effect.Outcome, n.Recording)
		if !noLearning && effect.Attempt == 1 && !n.ForceReflection && !capturedProposals && coveredRepeatCandidate(effect.Outcome) {
			decision := &contracts.ReflectionDecision{LearningDecision: "no_change", NoChangeReason: "accepted_programs_no_new_evidence"}
			checkCtx := ctx
			if n.SessionRoot != "" {
				capture, err := memory.IncidentCorpusDir(n.SessionRoot, effect.IncidentID)
				if err != nil {
					return nil, err
				}
				checkCtx = validate.WithCaptureSource(checkCtx, capture, effect.IncidentID)
			}
			report, err := n.Repository.CheckReflection(checkCtx, effect.IncidentID, decision)
			if err == nil && len(report.GetDiagnostics()) == 0 {
				return decision, nil
			}
			// A failed probe preserves the ordinary learning/correction path. It
			// cannot turn unavailable evidence or a hand repair into a no-op.
		}

		if effect.Outcome.GetClassification() != outcomeclass.Success {
			effect.Outcome = partialReflectionOutcome(effect.Outcome)
			trimPartialReflectionClosure(effect.Closure, effect.Outcome)
		}
		eligibility := &contracts.ReflectionEligibility{}
		if effect.Outcome.GetReflectionEligibility() != nil {
			proto.Merge(eligibility, effect.Outcome.GetReflectionEligibility())
		}
		positive, negative := settledProgramCases(eligibility)
		origins := settledCaptureOrigins(eligibility)
		capture := ""
		if n.Replay != "off" && n.SessionRoot != "" {
			capture, _ = memory.IncidentCorpusDir(n.SessionRoot, effect.IncidentID)
		}
		prepared := false
		negativePrepared := false
		if n.Replay != "off" && len(positive) > 0 {
			if capture != "" {
				paths, err := memory.RecordCorpus(workspace.Worktree, capture, effect.IncidentID, positive, origins, outcomeCaseContext(effect.Outcome))
				if err != nil {
					slog.Warn("corpus_case_not_recorded", "incident", effect.IncidentID, "playbooks", slices.Sorted(maps.Keys(positive)), "reason", err.Error())
				}
				prepared = err == nil && len(paths) > 0
			}
		}
		if capture != "" && len(negative) > 0 {
			paths, err := memory.RecordFixedNoMatchCorpus(workspace.Worktree, capture, effect.IncidentID, negative, origins)
			if err != nil {
				return nil, err
			}
			negativePrepared = len(paths) > 0
		}
		if !hasResponderSession(closed) {
			// No agent ran, so there is no session to ask: what Go settled above is the whole record.
			if prepared || negativePrepared || capturedProposals {
				return &contracts.ReflectionDecision{LearningDecision: "updated"}, nil
			}
			return &contracts.ReflectionDecision{LearningDecision: "no_change", NoChangeReason: "no_session"}, nil
		}
		if noLearning {
			// The closing turn only cleans up (it ran with the closure): an escalated, failed or unconfirmed close
			// teaches nothing, and neither does a success that holds only restores. Files Go wrote stay published.
			return noLearningDecision(effect.Outcome.GetClassification(), prepared || negativePrepared || capturedProposals), nil
		}
		if n.Reflector == nil {
			return nil, errors.New("closing turn requires a registered reflection worker")
		}
		var decision ReflectionDecision
		err = n.outsideLock(ctx, effect.IncidentID, func() (err error) {
			decision, err = n.Reflector.Reflect(ctx, closed, workspace, effect.Outcome, effect.ProposalCommit, effect.OutcomeCommit, ReflectionFeedback{Attempt: effect.Attempt, Diagnostics: effect.Diagnostics, DispatchAt: controllerTime(effect.DispatchAt), Changes: n.closingChangeLines(closed)})
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("reflection worker: %w", err)
		}
		if prepared {
			if _, err := memory.RecordCorpus(workspace.Worktree, capture, effect.IncidentID, positive, origins, outcomeCaseContext(effect.Outcome)); err != nil {
				return nil, err
			}
		}
		if capture != "" && n.Replay != "off" {
			ownIncident := func(ctx context.Context) ([]*contracts.MemoryDiagnostic, error) {
				report, err := n.Repository.CheckReflection(validate.WithCaptureSource(ctx, capture, effect.IncidentID), effect.IncidentID, logicalReflectionDecision(decision))
				return report.GetCoverageGaps(), err
			}
			recordNewPlaybookCases(ctx, workspace, capture, effect.IncidentID, outcomeCaseContext(effect.Outcome), origins, ownIncident)
		}
		// Keep Go-owned negative evidence even if the agent deleted or relabeled it.
		if capture != "" && len(negative) > 0 {
			if _, err := memory.RecordFixedNoMatchCorpus(workspace.Worktree, capture, effect.IncidentID, negative, origins); err != nil {
				return nil, err
			}
		}
		return logicalReflectionDecision(decision), nil
	}}
	for {
		_, effects := lifecyclecore.StepReflection(ledger, lifecyclecore.ReflectionEvent{Kind: lifecyclecore.ReflectionDrive})
		if len(effects) == 0 {
			return append([]string(nil), ledger.GetReflectionPaths()...), nil
		}
		event, err := driver.Execute(ctx, effects[0])
		if err != nil {
			return nil, err
		}
		if err := update(event); err != nil {
			return nil, err
		}
	}
}

// recordNewPlaybookCases writes the first corpus case of every playbook the
// closing turn introduced, from the incident's own capture: the incident the
// playbook was written for is its first replay case. Only role-less playbooks
// (the kind a closing turn writes) have bindings Go knows; one that declares
// parameters gets none rather than a wrong case. A case that cannot be
// recorded is logged with its reason, never dropped silently.
//
// When alerts joined the incident, a playbook may be for a fault that started
// later and shows only in the capture its alert joined in. Its case then comes
// from the capture its own-incident replay matched, which the shared check
// reports (normally the attestation of the session's own memory check); a
// playbook without a match keeps the opening capture.
func recordNewPlaybookCases(ctx context.Context, workspace IncidentWorkspace, capture, incidentID string, caseContext memory.CaseContext, origins map[string]string, ownIncident func(context.Context) ([]*contracts.MemoryDiagnostic, error)) {
	fresh, err := memory.NewPlaybooks(ctx, workspace.Worktree, workspace.BaseCommit)
	if err != nil {
		slog.Warn("corpus_case_not_recorded", "incident", incidentID, "reason", "cannot tell which playbooks are new: "+err.Error())
		return
	}
	if len(fresh) > 0 && ownIncident != nil && len(sdktest.JoinCapturePhases(capture)) > 0 {
		notes, err := ownIncident(ctx)
		if err != nil {
			slog.Warn("corpus_case_capture_unknown", "incident", incidentID, "reason", "own-incident replay unavailable, cases use the opening capture: "+err.Error())
		}
		origins = maps.Clone(origins)
		if origins == nil {
			origins = map[string]string{}
		}
		addOwnIncidentOrigins(origins, fresh, notes)
	}
	recordFirstCases(workspace.Worktree, fresh, capture, incidentID, caseContext, origins)
}

// addOwnIncidentOrigins sets each new playbook's case capture to the one its
// own-incident replay matched in, unless an origin is already known.
func addOwnIncidentOrigins(origins map[string]string, ids []string, notes []*contracts.MemoryDiagnostic) {
	for _, note := range notes {
		id, phase, ok := validate.OwnIncidentMatchCapture(note.GetRule(), note.GetPath(), note.GetMessage())
		if !ok || !slices.Contains(ids, id) {
			continue
		}
		key := memory.CapturedInstanceKey(id, program.Bindings{})
		if _, known := origins[key]; !known {
			origins[key] = phase
		}
	}
}

// recordFirstCases writes one case per named role-less playbook.
func recordFirstCases(worktree string, ids []string, capture, incidentID string, caseContext memory.CaseContext, origins map[string]string) {
	for _, id := range ids {
		if roles := validate.PlaybookRoles(worktree, id); len(roles) > 0 {
			slog.Warn("corpus_case_not_recorded", "incident", incidentID, "playbook", id, "reason", "declares object roles "+strings.Join(roles, ", ")+"; the incident's bindings for them are unknown")
			continue
		}
		if _, err := memory.RecordCorpus(worktree, capture, incidentID, map[string][]program.Bindings{id: {{}}}, origins, caseContext); err != nil {
			slog.Warn("corpus_case_not_recorded", "incident", incidentID, "playbook", id, "reason", err.Error())
		}
	}
}

func (n NativeIncidentBroker) clock() time.Time {
	if n.Now != nil {
		return n.Now().UTC()
	}
	return lifecycleio.Now().UTC()
}

func (n NativeIncidentBroker) AcknowledgeClosure(_ context.Context, receipt ClosureReceipt) error {
	return n.withLock(func() error {
		ledger, err := n.readLedger(receipt.IncidentID)
		if err != nil {
			return err
		}
		if ledger.Receipt == nil || *closureReceiptState(ledger.Receipt) != receipt {
			return errors.New("closure receipt does not match durable broker state")
		}
		if ledger.RolloutExpectation != nil && !successfulRollout(rolloutReceiptsState(ledger.RolloutReceipts)) {
			return errors.New("controller rollout has not been independently verified")
		}
		// A source repair still owed is published from this checkout.
		if ledger.SourceRepair != sourcePending {
			if err := n.Repository.ReleaseProposal(receipt.IncidentID, broker.ProposalPhase); err != nil {
				return err
			}
		}
		if !ledger.ReflectionQueued || ledger.ReflectionProcessed {
			if err := n.Repository.ReleaseProposal(receipt.IncidentID, broker.ReflectionPhase); err != nil {
				return err
			}
		}
		if err := n.recordPhase(ledger, "closure_ack"); err != nil {
			return err
		}
		ledger.Acknowledged = true
		if ledger.AcknowledgedAt == nil {
			ledger.AcknowledgedAt = contractTimestamp(n.clock())
		}
		if err := n.saveLedger(ledger); err != nil {
			return err
		}
		return nil
	})
}

const DefaultSessionRetention = 7 * 24 * time.Hour

// PruneIncidentSessions removes only acknowledged sessions whose durable
// acknowledgment is older than the configured retention window. Open incidents
// retain their private session data for restart and reflection recovery.
func (n NativeIncidentBroker) PruneIncidentSessions(now time.Time) error {
	if n.SessionRoot == "" {
		return nil
	}
	retention := n.SessionRetention
	if retention <= 0 {
		retention = DefaultSessionRetention
	}
	return n.withLock(func() error {
		entries, err := os.ReadDir(n.LedgerRoot)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".json") || !entry.Type().IsRegular() {
				continue
			}
			path := filepath.Join(n.LedgerRoot, entry.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			ledger, err := parseLedger(path, data)
			if err != nil {
				return fmt.Errorf("read session retention ledger %s: %w", entry.Name(), err)
			}
			if ledger.IncidentId == "" || filepath.Base(n.ledgerPath(ledger.IncidentId)) != entry.Name() {
				return fmt.Errorf("session retention ledger %s has mismatched identity", entry.Name())
			}
			// A queued reflection still resumes the session it would delete.
			queued := ledger.ReflectionQueued && (!ledger.ReflectionProcessed || ledger.SourceRepair == sourcePending)
			if ledger.Acknowledged && !queued && ledger.AcknowledgedAt != nil && !now.Before(ledger.AcknowledgedAt.AsTime().Add(retention)) {
				if err := memory.RemoveIncidentSession(n.SessionRoot, ledger.IncidentId); err != nil {
					return fmt.Errorf("prune session for %s: %w", ledger.IncidentId, err)
				}
			}
		}
		return nil
	})
}

func (n NativeIncidentBroker) setRolloutExpectation(ctx context.Context, ledger *contracts.BrokerLedger, paths []string) error {
	if ledger.ReflectionCommit == "" {
		return nil
	}
	selected, err := NewCodePathRegistryWithDependencies(CodePathDependencies{
		RebuildController: func(ctx context.Context, _ string) error { return n.prepareControllerRollout(ctx, ledger, paths) },
		PullAcceptedCommit: func(ctx context.Context, commit string) error {
			if ledger.ClosurePhaseTimestamps["shell_runner_activated"] != nil {
				return nil
			}
			if n.ShellReader == nil {
				return errors.New("shell runner activation reader is required")
			}
			bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			at, err := shellpath.AwaitActivation(bounded, n.ShellReader, commit)
			if err != nil {
				return err
			}
			if ledger.ClosurePhaseTimestamps == nil {
				ledger.ClosurePhaseTimestamps = map[string]*timestamppb.Timestamp{}
			}
			ledger.ClosurePhaseTimestamps["shell_runner_activated"] = timestamppb.New(at)
			return n.saveLedger(ledger)
		},
	}).Resolve(n.CodePath)
	if err != nil {
		return err
	}
	return selected.Activation.Activate(ctx, ledger.ReflectionCommit)
}
func (n NativeIncidentBroker) prepareControllerRollout(ctx context.Context, ledger *contracts.BrokerLedger, paths []string) error {
	required, err := n.Repository.RequiresControllerRollout(ctx, ledger.OutcomeCommit, ledger.ReflectionCommit, paths)
	if err != nil {
		return err
	}
	if !required {
		return nil
	}
	if ledger.OutcomeCommit == "" || ledger.ReflectionCommit == "" {
		return errors.New("controller rollout requires outcome and reflection commits")
	}
	before, err := n.Repository.DiagnosticsFingerprint(ctx, ledger.OutcomeCommit)
	if err != nil {
		return err
	}
	after, err := n.Repository.DiagnosticsFingerprint(ctx, ledger.ReflectionCommit)
	if err != nil {
		return err
	}
	if before == after {
		return errors.New("detector update did not change diagnostics tree")
	}
	expected := ControllerRolloutExpectation{IncidentID: ledger.IncidentId, ReflectionCommit: ledger.ReflectionCommit, BeforeDetectorFingerprint: before, AfterDetectorFingerprint: after}
	if ledger.RolloutExpectation != nil && *rolloutExpectationState(ledger.RolloutExpectation) != expected {
		return errors.New("durable controller rollout expectation changed")
	}
	ledger.RolloutExpectation = rolloutExpectationContract(&expected)
	return n.saveLedger(ledger)
}

// PendingControllerRollout reports an accepted detector change until its
// matching controller build and restart has been independently observed.
func (n NativeIncidentBroker) PendingControllerRollout(reflectionCommit string) (ControllerRolloutExpectation, bool, error) {
	var expected ControllerRolloutExpectation
	var pending bool
	err := n.withLock(func() error {
		entries, err := os.ReadDir(n.LedgerRoot)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			path := filepath.Join(n.LedgerRoot, entry.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			ledger, err := parseLedger(path, data)
			if err != nil {
				return err
			}
			if ledger.ReflectionCommit != reflectionCommit || ledger.RolloutExpectation == nil {
				continue
			}
			if pending {
				return errors.New("multiple incidents require the same reflection rollout")
			}
			if !successfulRollout(rolloutReceiptsState(ledger.RolloutReceipts)) {
				expected, pending = *rolloutExpectationState(ledger.RolloutExpectation), true
			}
		}
		return nil
	})
	return expected, pending, err
}

// RolloutPending is used by the controller effect pump before starting ACK.
// A pending rollout keeps the persisted receipt committed for restart replay.
func (n NativeIncidentBroker) RolloutPending(receipt ClosureReceipt) (bool, error) {
	if receipt.ReflectionCommit == "" {
		return false, nil
	}
	expectation, pending, err := n.PendingControllerRollout(receipt.ReflectionCommit)
	if err != nil || !pending {
		return pending, err
	}
	if expectation.IncidentID != receipt.IncidentID {
		return false, errors.New("rollout expectation belongs to another incident")
	}
	return true, nil
}

// PendingControllerRollouts survives the old controller process. A supervisor
// builds and launches the accepted revision; the new lease holder records a
// matching observation before the durable closure receipt can be acknowledged.
func (n NativeIncidentBroker) PendingControllerRollouts() ([]ControllerRolloutHandoff, error) {
	var handoffs []ControllerRolloutHandoff
	err := n.withLock(func() error {
		entries, err := os.ReadDir(n.LedgerRoot)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			path := filepath.Join(n.LedgerRoot, entry.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			ledger, err := parseLedger(path, data)
			if err != nil {
				return fmt.Errorf("broker ledger %s: %w", entry.Name(), err)
			}
			if ledger.IncidentId == "" || filepath.Base(n.ledgerPath(ledger.IncidentId)) != entry.Name() {
				return fmt.Errorf("broker ledger %s has mismatched identity", entry.Name())
			}
			if ledger.RolloutExpectation == nil || ledger.Receipt == nil || successfulRollout(rolloutReceiptsState(ledger.RolloutReceipts)) {
				continue
			}
			if ledger.RolloutExpectation.IncidentId != ledger.IncidentId || ledger.RolloutExpectation.ReflectionCommit != ledger.ReflectionCommit || ledger.Receipt.OutcomeCommit == "" || ledger.Receipt.AckToken == "" {
				return fmt.Errorf("broker ledger %s has incomplete rollout handoff", entry.Name())
			}
			handoffs = append(handoffs, ControllerRolloutHandoff{Expectation: *rolloutExpectationState(ledger.RolloutExpectation), Receipt: *closureReceiptState(ledger.Receipt)})
		}
		return nil
	})
	return handoffs, err
}

// RecordControllerRollout accepts a correlated observation from trusted
// installation code. Failed attempts remain pending; one success closes it.
func (n NativeIncidentBroker) RecordControllerRollout(receipt ControllerRolloutReceipt) error {
	return n.withLock(func() error {
		ledger, err := n.readLedger(receipt.Expectation.IncidentID)
		if err != nil {
			return err
		}
		if ledger.RolloutExpectation == nil || *rolloutExpectationState(ledger.RolloutExpectation) != receipt.Expectation {
			return errors.New("controller rollout receipt does not match accepted detector transition")
		}
		if receipt.VerifiedAt.IsZero() {
			return errors.New("controller rollout verification time is required")
		}
		if receipt.Success {
			// A later accepted revision carries its own diagnostics tree; the
			// trusted host activation has already verified it contains the reflection.
			exact := receipt.ControllerRevision == receipt.Expectation.ReflectionCommit
			if receipt.BuildArtifact == "" || receipt.ControllerRevision == "" || receipt.ObservedDetectorFingerprint == "" || (exact && receipt.ObservedDetectorFingerprint != receipt.Expectation.AfterDetectorFingerprint) {
				return errors.New("successful rollout lacks matching host artifact and activated detector fingerprint")
			}
			if !exact {
				fingerprint, fingerprintErr := n.Repository.DiagnosticsFingerprint(context.Background(), receipt.ControllerRevision)
				if fingerprintErr != nil || fingerprint != receipt.ObservedDetectorFingerprint {
					return errors.New("successful rollout revision is not an accepted commit with the activated detector fingerprint")
				}
			}
			if successfulRollout(rolloutReceiptsState(ledger.RolloutReceipts)) {
				return errors.New("controller rollout already succeeded")
			}
		}
		ledger.RolloutReceipts = append(ledger.RolloutReceipts, rolloutReceiptContract(receipt))
		if receipt.Success {
			phase := "memory_host_activation"
			if err := n.recordPhase(ledger, phase); err != nil {
				return err
			}
			if err := n.recordPhase(ledger, "program_registry_rebuild"); err != nil {
				return err
			}
		}
		return n.saveLedger(ledger)
	})
}

func successfulRollout(receipts []ControllerRolloutReceipt) bool {
	for _, receipt := range receipts {
		if receipt.Success {
			return true
		}
	}
	return false
}

func (n NativeIncidentBroker) withLock(fn func() error) error {
	return n.withLockReleasable(context.Background(), func(context.Context) error { return fn() })
}

// heldBrokerLock is the broker lock a withLockReleasable caller holds; an
// agent turn under it gives it up for its duration (outsideLock).
type heldBrokerLock struct{ file *os.File }

type heldBrokerLockKey struct{}

// withLockReleasable is withLock whose fn may give the lock up around a long
// agent turn with outsideLock, through the context it receives.
func (n NativeIncidentBroker) withLockReleasable(ctx context.Context, fn func(context.Context) error) error {
	if n.Repository == nil || n.LedgerRoot == "" {
		return errors.New("native broker repository and ledger root are required")
	}
	if err := os.MkdirAll(n.LedgerRoot, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(n.LedgerRoot, "broker.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return fn(context.WithValue(ctx, heldBrokerLockKey{}, &heldBrokerLock{file: file}))
}

// outsideLock runs a queued closing turn's agent session without the broker
// lock, so the next incident's closure, acknowledgment and rollout records
// never wait for it. The turn edits only its own checkout. Its incident's
// ledger must be unchanged when the lock is taken back, or the reflection
// fails and is retried from the ledger. Without a releasable lock (a
// reflection inside a closure) it runs under the lock.
func (n NativeIncidentBroker) outsideLock(ctx context.Context, incidentID string, run func() error) error {
	held, _ := ctx.Value(heldBrokerLockKey{}).(*heldBrokerLock)
	if held == nil {
		return run()
	}
	before, err := n.readLedger(incidentID)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(held.file.Fd()), syscall.LOCK_UN); err != nil {
		return err
	}
	runErr := run()
	if err := syscall.Flock(int(held.file.Fd()), syscall.LOCK_EX); err != nil {
		return errors.Join(runErr, fmt.Errorf("retake the broker lock after the closing turn: %w", err))
	}
	after, err := n.readLedger(incidentID)
	if err != nil {
		return errors.Join(runErr, err)
	}
	if !proto.Equal(before, after) {
		return errors.Join(runErr, fmt.Errorf("the ledger of incident %s changed while its closing turn ran", incidentID))
	}
	return runErr
}

// parseLedger decodes the ProtoJSON ledger stored at path. A document that
// predates the ProtoJSON cutover fails with a message naming the file and the
// recovery step; there is deliberately no legacy decoder.
func parseLedger(path string, data []byte) (*contracts.BrokerLedger, error) {
	ledger := &contracts.BrokerLedger{}
	if err := wire.UnmarshalDurable(data, ledger); err != nil {
		if isPreCutoverFormat(err) {
			return nil, fmt.Errorf("broker ledger %s predates the ProtoJSON cutover and cannot be read (%v); archive or remove the ledger file, then restart the controller", path, err)
		}
		return nil, err
	}
	return ledger, nil
}

func (n NativeIncidentBroker) readLedger(incidentID string) (*contracts.BrokerLedger, error) {
	if strings.TrimSpace(incidentID) == "" {
		return nil, errors.New("incident ID is required")
	}
	data, err := os.ReadFile(n.ledgerPath(incidentID))
	if os.IsNotExist(err) {
		return &contracts.BrokerLedger{IncidentId: incidentID}, nil
	}
	if err != nil {
		return nil, err
	}
	ledger, err := parseLedger(n.ledgerPath(incidentID), data)
	if err != nil {
		return nil, fmt.Errorf("broker ledger: %w", err)
	}
	if ledger.IncidentId != incidentID {
		return nil, errors.New("broker ledger incident ID mismatch")
	}
	return ledger, nil
}

func (n NativeIncidentBroker) saveLedger(ledger *contracts.BrokerLedger) error {
	data, err := wire.Canonical(ledger)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(n.LedgerRoot, ".ledger-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), n.ledgerPath(ledger.IncidentId)); err != nil {
		return err
	}
	directory, err := os.Open(n.LedgerRoot)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func (n NativeIncidentBroker) ledgerPath(incidentID string) string {
	path, _ := broker.NativeLedgerFile(n.LedgerRoot, incidentID)
	return path
}

// committedClosureReceipt recovers the receipt of a closure whose proposal and
// outcome the broker already committed, authenticated against durable native
// evidence and broker Git attribution. ok is false when the closure is not
// fully committed yet.
func (n NativeIncidentBroker) committedClosureReceipt(ctx context.Context, closure IncidentClosure, receipt *ClosureReceipt) (recovered ClosureReceipt, ok bool, err error) {
	// Ledger writes use fsync + atomic rename, so this read needs no effect
	// lock: another incident's reflection may own that lock while its Job runs,
	// and the controller's closure check must not wait for the worker.
	err = func() error {
		if n.Repository == nil || closure.Request.IncidentID == "" {
			return nil
		}
		ledger, err := n.readLedger(closure.Request.IncidentID)
		if err != nil {
			return err
		}
		projected, err := incidentClosureContract(closure)
		if err != nil {
			return err
		}
		stored := closureReceiptState(ledger.Receipt)
		if stored == nil || stored.IncidentID != closure.Request.IncidentID || stored.BaseCommit != closure.Request.RepositoryBaseCommit || (!ledger.GetFrozenMemory() && stored.ProposalCommit == "") || stored.OutcomeCommit == "" || stored.AckToken == "" || !proto.Equal(ledger.Closure, projected) || ledger.OutcomeDocument == nil || (len(closure.FinalDetectorStates) == 0 && closure.HealthClearedAt == nil && closure.Request.ExternalMessage == "") {
			return nil
		}
		if ledger.GetFrozenMemory() {
			if !n.FrozenMemory || (receipt != nil && *receipt != *stored) {
				return nil
			}
			recovered, ok = *stored, true
			return nil
		}
		if receipt != nil && *receipt != *stored {
			return nil
		}
		if ledger.ProposalCommit != stored.ProposalCommit || ledger.OutcomeCommit != stored.OutcomeCommit {
			return nil
		}
		for phase, commit := range map[broker.Phase]string{broker.ProposalPhase: stored.ProposalCommit, broker.OutcomePhase: stored.OutcomeCommit} {
			accepted, found, err := n.Repository.AcceptedCommit(ctx, stored.IncidentID, phase)
			if err != nil {
				return err
			}
			if !found || accepted.Commit != commit {
				return nil
			}
		}
		recovered, ok = *stored, true
		return nil
	}()
	return recovered, ok, err
}

// committedOutcomeClosure authenticates a historical outcome before allowing
// restart to resume reflection/receipt work. Exact frozen evidence and the
// broker's accepted Git commit are both required; no receipt is needed yet.
func (n NativeIncidentBroker) committedOutcomeClosure(ctx context.Context, closure IncidentClosure, receipt *ClosureReceipt) (bool, error) {
	if n.Repository == nil || closure.Request.IncidentID == "" {
		return false, nil
	}
	// Ledger writes use fsync + atomic rename. Read the immutable accepted
	// outcome checkpoint without the effect lock: reflection may still own that
	// lock while its Job runs, and health checks must not wait for the worker.
	ledger, err := n.readLedger(closure.Request.IncidentID)
	if err != nil {
		return false, err
	}
	projected, err := incidentClosureContract(closure)
	if err != nil {
		return false, err
	}
	if ledger.OutcomeDocument == nil || ledger.OutcomeDocument.GetIncidentId() != closure.Request.IncidentID || !proto.Equal(ledger.Closure, projected) {
		return false, nil
	}
	if receipt != nil && (ledger.Receipt == nil || !proto.Equal(ledger.Receipt, closureReceiptContract(receipt))) {
		return false, nil
	}
	if ledger.GetFrozenMemory() {
		return n.FrozenMemory && ledger.Receipt != nil && ledger.Receipt.OutcomeCommit == closure.Request.RepositoryBaseCommit, nil
	}
	if ledger.ReflectionProcessed && ledger.Receipt == nil {
		return false, nil
	}
	accepted := false
	if ledger.OutcomeCommit != "" {
		_, accepted, err = n.Repository.AcceptedCommitAt(ctx, closure.Request.IncidentID, broker.OutcomePhase, ledger.OutcomeCommit)
	} else {
		// Git acceptance can survive a crash before its ledger marker is saved.
		_, accepted, err = n.Repository.AcceptedCommit(ctx, closure.Request.IncidentID, broker.OutcomePhase)
	}
	if err != nil || !accepted {
		return accepted, err
	}
	return true, nil
}

func logicalReflectionDecision(decision ReflectionDecision) *contracts.ReflectionDecision {
	result := &contracts.ReflectionDecision{DeclineReason: decision.DeclineReason, LearningDecision: decision.LearningDecision, NoChangeReason: decision.NoChangeReason, Error: decision.Error, FailureReason: decision.FailureReason, SdkGaps: decision.SDKGaps, PlaybookIds: decision.PlaybookIDs}
	if decision.Usage != nil {
		result.Usage = proto.Clone(decision.Usage).(*contracts.UsageMetrics)
	}
	return result
}
