// Package broker owns the only path from agent proposals to accepted Git state.
// Agent clones have independent Git metadata and no publishing remote.
package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sdo.dev/operator/broker/internal/processio"
	"sdo.dev/operator/contracts/settings"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/memory"
	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/memory/validate"
	"sdo.dev/operator/operability"
	"sdo.dev/operator/planfile"
	"sdo.dev/operator/render"
	"sdo.dev/operator/rendered"
	"sdo.dev/operator/sdk"
)

// Actor and Phase are defined by the validator, which owns the ownership
// policy over them.
type (
	Actor = validate.Actor
	Phase = validate.Phase
)

const (
	Human       = validate.Human
	Deployer    = validate.Deployer
	HealthJudge = validate.HealthJudge
	Responder   = validate.Responder
	Upkeep      = validate.Upkeep

	ProposalPhase   = validate.ProposalPhase
	ReflectionPhase = validate.ReflectionPhase
	InitialPhase    = validate.InitialPhase
	OutcomePhase    = validate.OutcomePhase
	ImportPhase     = validate.ImportPhase
)

// Validator validates a complete candidate tree, including manifests and
// detector compilation. The broker invokes it only in its private clone.
type Validator func(context.Context, string, []string) error

type Proposal struct {
	IncidentID string
	Path       string
	// BaseCommit is the accepted commit the proposal starts from: stages, replays and accepted-history reads use it.
	BaseCommit string
	// CheckoutBase is the commit the checkout's own history starts from when the checkout is isolated
	// (ProposalCheckoutExclusions): a commit with no parent holding BaseCommit's tree without the excluded files.
	// Empty for a full clone, whose history holds BaseCommit itself.
	CheckoutBase string `json:",omitempty"`
}

// CheckoutBaseCommit is the commit to diff the checkout against: what the agent's work in it is relative to.
func (p Proposal) CheckoutBaseCommit() string {
	if p.CheckoutBase != "" {
		return p.CheckoutBase
	}
	return p.BaseCommit
}

type Receipt struct {
	IncidentID   string
	Phase        Phase
	Commit       string
	ChangedPaths []string
	// CoverageGaps are the non-blocking notes the accepting check recorded, also
	// kept as SDO-Coverage-Gap trailers on the accepted commit.
	CoverageGaps []validate.Diagnostic
}

// SourceEvidence is produced by the trusted deployer, never by an agent. Its
// ledger record is staged before source acceptance and reconciled against the
// attributed Git commit after an interrupted publish. Its JSON form is in
// source_evidence.go.
type SourceEvidence struct {
	ContainerImages []rendered.DeployedImage
	// DeploymentSource rendered the deployment; opaque to the broker.
	DeploymentSource *contracts.DeploymentSource
	// BaseTree is the accepted commit's tree; EffectiveTree is
	// rendered.Effective(BaseTree).ID (base plus deployment patches, memory
	// projected away) and PatchesDigest the digest of that patch series. The
	// deployed pod-template stamp, and so ObservedRevision, is EffectiveTree.
	BaseTree         string
	EffectiveTree    string
	ObservedRevision string
	RenderDigest     string
	EnvDigest        string
	// RenderEnvironment is the install-time render environment of the
	// digests; nil is unknown (renderer defaults), as in older records.
	RenderEnvironment *contracts.RenderEnvironment
	// DeploymentPolicy is the install-time policy the deployment was checked
	// against; nil when none was configured (or the record predates it).
	DeploymentPolicy *contracts.DeploymentPolicy
	Images           []string
	ResourceIDs      []string
	Ready            bool
	// Recreated lists the objects the deployer deleted and created again
	// because an immutable field changed; audit only.
	Recreated      []rendered.Recreation
	AcceptedCommit string
	// OperabilityDigest is the digest of the stage-deployment operability
	// report PublishVerifiedSource accepted; the report itself is in the
	// evidence store (Broker.OperabilityReport). Empty for deployments that
	// carry no report (advances, repairs).
	OperabilityDigest string
}

type Broker struct {
	// ValidationToolchain must identify immutable validator/compiler images and policy code.
	// Empty disables reuse. Attestations remain private to this broker instance.
	ValidationToolchain string
	attestations        map[string]validationAttestation

	codePath string
	replay   string

	// telemetry is the environment's application telemetry every check of
	// this broker runs under, set once by New; see Telemetry.
	telemetry Telemetry

	// RepairVerified is the controller's closure fact for reflection checks:
	// whether a committed outcome holds an independently verified repaired
	// cause. The same value reaches the agent's check and the publication gate.
	RepairVerified func(*contracts.OutcomeRecord) bool

	// PlanCatalogs are the registries a deployment plan in .sdo/deployment is
	// decoded against by the shared check. Unset, only the structural decode runs.
	PlanCatalogs planfile.Catalogs

	// ProposalCheckoutExclusions are repository-rooted patterns under .sdo/ of files a responder's incident checkout
	// (ProposalPhase) leaves out of its tree and its history. A pattern is a path whose components may be path.Match
	// globs; it matches that file or everything below that directory, a trailing "/" is optional, and a pattern
	// starting with "!" keeps what an earlier one left out (the last match decides). A detector package that names a
	// left-out playbook, or imports a left-out library, is left out with it. With exclusions the checkout is isolated
	// (isolated_checkout.go): a new repository whose only commit is the accepted tree without those files, so no Git
	// command in it reveals them; publication treats them as untouched, never deleted. Empty keeps the full clone.
	ProposalCheckoutExclusions []string

	// Renderers is the renderer catalog the shared check renders the committed
	// deployment source through to derive the manifest inventory. Unset, the
	// check reads the arch.md section.
	Renderers *render.Catalog

	observationCeiling   sdk.ObservationScope
	settingsDigest       string
	applicationNamespace string
	target               string
	workspaceRoot        string
	lockPath             string
	validator            Validator
	upstream             *Upstream
}

