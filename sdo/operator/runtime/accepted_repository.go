package runtime

import "cmp"

// Accepted-state reads (the application map, data workloads, program revisions at the request's SourceCommit) go to
// the accepted repository, never to the incident checkout: an isolated checkout (a configuration that keeps learned
// memory from the agent) holds only its own commit, not the accepted history. Each owner falls back to the request's
// worktree when it has no accepted repository configured (tests and simulations that build one repository).

// acceptedRepository is the repository the loop reads accepted commits from.
func (l *ResponderLoop) acceptedRepository() string {
	return cmp.Or(l.AcceptedRepository, l.Request.RepositoryWorktree)
}

// acceptedRepository is the repository the controller reads a request's accepted commits from: the controller's own
// accepted checkout, which holds the SourceCommit every request carries.
func (c *Controller) acceptedRepository(request IncidentRequest) string {
	return cmp.Or(c.config.RepositoryWorktree, request.RepositoryWorktree)
}

// acceptedRepository is the repository the dispatcher reads a request's accepted commits from.
func (d KubernetesJobDispatcher) acceptedRepository(request IncidentRequest) string {
	return cmp.Or(d.AcceptedRepository, request.RepositoryWorktree)
}

// acceptedRepository is the repository the closure coordinator reads a workspace's accepted base from.
func (n NativeIncidentBroker) acceptedRepository(workspace IncidentWorkspace) string {
	if n.Repository != nil {
		return n.Repository.AcceptedRepository()
	}
	return workspace.Worktree
}
