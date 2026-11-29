package runtime

import (
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/wire"
	"sdo.dev/operator/sdk"
)

// ProtocolSchemaVersion is the const the contract messages declare for
// schema_version; the proto is its only definition.
var ProtocolSchemaVersion = wire.StringConst(&contracts.IncidentRequest{}, "schema_version")

type DetectorEvaluationStatus string

const (
	DetectorEvaluationFiring  DetectorEvaluationStatus = "firing"
	DetectorEvaluationClear   DetectorEvaluationStatus = "clear"
	DetectorEvaluationError   DetectorEvaluationStatus = "error"
	DetectorEvaluationPending DetectorEvaluationStatus = "pending"
)

type IncidentStatus string

const (
	IncidentCompleted IncidentStatus = "completed"
	IncidentFailed    IncidentStatus = "failed"
	IncidentCancelled IncidentStatus = "cancelled"
)

type DetectorEvaluation struct {
	DetectorID   string
	EvaluatedAt  time.Time
	Status       DetectorEvaluationStatus
	Fingerprints []string
	Error        string
	Reason       string `json:"Reason,omitempty"`
}

type SurfacedPlaybook struct {
	PlaybookID        string
	ParameterBindings map[string]sdk.ObjectRef
}

type PriorOutcomeEvidence struct {
	IncidentID            string
	MatchReason           string
	RootCauseSummaries    []string
	RepairActionSummaries []string
	AppliedPlaybookIDs    []string
	SourceCommit          string
	ExactSourceMatch      bool
}

// LatePage is one late user-facing failure paged on the open incident.
type LatePage struct {
	Key     string
	PagedAt time.Time
}

type IncidentRequest struct {
	// OpeningKeys are the finding keys of the alerts the incident opened on:
	// failing user tests or held Kubernetes conditions (opens). Recovery is
	// judged on them alone; every other finding in Findings is a clue.
	OpeningKeys []string
	// StandingKeys are the finding keys of the clues already active when the
	// incident opened: baseline, never evidence the incident caused them.
	StandingKeys []string
	// JoinedKeys are the finding keys of user tests that started failing while
	// the incident was open, within AlertJoinWindow of detection. With
	// OpeningKeys they are the alert set Recovered waits on (alertKeys).
	JoinedKeys []string
	// LatePages are the user tests and failing user traffic outside the alert
	// set that started failing while the incident was open, after
	// AlertJoinWindow: each paged on its own when it started failing. They never
	// join the alert set or re-prompt the responder; each opens the next
	// incident if it still fails when this one closes.
	LatePages       []LatePage
	ExternalMessage string
	// Page is the text of a page received through the external incident inbox
	// in detector mode. With no OpeningKeys the page opened the incident
	// (pageOpened); otherwise it joined a detected one. Either way Recovered
	// waits for the responder's return: no detector can clear a page.
	Page      string
	Telemetry *contracts.TelemetryContext
	// NamespaceOnboarding is the namespace's installer record. Every incident of
	// an onboarded namespace carries it; it does not mean onboarding is under way.
	NamespaceOnboarding *contracts.NamespaceOnboarding
	// ObservationGeneration binds the incident to accepted scope and installer policy.
	ObservationGeneration string
	// DetectedAt is when the controller opened this incident.
	DetectedAt        time.Time
	SchemaVersion     string
	Application       string
	Namespace         string
	IncidentID        string
	Findings          []sdk.Finding
	DriftEvents       []sdk.DriftEvent
	DetectorHistory   []DetectorEvaluation
	SurfacedPlaybooks []SurfacedPlaybook
	RelevantOutcomes  []PriorOutcomeEvidence
	SourceCommit      string
	DeployedCommit    string
	// DeploymentInFlight is the controller's own rollout state when it built
	// the request: an accepted-source rollout or advance has not converged.
	// The source and deployed commits cannot say so (the source commit moves
	// at every closure). It is controller-local, not part of the wire contract.
	DeploymentInFlight bool
	// PassingTests are the user tests judged healthy when the incident opened,
	// sorted, for the responder's first message.
	PassingTests []string
	// RecentChanges are the changes nearest onset, newest first, and the
	// pointer to the full commands, for the responder's first message.
	RecentChanges        []string
	RepositoryWorktree   string
	RepositoryBaseCommit string
	// RepositoryCheckoutCommit is the commit RepositoryWorktree's HEAD is at when the worktree is isolated
	// (IncidentWorkspace.CheckoutCommit); empty when it is at RepositoryBaseCommit.
	RepositoryCheckoutCommit string
	ResponseDeadline         time.Time
	CancellationToken        string
	RepairPolicy             string
	// StateChanges is the application's configuration diff against its last
	// healthy baseline when the incident opened; nil without a baseline.
	StateChanges          *StateChanges
	InitialProgramRuns    []ProgramRun
	PlaybookCoverage      *contracts.PlaybookCoverage
	PriorResponseProgress []*contracts.ResponseProgress
	PriorStages           []*contracts.StageReport
	MaxResponseLoops      int
	// SessionGeneration is which agent session of the incident this request
	// starts (0 first; n for the nth fresh session after one ended before
	// Recovered); PriorSession is the Go-rendered summary a fresh session
	// starts from.
	SessionGeneration int
	PriorSession      string
	// PreparedAgentTask is the exact ProtoJSON task persisted before a Job may be created.
	PreparedAgentTask string
}