// New requires the workspace root to be outside the accepted repository.
// The worker must receive only Proposal.Path, never target or workspaceRoot.
func New(target, workspaceRoot string, validator Validator, policy ObservationPolicy) (*Broker, error) {
	if target == "" || workspaceRoot == "" {
		return nil, errors.New("target and workspace root are required")
	}
	if err := policy.Telemetry.validate(); err != nil {
		return nil, err
	}
	absoluteTarget, err := filepath.Abs(target)
	if err != nil {
		return nil, err
	}
	absoluteTarget, err = filepath.EvalSymlinks(absoluteTarget)
	if err != nil {
		return nil, fmt.Errorf("accepted repository path: %w", err)
	}
	absoluteWorkspaces, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return nil, err
	}
	if within(absoluteTarget, absoluteWorkspaces) || within(absoluteWorkspaces, absoluteTarget) {
		return nil, errors.New("workspace and accepted repository must be separate")
	}
	if err := os.MkdirAll(absoluteWorkspaces, 0o700); err != nil {
		return nil, err
	}
	absoluteWorkspaces, err = filepath.EvalSymlinks(absoluteWorkspaces)
	if err != nil {
		return nil, err
	}
	if within(absoluteTarget, absoluteWorkspaces) || within(absoluteWorkspaces, absoluteTarget) {
		return nil, errors.New("workspace and accepted repository must be separate")
	}
	repositoryRoot, err := gitText(context.Background(), absoluteTarget, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("accepted repository: %w", err)
	}
	if repositoryRoot != absoluteTarget {
		return nil, errors.New("accepted repository path must be its Git root")
	}
	gitCommon, err := gitText(context.Background(), absoluteTarget, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	b := &Broker{target: absoluteTarget, workspaceRoot: absoluteWorkspaces, validator: validator, lockPath: filepath.Join(gitCommon, "sdo-broker.lock")}
	if err := policy.Ceiling.Validate(); err != nil {
		return nil, err
	}
	if policy.CodePath != "" && policy.CodePath != "go" && policy.CodePath != "shell" {
		return nil, fmt.Errorf("unsupported broker code path %q", policy.CodePath)
	}
	if _, err := settings.Replay(policy.Replay); err != nil {
		return nil, err
	}
	b.telemetry = policy.Telemetry
	b.replay = policy.Replay
	b.codePath = policy.CodePath
	b.observationCeiling = policy.Ceiling
	b.observationCeiling.Targets = append([]sdk.ObservationTarget(nil), policy.Ceiling.Targets...)
	b.applicationNamespace = policy.ApplicationNamespace
	b.settingsDigest = policy.SettingsDigest
	return b, nil
}

func (b *Broker) CreateProposal(ctx context.Context, incidentID string) (Proposal, error) {
	return b.CreateProposalForPhase(ctx, incidentID, ProposalPhase)
}

// CreateProposalAt prepares an incident from the immutable accepted revision
// bound at detection. It never takes the publication lock: a peer may be
// validating or publishing newer memory while this incident starts repairing.
func (b *Broker) CreateProposalAt(ctx context.Context, incidentID, base string) (Proposal, error) {
	if err := checkIncidentID(incidentID); err != nil {
		return Proposal{}, err
	}
	if _, err := hex.DecodeString(base); err != nil || (len(base) != 40 && len(base) != 64) {
		return Proposal{}, errors.New("proposal base must be a full accepted commit ID")
	}
	commit, err := gitText(ctx, b.target, "rev-parse", "--verify", base+"^{commit}")
	if err != nil {
		return Proposal{}, fmt.Errorf("resolve proposal base %s: %w", base, err)
	}
	if commit != base {
		return Proposal{}, fmt.Errorf("proposal base %q is not a canonical commit ID", base)
	}
	if _, err := runGit(ctx, b.target, "merge-base", "--is-ancestor", base, "HEAD"); err != nil {
		return Proposal{}, fmt.Errorf("proposal base %s is not in accepted ancestry: %w", base, err)
	}
	return b.createProposal(ctx, incidentID, ProposalPhase, base)
}

// CreateProposalForPhase starts a fresh isolated checkout for each lifecycle
// phase. Reflection starts from the accepted outcome commit with the responder's
// isolated working playbook changes carried forward for validation.
func (b *Broker) CreateProposalForPhase(ctx context.Context, incidentID string, phase Phase) (Proposal, error) {
	if err := checkIncidentID(incidentID); err != nil {
		return Proposal{}, err
	}
	if phase != ProposalPhase && phase != ReflectionPhase && phase != InitialPhase && phase != ImportPhase {
		return Proposal{}, fmt.Errorf("invalid proposal phase %q", phase)
	}
	var proposal Proposal
	err := b.locked(func() error {
		var err error
		proposal, err = b.createProposal(ctx, incidentID, phase, "")
		return err
	})
	return proposal, err
}

func (b *Broker) createProposal(ctx context.Context, incidentID string, phase Phase, base string) (Proposal, error) {
	var proposal Proposal
	// Deduplicate only this proposal. This lock is independent of publication
	// and shared by both bound incident creation and ordinary lifecycle phases.
	err := b.lockedAt(b.proposalRoot(incidentID, phase)+".lock", func() error {
		var err error
		proposal, err = b.proposal(incidentID, phase)
		if err == nil {
			if base != "" && proposal.BaseCommit != base {
				return fmt.Errorf("existing proposal base %s differs from bound commit %s", proposal.BaseCommit, base)
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if base == "" {
			if err := b.syncUpstream(ctx); err != nil {
				return err
			}
			if err := b.requireClean(ctx); err != nil {
				return err
			}
			base, err = gitText(ctx, b.target, "rev-parse", "HEAD")
			if err != nil {
				return err
			}
		}
		parent := b.proposalRoot(incidentID, phase)
		if err := os.RemoveAll(parent); err != nil {
			return fmt.Errorf("remove incomplete proposal: %w", err)
		}
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return err
		}
		checkout := filepath.Join(parent, "checkout")
		checkoutBase, err := b.materializeCheckout(ctx, parent, checkout, phase, base)
		if err != nil {
			return err
		}
		if phase == ReflectionPhase {
			if err := b.carryWorkingPrograms(ctx, incidentID, checkout); err != nil {
				return err
			}
		}
		proposal = Proposal{IncidentID: incidentID, Path: checkout, BaseCommit: base}
		if checkoutBase != base {
			proposal.CheckoutBase = checkoutBase
		}
		// The checkout's own memory check diffs against the base its history holds.
		if err := validate.WritePublicationContext(ctx, checkout, validate.PublicationContext{BaseCommit: proposal.CheckoutBaseCommit(), IncidentID: incidentID, ObservationCeiling: b.observationCeiling, ApplicationNamespace: b.applicationNamespace}); err != nil {
			return err
		}
		data, err := json.Marshal(proposal)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(parent, "proposal.json"), data, 0o600)
	})
	return proposal, err
}

