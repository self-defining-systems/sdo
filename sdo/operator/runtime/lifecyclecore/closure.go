// Package lifecyclecore owns pure lifecycle transitions. The runtime driver
// supplies events and executes returned values; this package cannot perform I/O.
package lifecyclecore

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
)

type EventKind uint8

const (
	Begin EventKind = iota + 1
	Drive
	Rejected
	Committed
	Acknowledged
	AcknowledgmentRejected
	Canceled
	Restart
	ArchivesPersisted
	AgentTimeout
	Superseded
	ResponseExpired
	// Unconfirmed ends a closure-time recheck whose observation stayed
	// incomplete or unavailable until its bound. The verified closure stays
	// pending and commits unverified with a typed reason; never superseded.
	Unconfirmed
	// ObserverDenied ends a closure whose recheck was denied its observation
	// scope. It fails terminally with a typed reason; the repair is not
	// contradicted, so it is never recorded as superseded.
	ObserverDenied
	// OwnerLost ends an incident whose work no longer has a live owner (no
	// responder execution, no closure begun) past its durable bound.
	OwnerLost
	// PersistenceInvalid replaces an uncommitted closure's invalid evidence with
	// a validated failed closure. It never begins one: an incident without a
	// pending closure stays open. An accepted receipt is never replayed.
	PersistenceInvalid
	// Freeze folds the closure-time recheck's notes into the pending closure
	// once, before its first broker attempt. The frozen closure is the
	// incident's terminal identity; no later event rewrites its contents.
	Freeze
	// Reobserve returns an unpublished closure to its original incident budget.
	Reobserve
	// Reset ends an open incident because an operator reset the controller
	// between problems (sdo-operator incidents reset). It is archived as a
	// failed closure: no outcome, no learning credit.
	Reset
	// Preempted ends a closure the broker refused and that waits for its next
	// retry, because a new incident is ready to open. A retry never holds
	// detection: the closure is archived as failed with its evidence, as an
	// exhausted one is. A closure being processed, or committed, is never
	// preempted.
	Preempted
)

type RetryPolicy struct {
	MaxAttempts    int32
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

type Event struct {
	Kind                EventKind
	At                  time.Time
	EffectID            string
	Closure             *contracts.IncidentClosure
	Receipt             *contracts.ClosureReceipt
	Error               string
	Policy              RetryPolicy
	ArchivedIncidentIDs []string
	NonRetryable        bool
	// UnconfirmedReason is required for Unconfirmed events.
	UnconfirmedReason contracts.ClosureUnconfirmedReason
	UnconfirmedStates []*contracts.DetectorEvaluation
	// SourceCheckNotes are the recheck's notes a Freeze event records.
	SourceCheckNotes []string
	// Verification is the recovered test a Freeze or Unconfirmed event
	// records on the pending closure.
	Verification *contracts.RecoveryVerification
}

type EffectKind uint8

const (
	ProcessClosure EffectKind = iota + 1
	AcknowledgeClosure
	// FreezeClosure asks the driver to recheck an unfrozen pending closure and
	// return a Freeze event. Only frozen closures reach ProcessClosure, so one
	// ProcessClosure identity always carries one payload.
	FreezeClosure
)

type Effect struct {
	Kind    EffectKind
	ID      string
	Closure *contracts.IncidentClosure
	Receipt *contracts.ClosureReceipt
}

// Identity is independent of retry time and process lifetime. Length prefixes
// avoid ambiguity even when an external incident ID contains separators.
func Identity(incident, acceptedCommit string, step EffectKind) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d:%s%d:%s:%d", len(incident), incident, len(acceptedCommit), acceptedCommit, step))))
}

// BlocksNext keeps terminal failure local to its incident. The failed closure
// remains available, and its archive outbox is saved before any new effect.
func BlocksNext(phase contracts.ClosureState, pending bool) bool {
	return phase == contracts.ClosureState_CLOSURE_STATE_COMMITTED || phase == contracts.ClosureState_CLOSURE_STATE_ACKNOWLEDGING || (pending && phase != contracts.ClosureState_CLOSURE_STATE_FAILED)
}

