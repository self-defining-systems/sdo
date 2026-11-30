package runtime

import (
	"context"
)

type rolloutPendingBroker interface {
	RolloutPending(ClosureReceipt) (bool, error)
}

type IncidentWorkspace struct {
	IncidentID string
	Worktree   string
	BaseCommit string
	// CheckoutCommit is the commit the worktree's HEAD is at when it is not BaseCommit: an isolated checkout's own
	// commit (broker.Proposal.CheckoutBase). Empty when the worktree is at BaseCommit.
	CheckoutCommit string
}

// useWorkspace points the request at the incident's prepared checkout: its path, the accepted commit and the
// commit the checkout itself is at, which the task names so a worker binds exactly this checkout.
func (r *IncidentRequest) useWorkspace(workspace IncidentWorkspace) {
	r.RepositoryWorktree, r.RepositoryBaseCommit, r.RepositoryCheckoutCommit = workspace.Worktree, workspace.BaseCommit, workspace.CheckoutCommit
}

type ClosureReceipt struct {
	IncidentID       string
	Worktree         string
	BaseCommit       string
	ProposalCommit   string
	OutcomeCommit    string
	ReflectionCommit string
	AckToken         string
}

type IncidentBroker interface {
	PrepareIncident(context.Context, string) (IncidentWorkspace, error)
	ProcessClosure(context.Context, IncidentClosure) (ClosureReceipt, error)
	AcknowledgeClosure(context.Context, ClosureReceipt) error
}

// revisionBoundIncidentBroker is the native workspace boundary. Other embedded
// transports may retain their own workspace preparation implementation.
type revisionBoundIncidentBroker interface {
	PrepareIncidentAt(context.Context, string, string) (IncidentWorkspace, error)
}

type workspaceCompletion struct {
	workspace IncidentWorkspace
	err       error
}

type closureCompletion struct {
	effectID string
	receipt  ClosureReceipt
	// acceptedHead is the accepted branch tip read after the broker committed
	// the closure; empty when the broker cannot say.
	acceptedHead string
	err          error
}

// acceptedHeadBroker reads the tip of the accepted branch: the one commit the
// controller's memory can be activated at.
type acceptedHeadBroker interface {
	AcceptedHead(context.Context) (string, error)
}

type acknowledgmentCompletion struct {
	effectID, deployedRevision string
	err                        error
}