// materializeCheckout creates checkout at base for phase and returns the commit its history starts from: an
// isolated checkout's own commit for a responder proposal with exclusions, else base in a full clone without a
// remote. parent is the broker-private directory that holds the checkout.
func (b *Broker) materializeCheckout(ctx context.Context, parent, checkout string, phase Phase, base string) (string, error) {
	if phase == ProposalPhase && len(b.ProposalCheckoutExclusions) > 0 {
		return b.isolatedCheckout(ctx, parent, checkout, base)
	}
	if err := cloneGit(ctx, b.target, checkout, "--no-checkout"); err != nil {
		return "", err
	}
	if _, err := runGit(ctx, checkout, "checkout", "--quiet", "--detach", base); err != nil {
		return "", err
	}
	if _, err := runGit(ctx, checkout, "remote", "remove", "origin"); err != nil {
		return "", err
	}
	return base, nil
}

func (b *Broker) Publish(ctx context.Context, incidentID string, actor Actor, phase Phase) (Receipt, error) {
	return b.publish(ctx, incidentID, actor, phase, "", nil, nil)
}

// PublishVerifiedSource accepts an initial source proposal only when its full
// Git tree still matches the tree deployed and observed by the trusted adapter.
// The check and accepted commit occur under the broker's publishing lock.
//
// The stage-deployment operability report must be accepted by operability.Decide
// (recomputed here, never trusted) and bind to the evidence's trees and digests
// and to the proposal's base commit. The broker records the report in the
// evidence store, its digest in the evidence and an SDO-Operability trailer on
// the accepted commit.
func (b *Broker) PublishVerifiedSource(ctx context.Context, incidentID string, evidence SourceEvidence, report operability.Report) (Receipt, error) {
	if err := validateSourceEvidence(evidence); err != nil {
		return Receipt{}, err
	}
	digest, err := deploymentReportDigest(report, evidence, b.settingsDigest)
	if err != nil {
		return Receipt{}, err
	}
	if evidence.OperabilityDigest != "" && evidence.OperabilityDigest != digest {
		return Receipt{}, fmt.Errorf("%w: evidence names report %s, the report is %s", ErrOperabilityUnbound, evidence.OperabilityDigest, digest)
	}
	evidence.OperabilityDigest = digest
	return b.publishOrStage(ctx, incidentID, Deployer, InitialPhase, evidence.BaseTree, &evidence, &report, nil, nil)
}

func (b *Broker) publish(ctx context.Context, incidentID string, actor Actor, phase Phase, expectedSourceTree string, evidence *SourceEvidence, decision *contracts.ReflectionDecision) (Receipt, error) {
	return b.publishOrStage(ctx, incidentID, actor, phase, expectedSourceTree, evidence, nil, decision, nil)
}