// Retrying reports a pending closure the broker refused that waits for its
// next attempt: the one closure state a new incident preempts.
func Retrying(state *contracts.ControllerState) bool {
	failure := state.GetClosureFailure()
	return state.GetPendingClosure() != nil && state.GetClosureState() == contracts.ClosureState_CLOSURE_STATE_PENDING &&
		failure != nil && !failure.GetPermanent() && failure.GetAttempts() > 0
}

// Step is the implementation, not a separate model of the driver. It owns
// closure retry/commit/ack decisions and preserves all unrelated state fields.
// Inputs are never mutated, including event payloads retained by a transition.
func Step(state *contracts.ControllerState, event Event) (*contracts.ControllerState, []Effect) {
	next := &contracts.ControllerState{}
	if state != nil {
		next = proto.Clone(state).(*contracts.ControllerState)
	}
	pending := next.GetPendingClosure()
	phase := next.GetClosureState()
	if event.Kind == PersistenceInvalid {
		if event.Closure == nil || event.Closure.GetStatePersistenceFailure() == nil ||
			event.Closure.GetRequest().GetIncidentId() == "" || pending.GetRequest().GetIncidentId() != event.Closure.GetRequest().GetIncidentId() || phase == contracts.ClosureState_CLOSURE_STATE_COMMITTED || phase == contracts.ClosureState_CLOSURE_STATE_ACKNOWLEDGING {
			return next, nil
		}
		next.PendingClosure = proto.Clone(event.Closure).(*contracts.IncidentClosure)
		next.ClosureState = contracts.ClosureState_CLOSURE_STATE_PENDING
		next.ClosureReceipt, next.ClosureFailure = nil, nil
		return next, nil
	}
	if event.Kind == Begin {
		if event.Closure == nil || event.Closure.GetRequest().GetIncidentId() == "" || BlocksNext(next.GetClosureState(), next.GetPendingClosure() != nil) {
			return next, nil
		}
		next.PendingClosure = proto.Clone(event.Closure).(*contracts.IncidentClosure)
		next.ClosureState = contracts.ClosureState_CLOSURE_STATE_PENDING
		next.ClosureReceipt, next.ClosureFailure = nil, nil
		return next, nil
	}
	if event.Kind == Restart {
		switch phase {
		case contracts.ClosureState_CLOSURE_STATE_UNSPECIFIED:
			if pending != nil {
				next.ClosureState = contracts.ClosureState_CLOSURE_STATE_PENDING
			}
		case contracts.ClosureState_CLOSURE_STATE_PROCESSING:
			next.ClosureState = contracts.ClosureState_CLOSURE_STATE_PENDING
		case contracts.ClosureState_CLOSURE_STATE_ACKNOWLEDGING:
			next.ClosureState = contracts.ClosureState_CLOSURE_STATE_COMMITTED
		}
		return next, nil
	}
	if event.Kind == Preempted {
		if !Retrying(next) {
			return next, nil
		}
		failure := next.ClosureFailure
		failure.Permanent, failure.NextAttemptAt = true, nil
		failure.Action = "a new incident opened while this closure waited to retry; closure evidence is archived per incident; inspect the broker ledger and failed-closure ConfigMap"
		next.ClosureState = contracts.ClosureState_CLOSURE_STATE_FAILED
		next.FailedClosures = append(next.FailedClosures, &contracts.FailedIncidentClosure{Closure: proto.Clone(pending).(*contracts.IncidentClosure), Failure: proto.Clone(failure).(*contracts.ClosureFailure)})
		return next, nil
	}
	if event.Kind == ArchivesPersisted {
		next.FailedClosures = slices.DeleteFunc(next.FailedClosures, func(record *contracts.FailedIncidentClosure) bool {
			return slices.Contains(event.ArchivedIncidentIDs, record.GetFailure().GetIncidentId())
		})
		return next, nil
	}
	if (event.Kind == ResponseExpired || event.Kind == OwnerLost || event.Kind == Reset) && phase != contracts.ClosureState_CLOSURE_STATE_PENDING && phase != contracts.ClosureState_CLOSURE_STATE_PROCESSING {
		return next, nil
	}
	if event.Kind == Reobserve {
		if pending == nil || pending.GetFrozen() || phase != contracts.ClosureState_CLOSURE_STATE_PENDING {
			return next, nil
		}
		next.PendingClosure, next.ClosureReceipt, next.ClosureFailure = nil, nil, nil
		next.ClosureState = contracts.ClosureState_CLOSURE_STATE_UNSPECIFIED
		return next, nil
	}
	if event.Kind == Freeze {
		if pending == nil || pending.GetFrozen() || phase != contracts.ClosureState_CLOSURE_STATE_PENDING ||
			event.EffectID != Identity(pending.GetRequest().GetIncidentId(), pending.GetRequest().GetRepositoryBaseCommit(), FreezeClosure) {
			return next, nil
		}
		if proof := event.Closure; proof != nil && proof.GetRequest().GetIncidentId() == pending.GetRequest().GetIncidentId() {
			copy := proto.Clone(proof).(*contracts.IncidentClosure)
			pending.FinalDetectorStates = copy.FinalDetectorStates
			pending.VerifiedAt = copy.VerifiedAt
			pending.HealthClearedAt = copy.HealthClearedAt
		}
		pending.SourceCheckNotes = append(pending.SourceCheckNotes, event.SourceCheckNotes...)
		if event.Verification != nil {
			pending.RecoveryVerification = proto.Clone(event.Verification).(*contracts.RecoveryVerification)
		}
		pending.Frozen = true
		return next, nil
	}
	if event.Kind == Unconfirmed {
		if pending == nil || pending.GetFrozen() || phase != contracts.ClosureState_CLOSURE_STATE_PENDING || len(pending.GetFinalDetectorStates()) == 0 && pending.GetHealthClearedAt() == nil ||
			event.UnconfirmedReason == contracts.ClosureUnconfirmedReason_CLOSURE_UNCONFIRMED_REASON_UNSPECIFIED {
			return next, nil
		}
		pending.PartialDetectorStates = append(pending.PartialDetectorStates, pending.FinalDetectorStates...)
		for _, state := range event.UnconfirmedStates {
			pending.PartialDetectorStates = append(pending.PartialDetectorStates, proto.Clone(state).(*contracts.DetectorEvaluation))
		}
		pending.FinalDetectorStates = nil
		pending.HealthClearedAt = nil
		pending.UnconfirmedReason = event.UnconfirmedReason
		pending.UnconfirmedDetail = event.Error
		if event.Verification != nil {
			pending.RecoveryVerification = proto.Clone(event.Verification).(*contracts.RecoveryVerification)
		}
		return next, nil
	}
	if event.Kind == Superseded || event.Kind == ResponseExpired || event.Kind == ObserverDenied || event.Kind == OwnerLost || event.Kind == Reset {
		if pending == nil || phase == contracts.ClosureState_CLOSURE_STATE_FAILED {
			return next, nil
		}
		failure := &contracts.ClosureFailure{IncidentId: pending.GetRequest().GetIncidentId(), Attempts: 1, MaxAttempts: 1, LastError: event.Error, FirstFailedAt: timestamppb.New(event.At), LastFailedAt: timestamppb.New(event.At), Permanent: true, Reason: contracts.ClosureFailureReason_CLOSURE_FAILURE_REASON_BROKER_ERROR, Action: "obsolete health evidence archived; investigate with the adopted health policy"}
		if event.Kind == ResponseExpired {
			failure.Reason = contracts.ClosureFailureReason_CLOSURE_FAILURE_REASON_AGENT_TIMEOUT
			failure.Action = "expired incident without live work archived; detect a fresh incident"
		}
		if event.Kind == OwnerLost {
			failure.Reason = contracts.ClosureFailureReason_CLOSURE_FAILURE_REASON_OWNER_LOST
			failure.Action = "incident work without a live owner archived as failed; detect a fresh incident"
		}
		if event.Kind == Reset {
			failure.Reason = contracts.ClosureFailureReason_CLOSURE_FAILURE_REASON_RESET
			failure.Action = "incident ended by an operator reset; no outcome is recorded and nothing is learned"
		}
		if event.Kind == ObserverDenied {
			failure.Reason = contracts.ClosureFailureReason_CLOSURE_FAILURE_REASON_OBSERVER_DENIED
			failure.Action = "closure observation scope denied; fix the controller's read access or the detector's declared dependencies"
		}
		next.ClosureFailure = failure
		next.ClosureReceipt = nil
		next.ClosureState = contracts.ClosureState_CLOSURE_STATE_FAILED
		next.FailedClosures = append(next.FailedClosures, &contracts.FailedIncidentClosure{Closure: proto.Clone(pending).(*contracts.IncidentClosure), Failure: proto.Clone(failure).(*contracts.ClosureFailure)})
		return next, nil
	}
	receipt := next.GetClosureReceipt()
	if pending == nil && (receipt == nil || (phase != contracts.ClosureState_CLOSURE_STATE_COMMITTED && phase != contracts.ClosureState_CLOSURE_STATE_ACKNOWLEDGING)) {
		return next, nil
	}
	id := pending.GetRequest().GetIncidentId()
	if id == "" {
		id = receipt.GetIncidentId()
	}
	processID := Identity(id, pending.GetRequest().GetRepositoryBaseCommit(), ProcessClosure)
	ackID := Identity(id, receipt.GetOutcomeCommit()+"\x00"+receipt.GetReflectionCommit(), AcknowledgeClosure)
	if event.Kind != Drive && event.EffectID != processID && event.EffectID != ackID {
		return next, nil
	}
	switch event.Kind {
	case Drive:
		switch phase {
		case contracts.ClosureState_CLOSURE_STATE_PENDING:
			if event.EffectID != "" && event.EffectID != processID {
				return next, nil
			}
			failure := next.GetClosureFailure()
			if failure.GetPermanent() || (failure.GetNextAttemptAt() != nil && event.At.Before(failure.NextAttemptAt.AsTime())) {
				return next, nil
			}
			if !pending.GetFrozen() {
				if event.EffectID != "" {
					return next, nil
				}
				freezeID := Identity(id, pending.GetRequest().GetRepositoryBaseCommit(), FreezeClosure)
				return next, []Effect{{Kind: FreezeClosure, ID: freezeID, Closure: proto.Clone(pending).(*contracts.IncidentClosure)}}
			}
			next.ClosureState = contracts.ClosureState_CLOSURE_STATE_PROCESSING
			return next, []Effect{{Kind: ProcessClosure, ID: processID, Closure: proto.Clone(pending).(*contracts.IncidentClosure)}}
		case contracts.ClosureState_CLOSURE_STATE_COMMITTED:
			if event.EffectID != "" && event.EffectID != ackID {
				return next, nil
			}
			if receipt == nil {
				return next, nil
			}
			next.ClosureState = contracts.ClosureState_CLOSURE_STATE_ACKNOWLEDGING
			return next, []Effect{{Kind: AcknowledgeClosure, ID: ackID, Receipt: proto.Clone(receipt).(*contracts.ClosureReceipt)}}
		}
	case Committed:
		if event.EffectID != processID || (phase != contracts.ClosureState_CLOSURE_STATE_PROCESSING && phase != contracts.ClosureState_CLOSURE_STATE_PENDING) {
			return next, nil
		}
		if event.Receipt.GetIncidentId() != id || event.Receipt.GetOutcomeCommit() == "" || event.Receipt.GetAckToken() == "" {
			event.Kind, event.Error = Rejected, "broker returned invalid closure receipt"
			return reject(next, event, contracts.ClosureFailureReason_CLOSURE_FAILURE_REASON_INVALID_RECEIPT), nil
		}
		next.ClosureReceipt = proto.Clone(event.Receipt).(*contracts.ClosureReceipt)
		next.ClosureFailure = nil
		next.ClosureState = contracts.ClosureState_CLOSURE_STATE_COMMITTED
	case Rejected, Canceled, AgentTimeout:
		if event.EffectID != processID || (phase != contracts.ClosureState_CLOSURE_STATE_PROCESSING && phase != contracts.ClosureState_CLOSURE_STATE_PENDING) {
			return next, nil
		}
		next.ClosureState = contracts.ClosureState_CLOSURE_STATE_PENDING
		if event.Kind == AgentTimeout {
			return reject(next, event, contracts.ClosureFailureReason_CLOSURE_FAILURE_REASON_AGENT_TIMEOUT), nil
		}
		if event.Kind == Rejected {
			return reject(next, event, contracts.ClosureFailureReason_CLOSURE_FAILURE_REASON_BROKER_ERROR), nil
		}
	case AcknowledgmentRejected:
		if event.EffectID == ackID && phase == contracts.ClosureState_CLOSURE_STATE_ACKNOWLEDGING {
			next.ClosureState = contracts.ClosureState_CLOSURE_STATE_COMMITTED
		}
	case Acknowledged:
		if event.EffectID != ackID || phase != contracts.ClosureState_CLOSURE_STATE_ACKNOWLEDGING {
			return next, nil
		}
		next.LastAcknowledgedIncidentId = id
		next.LastAcknowledgedExternalIncidentId = ""
		if next.PendingClosure.GetRequest().GetExternalMessage() != "" {
			next.LastAcknowledgedExternalIncidentId = id
		}
		next.PendingClosure, next.ClosureReceipt, next.ClosureFailure = nil, nil, nil
		next.ClosureState = contracts.ClosureState_CLOSURE_STATE_UNSPECIFIED
	}
	return next, nil
}