// RootCauseEvidence is one live observation supporting a root cause: a
// detector finding, a synthetic scenario, a state change, or a command and
// its output. Static artifacts are only context.
type RootCauseEvidence struct {
	Kind        string
	Source      string
	Observation string
}

type ConfirmedRootCause struct {
	Summary   string
	Resources []sdk.ObjectRef
	// Evidence is empty only in results predating evidence-bearing diagnoses.
	Evidence []RootCauseEvidence
	// ExplainedDetectors must clear after the fix.
	ExplainedDetectors []string
	StaticContext      []string
	// CauseClass and Reach are the responder's typed classification; "" is unset.
	CauseClass string
	Reach      string
}

type AppliedPlaybook struct {
	PlaybookID        string
	ParameterBindings map[string]sdk.ObjectRef
	ScriptNames       []string
}

type VerificationEvidence struct {
	Name       string
	Passed     bool
	Details    string
	ObservedAt time.Time
}

// UsageMetrics is the shared protobuf message even in controller state, so
// newly reported accounting fields survive dispatch and outcome derivation.
type UsageMetrics = contracts.UsageMetrics

type TimingMetrics struct {
	StartedAt   time.Time
	CompletedAt time.Time
}

type RepairActionReceipt struct {
	ScriptDigest  string
	FailureReason string
	ActionID      string
	Kind          string
	Target        string
	// Resources are the objects the action mutated; diagnosis verification
	// credits a root cause only to a repair that touched its resources.
	Resources   []sdk.ObjectRef
	Summary     string
	Details     string
	StartedAt   time.Time
	CompletedAt time.Time
	Success     bool
	Reversible  bool
	// Owners are written resources' controller owner chains read at write
	// time; cause attribution follows them instead of generated names.
	Owners []ResourceOwners
	// RunningCommit is the checkout commit a recorded write ran on; RunningDirty marks a differing tree.
	RunningCommit string
	RunningDirty  bool
}

// ResourceOwners is one written resource's owner chain, nearest owner first.
type ResourceOwners struct {
	Resource   sdk.ObjectRef
	OwnerChain []sdk.ObjectRef
}