// publishOrStage is one publication: validate, commit in a private stage, then
// advance the accepted head. With held non-nil (StageCandidate) it stops after
// the commit and records the stage in held; the head is untouched.
func (b *Broker) publishOrStage(ctx context.Context, incidentID string, actor Actor, phase Phase, expectedSourceTree string, evidence *SourceEvidence, report *operability.Report, decision *contracts.ReflectionDecision, held *Candidate) (Receipt, error) {
	if err := validate.Err(validate.PhaseDiagnostics(phase)); err != nil {
		return Receipt{}, err
	}
	if phase == OutcomePhase {
		return Receipt{}, errors.New("outcomes must use RecordOutcome")
	}
	var receipt Receipt
	err := b.locked(b.withUpstream(ctx, func() error {
		if held != nil {
			// A new stage replaces the previous candidate, accepted or not.
			if err := os.RemoveAll(b.candidateRoot(incidentID, phase)); err != nil {
				return err
			}
		}
		if prior, ok, err := b.findAccepted(ctx, incidentID, phase); err != nil {
			return err
		} else if ok {
			if expectedSourceTree != "" {
				stored, found, err := b.sourceEvidenceLocked(ctx, incidentID, prior)
				if err != nil {
					return err
				}
				if !found {
					return errors.New("accepted source has no trusted deployment evidence")
				}
				claimed := *evidence
				claimed.AcceptedCommit = prior.Commit
				// The report is not part of the deployment's identity: a
				// redelivery keeps the report recorded at acceptance.
				claimed.OperabilityDigest = stored.OperabilityDigest
				if !sameSourceEvidence(stored, claimed) {
					return errors.New("accepted source evidence differs from verified deployment")
				}
			}
			receipt = prior
			return nil
		}
		if err := b.requireClean(ctx); err != nil {
			return err
		}
		proposal, err := b.proposal(incidentID, phase)
		if err != nil {
			return err
		}
		current, err := gitText(ctx, b.target, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		paths, err := validate.ChangedPaths(ctx, proposal.Path, proposal.CheckoutBaseCommit())
		if err != nil {
			return err
		}
		// Authored memory whitespace is normalized, never a rejection; the
		// changed set is recomputed in case a file now equals its base.
		if normalized, err := validate.NormalizeAuthoredWhitespace(proposal.Path, paths); err != nil {
			return fmt.Errorf("normalize authored whitespace: %w", err)
		} else if len(normalized) > 0 {
			if paths, err = validate.ChangedPaths(ctx, proposal.Path, proposal.CheckoutBaseCommit()); err != nil {
				return err
			}
		}
		// Playbook fault_class and index entries are derived, never rejected.
		if normalized, err := validate.NormalizeAuthoredPlaybooks(proposal.Path, paths, incidentID); err != nil {
			return fmt.Errorf("normalize authored playbooks: %w", err)
		} else if len(normalized) > 0 {
			if paths, err = validate.ChangedPaths(ctx, proposal.Path, proposal.CheckoutBaseCommit()); err != nil {
				return err
			}
		}
		// A corpus case stores each snapshot once; copies of fixed.json are removed.
		if normalized, err := b.normalizeCorpus(proposal.Path, paths); err != nil {
			return fmt.Errorf("normalize captured corpus: %w", err)
		} else if len(normalized) > 0 {
			if paths, err = validate.ChangedPaths(ctx, proposal.Path, proposal.CheckoutBaseCommit()); err != nil {
				return err
			}
		}
		// The candidate is the checkout, diffed against the base its history holds, until committed source is
		// copied into a private stage of the accepted base.
		candidateRoot, candidateBase := proposal.Path, proposal.CheckoutBaseCommit()
		var sourceBody string
		if publishesCommittedSource(actor, phase) {
			// The agent's .sdo/ edits are the working tree; its source is
			// what it committed. Scratch (uncommitted app files) is never part
			// of the publication.
			change, err := SourceChangeOf(ctx, proposal.Path, proposal.CheckoutBaseCommit())
			if err != nil {
				return err
			}
			if err := b.requireSourceRules(ctx, proposal.Path, proposal.CheckoutBaseCommit(), change); err != nil {
				return err
			}
			paths = partitionPaths(paths).SDO
			if actor == Responder && phase == ProposalPhase {
				// Working programs are never part of a responder's source publication.
				paths = SourceRepairPaths(paths)
			}
			// A memory-only reflection or deployer change publishes from the
			// checkout as before (its scratch app files dropped); committed
			// source is copied, as committed, into a private stage.
			if len(change.Kept) > 0 || (actor == Responder && phase == ProposalPhase) {
				paths = append(paths, change.Kept...)
				sort.Strings(paths)
				if len(paths) == 0 {
					receipt = Receipt{IncidentID: incidentID, Phase: phase}
					return nil
				}
				sourceBody = squashBody(change.Subjects)
				// Validate the exact source submission in a private tree. Working
				// programs are never included in a source publication or its compile check.
				sourceStage, cleanup, err := b.privateClone(ctx)
				if err != nil {
					return err
				}
				defer cleanup()
				if _, err := runGit(ctx, sourceStage, "checkout", "--quiet", "--detach", proposal.BaseCommit); err != nil {
					return err
				}
				for _, path := range paths {
					if entry, kept := change.entries[path]; kept {
						err = copyCommitted(ctx, proposal.Path, sourceStage, path, entry)
					} else {
						err = copyChange(proposal.Path, sourceStage, path)
					}
					if err != nil {
						return err
					}
				}
				candidateRoot, candidateBase = sourceStage, proposal.BaseCommit
			}
		}
		publication := &validate.PublicationContext{BaseCommit: candidateBase, IncidentID: incidentID, VerifiedSourceTree: expectedSourceTree}
		if phase == ReflectionPhase && decision == nil {
			decision, err = validate.LoadCheckedReflectionDecision(ctx, proposal.Path, "")
			if err != nil {
				return err
			}
		}
		// Validate before copying so invalid filesystem shapes also receive the
		// shared diagnostics. Recheck the frozen private clone with the real runner.
		preflight, err := b.checkCandidate(ctx, candidateRoot, candidateBase, actor, phase, paths, func(context.Context, string, []string) error { return nil }, publication, decision, nil)
		if err != nil {
			return err
		}
		if err := validate.Err(preflight); err != nil {
			return err
		}
		if len(paths) == 0 && expectedSourceTree == "" && !(actor == HealthJudge && phase == InitialPhase && strings.HasPrefix(incidentID, "health-refresh-")) {
			receipt = Receipt{IncidentID: incidentID, Phase: phase}
			return nil
		}
		if expectedSourceTree != "" {
			actualTree, err := stagedTreeDigest(ctx, candidateRoot, paths)
			if err != nil {
				return err
			}
			if actualTree != expectedSourceTree {
				return errors.New("source proposal tree changed after deployment verification")
			}
			if err := requireDeploymentSubject(*report, proposal.BaseCommit); err != nil {
				return err
			}
			if err := b.writeOperabilityReport(incidentID, operability.StageDeployment, *report); err != nil {
				return err
			}
			if err := b.writeSourceEvidence(incidentID, *evidence); err != nil {
				return err
			}
		}
		if b.validator == nil && b.codePath != "shell" {
			return errors.New("proposal validation is not configured")
		}
		stage, cleanup, err := b.stageCheckout(ctx, incidentID, phase, held)
		if err != nil {
			return err
		}
		defer cleanup()
		if current != proposal.BaseCommit {
			if err := b.replayCandidate(ctx, proposal, candidateRoot, stage, current, paths); err != nil {
				return err
			}
		} else {
			for _, path := range paths {
				if err := copyChange(candidateRoot, stage, path); err != nil {
					return err
				}
			}
		}
		// Validation is bound to the current accepted head and the exact merged tree.
		publication.BaseCommit = current
		paths, err = validate.ChangedPaths(ctx, stage, current)
		if err != nil {
			return err
		}
		var gaps []validate.Diagnostic
		diagnostics, err := b.checkAttestedCandidate(ctx, stage, current, actor, phase, paths, publication, decision, &gaps)
		if err != nil {
			return fmt.Errorf("proposal validation: %w", err)
		}
		if err := validate.Err(diagnostics); err != nil {
			if current != proposal.BaseCommit {
				return b.memoryConflict(ctx, proposal.BaseCommit, current, paths, err)
			}
			return fmt.Errorf("candidate validation: %w", err)
		}
		if expectedSourceTree != "" {
			// The head may have moved since the proposal's base (SDO's own outcome
			// and judge commits). The proposal was replayed onto it; the replay
			// must carry exactly the verified source, whatever memory history
			// landed in between.
			// A moved head carries memory history the verified tree does not
			// have, so the replay is bound by its effective identity (below);
			// at an unmoved head the whole tree must be the verified one.
			stagedTree, err := stagedTreeDigest(ctx, stage, paths)
			if err != nil {
				return err
			}
			if current == proposal.BaseCommit && stagedTree != expectedSourceTree {
				return errors.New("staged source tree differs from verified deployment")
			}
			if err := requireEffectiveEvidence(ctx, stage, stagedTree, *evidence); err != nil {
				return err
			}
		}
		// The shared check may install generic health registrations. Publish
		// every checked file, including those explicit Go bootstrap outputs.
		paths, err = validate.ChangedPaths(ctx, stage, current)
		if err != nil {
			return err
		}
		var trailers []string
		if evidence != nil {
			trailers = append(trailers, operabilityTrailer(operability.StageDeployment, evidence.OperabilityDigest))
		}
		receipt, err = b.commitStageBody(ctx, stage, incidentID, actor, phase, paths, sourceBody, trailers, gaps...)
		if err != nil {
			return err
		}
		if held != nil {
			*held, err = b.holdCandidate(ctx, stage, actor, current, receipt)
			return err
		}
		if err := b.advanceHead(ctx, stage, receipt.Commit); err != nil {
			return err
		}
		if evidence != nil {
			accepted := *evidence
			accepted.AcceptedCommit = receipt.Commit
			if err := b.writeSourceEvidence(incidentID, accepted); err != nil {
				return fmt.Errorf("source accepted but evidence finalization needs reconciliation: %w", err)
			}
		}
		return nil
	}))
	return receipt, err
}

// publishesCommittedSource reports the publications whose app files are what
// the agent committed: a responder's source repair, the reflection checkout
// (where Go commits program source proposals) and the deployer's initial
// change. Everything an agent leaves uncommitted there is scratch that is
// never published or deployed.
func publishesCommittedSource(actor Actor, phase Phase) bool {
	return actor == Responder && (phase == ProposalPhase || phase == ReflectionPhase) || actor == Deployer && phase == InitialPhase
}

// ChangedPaths reports the actual proposal tree diff, including local agent
// commits, staged changes, and untracked files. It never trusts worker claims.
func (b *Broker) ChangedPaths(ctx context.Context, incidentID string, phase Phase) ([]string, error) {
	proposal, err := b.proposal(incidentID, phase)
	if err != nil {
		return nil, err
	}
	paths, err := validate.ChangedPaths(ctx, proposal.Path, proposal.CheckoutBaseCommit())
	if err != nil || (phase != ProposalPhase && phase != ReflectionPhase && phase != InitialPhase) {
		return paths, err
	}
	// An agent's source is what it committed; its scratch is not a change.
	change, err := SourceChangeOf(ctx, proposal.Path, proposal.CheckoutBaseCommit())
	if err != nil {
		return nil, err
	}
	paths = partitionPaths(paths).SDO
	paths = append(paths, change.Kept...)
	sort.Strings(paths)
	return paths, nil
}

// ProposalInfo returns broker-owned identity for a prepared checkout.
func (b *Broker) ProposalInfo(incidentID string, phase Phase) (Proposal, error) {
	return b.proposal(incidentID, phase)
}

// AcceptedCommit finds a broker-authored commit after a process restart.
func (b *Broker) AcceptedCommit(ctx context.Context, incidentID string, phase Phase) (Receipt, bool, error) {
	return b.findAccepted(ctx, incidentID, phase)
}

// RequiresControllerRollout includes lifecycle changes to learned programs while
// keeping ordinary playbook prose edits inert.
func (b *Broker) RequiresControllerRollout(ctx context.Context, before, after string, paths []string) (bool, error) {
	if layout.RequiresControllerRollout(paths) {
		return true, nil
	}
	return memory.PlaybookActivationChanged(ctx, b.target, before, after, paths)
}

// DiagnosticsFingerprint identifies accepted source compiled into the controller.
func (b *Broker) DiagnosticsFingerprint(ctx context.Context, commit string) (string, error) {
	if commit == "" {
		return "", errors.New("commit is required")
	}
	return memory.ControllerFingerprint(ctx, b.target, commit)
}

// ReleaseProposal removes a proposal checkout after acknowledgement or a
// superseded incident. Accepted commits remain in the operational repository.
func (b *Broker) ReleaseProposal(incidentID string, phase Phase) error {
	if err := checkIncidentID(incidentID); err != nil {
		return err
	}
	return b.locked(func() error {
		return b.lockedAt(b.proposalRoot(incidentID, phase)+".lock", func() error {
			if phase == ReflectionPhase {
				for identity, attestation := range b.attestations {
					if attestation.incidentID == incidentID {
						delete(b.attestations, identity)
					}
				}
			}
			if err := os.RemoveAll(b.candidateRoot(incidentID, phase)); err != nil {
				return err
			}
			return os.RemoveAll(b.proposalRoot(incidentID, phase))
		})
	})
}

// RecordOutcome writes an authoritative immutable outcome in a private broker
// clone and commits it. Agents cannot supply an outcome through Publish.
func (b *Broker) RecordOutcome(ctx context.Context, incidentID string, record *contracts.OutcomeRecord) (Receipt, error) {
	if err := checkIncidentID(incidentID); err != nil {
		return Receipt{}, err
	}
	var receipt Receipt
	err := b.locked(b.withUpstream(ctx, func() error {
		if err := b.requireClean(ctx); err != nil {
			return err
		}
		stage, cleanup, err := b.privateClone(ctx)
		if err != nil {
			return err
		}
		defer cleanup()
		store := memory.NewJSONStore(stage)
		outcome, err := store.Put(ctx, record)
		if err != nil {
			return err
		}
		if outcome.IncidentID != incidentID {
			return errors.New("outcome incident ID does not match broker request")
		}
		base, err := gitText(ctx, stage, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		paths, err := validate.ChangedPaths(ctx, stage, base)
		if err != nil {
			return err
		}
		if len(paths) == 0 {
			if prior, ok, err := b.findAccepted(ctx, incidentID, OutcomePhase); err != nil {
				return err
			} else if ok {
				receipt = prior
				return nil
			}
			return errors.New("outcome already exists without an attributed broker commit")
		}
		receipt, err = b.accept(ctx, stage, incidentID, "controller", OutcomePhase, paths)
		return err
	}))
	return receipt, err
}

func (b *Broker) proposal(incidentID string, phase Phase) (Proposal, error) {
	path := filepath.Join(b.proposalRoot(incidentID, phase), "proposal.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return Proposal{}, err
	}
	var proposal Proposal
	if err := json.Unmarshal(data, &proposal); err != nil {
		return Proposal{}, fmt.Errorf("proposal metadata: %w", err)
	}
	if proposal.IncidentID != incidentID || proposal.Path != filepath.Join(b.proposalRoot(incidentID, phase), "checkout") || proposal.BaseCommit == "" {
		return Proposal{}, errors.New("invalid proposal metadata")
	}
	return proposal, nil
}

func (b *Broker) proposalRoot(incidentID string, phase Phase) string {
	sum := sha256.Sum256([]byte(incidentID + "\x00" + string(phase)))
	return filepath.Join(b.workspaceRoot, "proposals", fmt.Sprintf("%x", sum))
}

func (b *Broker) privateClone(ctx context.Context) (string, func(), error) {
	parent := filepath.Join(b.workspaceRoot, "staging")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp(parent, "broker-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	stage := filepath.Join(dir, "checkout")
	if err := b.cloneStage(ctx, stage); err != nil {
		cleanup()
		return "", nil, err
	}
	return stage, cleanup, nil
}

// cloneStage clones the accepted repository at its head with no remote.
func (b *Broker) cloneStage(ctx context.Context, stage string) error {
	if err := cloneGit(ctx, b.target, stage); err != nil {
		return err
	}
	_, err := runGit(ctx, stage, "remote", "remove", "origin")
	return err
}

func (b *Broker) requireClean(ctx context.Context) error {
	status, err := gitText(ctx, b.target, "status", "--porcelain")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New("accepted repository must be clean")
	}
	return nil
}

func (b *Broker) locked(fn func() error) error {
	return b.lockedAt(b.lockPath, fn)
}

func (b *Broker) lockedAt(path string, fn func() error) error {
	return b.lockedWith(path, syscall.LOCK_EX, fn)
}

func (b *Broker) tryLocked(fn func() error) error {
	return b.lockedWith(b.lockPath, syscall.LOCK_EX|syscall.LOCK_NB, fn)
}

func (b *Broker) lockedWith(path string, flags int, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), flags); err != nil {
		return err
	}
	defer syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return fn()
}