func reject(next *contracts.ControllerState, event Event, reason contracts.ClosureFailureReason) *contracts.ControllerState {
	id := next.GetPendingClosure().GetRequest().GetIncidentId()
	failure := next.GetClosureFailure()
	if failure == nil {
		failure = &contracts.ClosureFailure{IncidentId: id, FirstFailedAt: timestamppb.New(event.At)}
	}
	failure.Attempts++
	if failure.MaxAttempts <= 0 {
		failure.MaxAttempts = max(1, event.Policy.MaxAttempts)
	}
	failure.LastError = event.Error
	failure.LastFailedAt = timestamppb.New(event.At)
	failure.Reason = reason
	next.ClosureFailure = failure
	next.ClosureState = contracts.ClosureState_CLOSURE_STATE_PENDING
	if !event.NonRetryable && failure.Attempts < failure.MaxAttempts {
		delay := event.Policy.InitialBackoff
		for attempt := int32(1); attempt < failure.Attempts; attempt++ {
			if delay >= event.Policy.MaxBackoff/2 {
				delay = event.Policy.MaxBackoff
				break
			}
			delay *= 2
		}
		failure.NextAttemptAt = timestamppb.New(event.At.Add(min(delay, event.Policy.MaxBackoff)))
		return next
	}
	failure.NextAttemptAt = nil
	failure.Permanent = true
	if !event.NonRetryable {
		failure.Reason = contracts.ClosureFailureReason_CLOSURE_FAILURE_REASON_RETRY_EXHAUSTED
	}
	failure.Action = "closure evidence is archived per incident; inspect the broker ledger and failed-closure ConfigMap; later incidents continue"
	next.ClosureState = contracts.ClosureState_CLOSURE_STATE_FAILED
	next.FailedClosures = append(next.FailedClosures, &contracts.FailedIncidentClosure{Closure: proto.Clone(next.PendingClosure).(*contracts.IncidentClosure), Failure: proto.Clone(failure).(*contracts.ClosureFailure)})
	return next
}