type IncidentResult struct {
	UnresolvedFindings    []sdk.Finding
	DriftEvents           []sdk.DriftEvent
	SchemaVersion         string
	IncidentID            string
	Status                IncidentStatus
	ConfirmedRootCauses   []ConfirmedRootCause
	AppliedPlaybooks      []AppliedPlaybook
	RepairChanges         []string
	RepairActions         []RepairActionReceipt
	FinalDetectorStates   []DetectorEvaluation
	ProposedArtifactIDs   []string
	VerificationEvidence  []VerificationEvidence
	Usage                 UsageMetrics
	Timing                TimingMetrics
	ResponderSessionID    string
	Error                 string
	ProgramToolCalls      []ToolCall
	ProgramRuns           []ProgramRun
	PlanApplications      []RecordedPlanApplication
	ProgramFailureSignals []string
	ResponseLoopsUsed     int
	ResponseLoopExhausted bool
	ResolutionPath        string
	// Findings are the agent's own account of what it established and ruled out; stored verbatim in
	// the outcome, never read by closure, escalation or learning.
	Findings []*contracts.IncidentFinding
	// AgentChanges are the changes the agent reports having made, with when. Unverified: the outcome stores
	// them as agent-reported, and classification reads them only when the recording of its writes is off.
	AgentChanges []*contracts.AgentChange
}

type IncidentClosure struct {
	VerifiedWhileResponderRunning bool
	ClosureStabilityWindow        time.Duration
	// ObservationGeneration identifies the scope used for independent verification.
	ObservationGeneration string
	Request               IncidentRequest
	Result                *IncidentResult
	DispatchError         string
	FinalDetectorStates   []DetectorEvaluation
	// LearnedDetectorStates is the latest post-response evaluation of each
	// non-health detector that raised a finding in this incident. It is
	// learning evidence for the broker, not a closure gate.
	LearnedDetectorStates []DetectorEvaluation
	// PartialDetectorStates preserves confirmed per-finding observations on failed
	// closures without granting global health or source-publication authority.
	PartialDetectorStates []DetectorEvaluation
	// DetectorTimeline summarizes, per finding, when each detector fired in this
	// incident window and how that relates to dispatch. The booleans derive
	// from it for analysis: a learned detector that fired before the
	// responder was dispatched, one that fired only while it ran, or only
	// health detectors firing.
	DetectorTimeline                   []DetectorTimelineEntry
	LearnedDetectorFiredBeforeDispatch bool
	LearnedDetectorFiredAfterDispatch  bool
	NoLearnedDetectorFired             bool
	// FinalStateChanges is the configuration diff against the healthy
	// baseline at verification time: a composite fault's later
	// component can land a few seconds after dispatch, while the incident is
	// still open, so it is missing from Request.StateChanges but present
	// here. nil without a baseline. Computed from the in-memory informer
	// cache, so it adds no wall-clock time to closure.
	FinalStateChanges    *StateChanges
	DetectedAt           time.Time
	DispatchedAt         time.Time
	ResponderCompletedAt time.Time
	VerifiedAt           time.Time
	// HealthClearedAt is when the closure gate's detectors began their final
	// streak of clear evaluations, or the verified stability epoch when
	// the incident has no detector prerequisites. nil when no proof is on record.
	HealthClearedAt *time.Time
	// CleanedHelpers are the responder helper objects the controller
	// deleted after the responder completed, as Kind/namespace/name.
	CleanedHelpers []string // UnconfirmedReason is set when the closure-time recheck never saw a
	// complete observation window within its bound: the closure commits as
	// unverified (final states moved to partial) instead of being superseded.
	UnconfirmedReason contracts.ClosureUnconfirmedReason
	UnconfirmedDetail string
	// RecoveryVerification is the closure's recovered test: each faulted
	// component's verification set, its strength and whether it recovered
	// after SDO's last write settled. nil when it was not computed.
	RecoveryVerification    *contracts.RecoveryVerification
	StatePersistenceFailure *contracts.StatePersistenceFailure
	// SourceCheckNotes lists what the accepted-source checks found when the
	// closure committed: checks that were unavailable, and objects that still
	// differ from the accepted source, and the data effects applied actions had
	// on holds_data components. They are information on the outcome, not a
	// verdict.
	SourceCheckNotes []string
	// Frozen marks the closure's terminal identity: persisted, with the
	// recheck's notes folded in, before the first broker attempt.
	Frozen bool
}