// checkIncidentID rejects IDs that are empty or contain a control or line
// separator character. Accepted commits carry the ID in a trailer block that
// other code matches line by line, so a line break would forge trailers.
func checkIncidentID(incidentID string) error {
	if strings.TrimSpace(incidentID) == "" {
		return errors.New("incident ID is required")
	}
	for _, r := range incidentID {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return fmt.Errorf("incident ID %q contains a control or line separator character", incidentID)
		}
	}
	return nil
}

func (b *Broker) accept(ctx context.Context, stage, incidentID string, actor Actor, phase Phase, paths []string, gaps ...validate.Diagnostic) (Receipt, error) {
	return b.acceptWithTrailers(ctx, stage, incidentID, actor, phase, paths, nil, gaps...)
}

// acceptWithTrailers commits the staged tree with the broker trailers plus
// the given "Key: value" trailer lines and fast-forwards the accepted branch.
func (b *Broker) acceptWithTrailers(ctx context.Context, stage, incidentID string, actor Actor, phase Phase, paths []string, trailers []string, gaps ...validate.Diagnostic) (Receipt, error) {
	receipt, err := b.commitStage(ctx, stage, incidentID, actor, phase, paths, trailers, gaps...)
	if err != nil {
		return Receipt{}, err
	}
	if err := b.advanceHead(ctx, stage, receipt.Commit); err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

// commitStage commits the staged tree with the broker identity and trailers.
// The accepted head does not move.
func (b *Broker) commitStage(ctx context.Context, stage, incidentID string, actor Actor, phase Phase, paths []string, trailers []string, gaps ...validate.Diagnostic) (Receipt, error) {
	return b.commitStageBody(ctx, stage, incidentID, actor, phase, paths, "", trailers, gaps...)
}

// commitStageBody is commitStage with a message body between the subject and
// the trailers: for a source publication, the subjects of the agent's commits.
func (b *Broker) commitStageBody(ctx context.Context, stage, incidentID string, actor Actor, phase Phase, paths []string, body string, trailers []string, gaps ...validate.Diagnostic) (Receipt, error) {
	if err := checkIncidentID(incidentID); err != nil {
		return Receipt{}, err
	}
	if err := addIgnoredOperationalMemory(ctx, stage, nil); err != nil {
		return Receipt{}, err
	}
	if _, err := runGit(ctx, stage, "add", "--all", "--", "."); err != nil {
		return Receipt{}, err
	}
	message := fmt.Sprintf("sdo(%s): validated %s\n\n", incidentID, phase)
	if body != "" {
		message += body + "\n\n"
	}
	message += fmt.Sprintf("SDO-Incident: %s\nSDO-Actor: %s\nSDO-Phase: %s\nSDO-Validation: passed", incidentID, actor, phase)
	if phase == ReflectionPhase {
		message += "\nSDO-Learning: executable-v1"
	}
	if phase == ImportPhase {
		message += "\nSDO-Origin: operator"
	}
	if actor == Human && phase == InitialPhase && slices.Contains(paths, layout.SourcesFile) {
		// The commit that starts source following records the revision the
		// accepted source already is: the seeded upstream commit, which the
		// follower later reads as the newest SDO-Upstream trailer.
		base, err := gitText(ctx, stage, "rev-parse", "HEAD")
		if err != nil {
			return Receipt{}, fmt.Errorf("resolve initial upstream revision: %w", err)
		}
		message += "\nSDO-Upstream: " + base
	}
	for _, trailer := range trailers {
		if strings.ContainsAny(trailer, "\r\n") {
			return Receipt{}, fmt.Errorf("broker trailer %q spans lines", trailer)
		}
		message += "\n" + trailer
	}
	// Recovered matches are check output only. Receipts also feed the ledger.
	gaps = slices.DeleteFunc(slices.Clone(gaps), func(gap validate.Diagnostic) bool {
		return gap.Rule == validate.RuleMatchesRecovered
	})
	for _, gap := range gaps {
		message += "\nSDO-Coverage-Gap: " + strings.Join(strings.Fields(gap.Rule+": "+gap.Message), " ")
	}
	if _, err := runGitEnv(ctx, stage, brokerGitEnv(), "commit", "--quiet", "--allow-empty", "-m", message); err != nil {
		return Receipt{}, err
	}
	commit, err := gitText(ctx, stage, "rev-parse", "HEAD")
	if err != nil {
		return Receipt{}, err
	}
	return Receipt{IncidentID: incidentID, Phase: phase, Commit: commit, ChangedPaths: paths, CoverageGaps: gaps}, nil
}

// advanceHead replicates a staged commit to the memory remote, then
// fast-forwards the accepted branch to it. Call under the publication lock.
func (b *Broker) advanceHead(ctx context.Context, stage, commit string) error {
	if err := b.replicate(ctx, stage, commit); err != nil {
		return err
	}
	if _, err := runGit(ctx, b.target, "fetch", "--no-tags", "--quiet", stage, commit); err != nil {
		return err
	}
	if _, err := runGit(ctx, b.target, "merge", "--ff-only", "--quiet", commit); err != nil {
		return fmt.Errorf("accepted branch changed during publish: %w", err)
	}
	return nil
}

// AcceptedHead is the tip of the accepted branch: every accepted outcome,
// reflection and advance, newest last.
func (b *Broker) AcceptedHead(ctx context.Context) (string, error) {
	return gitText(ctx, b.target, "rev-parse", "HEAD")
}

// AcceptedCommitAt authenticates an exact historical broker commit still in
// accepted ancestry. Later outcome annotations cannot replace its identity.
func (b *Broker) AcceptedCommitAt(ctx context.Context, incidentID string, phase Phase, commit string) (Receipt, bool, error) {
	if commit == "" {
		return Receipt{}, false, errors.New("accepted commit identity is required")
	}
	return b.findAcceptedAt(ctx, incidentID, phase, commit)
}

func (b *Broker) findAccepted(ctx context.Context, incidentID string, phase Phase) (Receipt, bool, error) {
	return b.findAcceptedAt(ctx, incidentID, phase, "")
}

func (b *Broker) findAcceptedAt(ctx context.Context, incidentID string, phase Phase, expected string) (Receipt, bool, error) {
	// Only the broker's own commits carry trusted trailers: an engineer, the
	// benchmark replayer or an agent can write any message but not this identity.
	data, err := runGit(ctx, b.target, "log", "--format=%H%x1f%ce%x1f%B%x1e")
	if err != nil {
		return Receipt{}, false, err
	}
	for _, item := range strings.Split(string(data), "\x1e") {
		fields := strings.SplitN(item, "\x1f", 3)
		if len(fields) != 3 || fields[1] != brokerCommitterEmail {
			continue
		}
		parts := []string{fields[0], fields[2]}
		if expected != "" && strings.TrimSpace(parts[0]) != expected {
			continue
		}
		message := "\n" + parts[1] + "\n"
		if strings.Contains(message, "\nSDO-Incident: "+incidentID+"\n") && strings.Contains(message, "\nSDO-Phase: "+string(phase)+"\n") {
			commit := strings.TrimSpace(parts[0])
			changed, err := runGit(ctx, b.target, "diff-tree", "--root", "--no-commit-id", "--name-only", "-r", "-z", commit)
			if err != nil {
				return Receipt{}, false, err
			}
			paths := make([]string, 0)
			for _, path := range strings.Split(string(changed), "\x00") {
				if path != "" {
					paths = append(paths, path)
				}
			}
			return Receipt{IncidentID: incidentID, Phase: phase, Commit: commit, ChangedPaths: paths}, true, nil
		}
	}
	return Receipt{}, false, nil
}

// brokerCommitterEmail identifies broker-authored commits; trailer readers
// trust only those.
const brokerCommitterEmail = "sdo-commit-broker@localhost"

func brokerGitEnv() []string {
	return []string{"GIT_AUTHOR_NAME=SDO Commit Broker", "GIT_AUTHOR_EMAIL=" + brokerCommitterEmail, "GIT_COMMITTER_NAME=SDO Commit Broker", "GIT_COMMITTER_EMAIL=" + brokerCommitterEmail}
}

func runGit(ctx context.Context, cwd string, args ...string) ([]byte, error) {
	return runGitEnv(ctx, cwd, nil, args...)
}

func runGitEnv(ctx context.Context, cwd string, env []string, args ...string) ([]byte, error) {
	return processio.RunGitEnv(ctx, cwd, env, args...)
}

// cloneGit also persists the lifetime policy for commands run later by workers;
// repository-local configuration is not inherited from the accepted source.
func cloneGit(ctx context.Context, source, destination string, options ...string) error {
	args := []string{"clone", "--no-local", "--no-hardlinks", "--quiet",
		"--config", "gc.autoDetach=false", "--config", "maintenance.autoDetach=false"}
	args = append(args, options...)
	_, err := runGit(ctx, "", append(args, source, destination)...)
	return err
}

func gitText(ctx context.Context, cwd string, args ...string) (string, error) {
	out, err := runGit(ctx, cwd, args...)
	return strings.TrimSpace(string(out)), err
}

// ProposalTreeDigest computes the candidate Git tree an agent can publish: its
// committed HEAD tree with the working .sdo/ directory in place. Agents edit
// memory in the working tree and change app files by committing them, so
// uncommitted app files (scratch) are never part of the candidate. The index is
// not changed. Both deployment and publish use this exact convention.
func ProposalTreeDigest(ctx context.Context, checkout string) (string, error) {
	return candidateTreeDigest(ctx, checkout, treeSDOOnly, nil)
}

// stagedTreeDigest is the tree of a broker stage: HEAD with the working
// content of paths (the copied publication) in place. A stage holds nothing
// else, so it equals ProposalTreeDigest of the proposal it was copied from.
func stagedTreeDigest(ctx context.Context, stage string, paths []string) (string, error) {
	return candidateTreeDigest(ctx, stage, treePaths, paths)
}

type treeScope int

const (
	treeSDOOnly treeScope = iota
	treePaths
)

func candidateTreeDigest(ctx context.Context, checkout string, scope treeScope, paths []string) (string, error) {
	root, err := filepath.Abs(checkout)
	if err != nil {
		return "", err
	}
	indexDir, err := os.MkdirTemp("", "sdo-candidate-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(indexDir)
	index := filepath.Join(indexDir, "index")
	env := []string{"GIT_INDEX_FILE=" + index}
	run := func(args ...string) (string, error) {
		output, err := runGitEnv(ctx, root, env, args...)
		return strings.TrimSpace(string(output)), err
	}
	if _, err := run("read-tree", "HEAD"); err != nil {
		return "", err
	}
	switch scope {
	case treePaths:
		if len(paths) > 0 {
			list := filepath.Join(indexDir, "paths")
			if err := os.WriteFile(list, []byte(strings.Join(paths, "\x00")+"\x00"), 0o600); err != nil {
				return "", err
			}
			if _, err := run("--literal-pathspecs", "add", "-A", "--pathspec-from-file="+list, "--pathspec-file-nul"); err != nil {
				return "", err
			}
		}
	case treeSDOOnly:
		if _, err := os.Lstat(filepath.Join(root, layout.Dir)); err == nil {
			if _, err := run("add", "-A", "--", layout.Dir); err != nil {
				return "", err
			}
		} else if os.IsNotExist(err) {
			// The working tree has no .sdo/: a base that had one is deleted.
			if _, err := run("rm", "-r", "--cached", "--ignore-unmatch", "-q", "--", layout.Dir); err != nil {
				return "", err
			}
		} else {
			return "", err
		}
	}
	if err := addIgnoredOperationalMemory(ctx, root, env); err != nil {
		return "", err
	}
	tree, err := run("write-tree")
	if err != nil {
		return "", err
	}
	if len(tree) != 40 && len(tree) != 64 {
		return "", errors.New("candidate Git tree has invalid identity")
	}
	return tree, nil
}

func addIgnoredOperationalMemory(ctx context.Context, root string, env []string) error {
	for _, part := range []string{layout.LibrariesDir, layout.CorpusDir} {
		path := filepath.Join(root, part)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("operational memory root must be a directory: %s", path)
		}
		if _, err := runGitEnv(ctx, root, env, "add", "-f", "--all", "--", part); err != nil {
			return err
		}
	}
	return nil
}

func copyChange(sourceRoot, targetRoot, relative string) error {
	source := filepath.Join(sourceRoot, relative)
	target := filepath.Join(targetRoot, relative)
	if err := safeParents(sourceRoot, source); err != nil {
		return err
	}
	if err := safeParents(targetRoot, target); err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if os.IsNotExist(err) {
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("proposal path must be a regular file: %s", relative)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(target, data, info.Mode().Perm())
}

func safeParents(root, path string) error {
	parent := filepath.Dir(path)
	for current := parent; current != root; current = filepath.Dir(current) {
		if !within(root, current) {
			return errors.New("proposal path escaped checkout")
		}
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("non-directory in proposal path: %s", current)
		}
	}
	return nil
}

func within(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && (relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))))
}

// ObservationPolicy is supplied only by the trusted installer host.
type ObservationPolicy struct {
	// Telemetry is required: see Telemetry.
	Telemetry Telemetry

	Replay string

	// CodePath is trusted launch policy; shell selects hygiene instead of Go compilation.
	CodePath string

	Ceiling              sdk.ObservationScope
	ApplicationNamespace string

	// SettingsDigest is settings.Config.DetectionDigest of the operator configuration. Operability reports must
	// carry it in their subject: a report made under another self-heal hold does not bind.
	SettingsDigest string
}

func (b *Broker) normalizeCorpus(root string, paths []string) ([]string, error) {
	if b.replay == "off" {
		return nil, nil
	}
	return validate.NormalizeCapturedCorpus(root, paths)
}

// AcceptedRepository is the accepted repository's path, for trusted controller readers of accepted commits. A worker
// receives only its proposal checkout.
func (b *Broker) AcceptedRepository() string { return b.target }
