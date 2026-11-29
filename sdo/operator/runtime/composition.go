package runtime

import (
	"slices"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
)

// Composition is SDO's swappable parts, chosen once from validated settings by Compose. It is the runtime's
// composition root: no other runtime code reads the settings that select a part (mode, response.external_clues,
// response.playbooks, response.findings); each reader receives the part built here and calls it. An architecture
// test (composition_architecture_test.go) keeps it that way.
type Composition struct {
	// Selected is the typed selection the settings made. Only composition*.go reads it.
	Selected settings.Components
	// Playbooks is the learned-playbook catalog every playbook reader goes through.
	Playbooks PlaybookCatalog
	// View is everything the responder agent sees.
	View ResponderView
	// Incidents is how incidents enter and leave: SDO's detectors or an external pager.
	Incidents IncidentSource
}

// Compose builds the composition the settings select. The settings must be valid (settings.Config.Validate).
func Compose(policy settings.Config) Composition {
	return composeComponents(policy.Components())
}

// composeComponents is Compose for an already derived selection; tests build compositions from it directly.
func composeComponents(components settings.Components) Composition {
	catalog := newPlaybookCatalog(components)
	incidents := newIncidentSource(components)
	return Composition{Selected: components, Playbooks: catalog, View: newResponderView(components, catalog, incidents),
		Incidents: incidents}
}

// DefaultComposition is the composition of the default settings: detectors open incidents, learned playbooks and
// findings reach the agent.
func DefaultComposition() Composition {
	return Compose(settings.Default())
}

// ResponseStages is the ordered stage list of the response: the code path's resolved stages without a stage whose
// inputs the composition does not provide. A composition without an automatic stage runs the agent alone.
func (c Composition) ResponseStages(resolved []string) []string {
	if c.Selected.AutomaticStage() {
		return slices.Clone(resolved)
	}
	stages := slices.DeleteFunc(slices.Clone(resolved), func(stage string) bool { return stage == "deterministic" })
	if len(stages) == 0 {
		return []string{"agent"}
	}
	return stages
}

// PlaybookCatalog is the single source of learned playbooks for every reader: the automatic stage, sdo menu and the
// playbook listing, diagnose, mitigate and verify, the task's memory snapshot and the responder's checkout.
// Built-in playbooks (source restore) are SDO's mechanism, not memory, and stay in every catalog.
type PlaybookCatalog interface {
	// Programs is the program registry the response uses, given the accepted memory's registry (nil when none).
	Programs(accepted program.ProgramRegistry) program.ProgramRegistry
	// Snapshot is the logical memory snapshot an agent task carries, given the accepted one.
	Snapshot(accepted *contracts.OperationalMemorySnapshot) *contracts.OperationalMemorySnapshot
	// CheckoutExclusions are the repository paths (broker.Broker.ProposalCheckoutExclusions patterns) the responder's
	// incident checkout leaves out of its tree and its history: the broker isolates the checkout, and publication
	// treats the paths as untouched. Empty keeps the full clone.
	CheckoutExclusions() []string
	// AgentRequest removes learned-playbook evidence from the agent-facing copy of an incident request.
	AgentRequest(*contracts.IncidentRequest)
	// AgentTool removes learned-playbook evidence from a tool response the agent reads.
	AgentTool(ToolResponse) ToolResponse
	// AgentDetector reports whether the agent sees a detector and its findings. Detection runs every accepted
	// detector; a catalog without learned playbooks hides the learned detectors that exist to retrieve them.
	AgentDetector(sdk.DetectorSpec) bool
	// Listing is the complete playbook list sdo menu shows, given the response's registry and each playbook's own
	// description: every playbook, sorted by name, unranked. Nil when the menu's options, bound from the incident's
	// findings, are the list.
	Listing(registry program.ProgramRegistry, describe func(id string) string) []PlaybookListing
}

// FindingsProvider decides which of SDO's detector findings reach the agent. Detection, incident opening, the
// automatic stage and closure always read the controller's own copies; a provider edits only agent-facing copies.
type FindingsProvider interface {
	// AgentRequest removes hidden findings from the agent-facing copy of an incident request.
	AgentRequest(*contracts.IncidentRequest)
	// AgentTool removes hidden findings from a tool response the agent reads.
	AgentTool(ToolResponse) ToolResponse
	// AgentEvidence is the evidence the agent's own reads may bind from (sdo menu binds playbook options to it).
	AgentEvidence(IncidentRequest) IncidentRequest
	// AgentBriefs are the investigator briefs that may start: each is rendered from the candidate view.
	AgentBriefs([]investigatorBrief) []investigatorBrief
	// AgentReflection removes hidden findings from a closing or cleanup turn's request.
	AgentReflection(*contracts.ReflectionRequest)
	// RestoreTask copies the evidence a frozen agent task carries back into the controller's request: what the
	// provider shows comes from the task, and the controller keeps its own copy of what the task never carried.
	RestoreTask(controller *IncidentRequest, task *contracts.IncidentRequest)
	// AlertOpening is how the agent is told SDO's detector alerts opened an incident: with the alerts, or withheld.
	AlertOpening() contracts.IncidentOpening
	// CheckoutExclusions are the repository paths that carry findings and that an incident checkout leaves out of
	// its working tree (PlaybookCatalog.CheckoutExclusions has the same form). Empty keeps them.
	CheckoutExclusions() []string
}

// ResponderView is the one boundary for everything the responder agent sees: its task, every sdo tool output, the
// menu and the closing turn. It applies the findings provider, the playbook catalog and the incident source's
// terms (how the incident opened and when to return) in one place. The zero value is the default composition's
// view; a composition always supplies all three parts.
type ResponderView struct {
	Findings  FindingsProvider
	Playbooks PlaybookCatalog
	Incidents IncidentSource
}

func (v ResponderView) resolved() ResponderView {
	if v.Findings == nil || v.Playbooks == nil || v.Incidents == nil {
		return DefaultComposition().View
	}
	return v
}

// stampTerms writes the terms the incident source chooses into an agent-facing request (responder_return.go). It
// reads the request's page and opening keys, so it runs before the findings provider edits them.
func (v ResponderView) stampTerms(request *contracts.IncidentRequest) {
	terms := v.Incidents.agentTerms(pageEntryOf(request.GetPage(), request.GetOpeningKeys()), v.Findings.AlertOpening())
	request.Opening, request.ResponderReturn, request.DetectSignal = terms.Opening, terms.Return, terms.Signal
}

// AgentRequest is the agent-facing copy of an incident request, edited in place.
func (v ResponderView) AgentRequest(request *contracts.IncidentRequest) {
	v = v.resolved()
	v.stampTerms(request)
	// The catalog reads the snapshot's learned detectors before a provider withholds detector source.
	v.Playbooks.AgentRequest(request)
	v.Findings.AgentRequest(request)
}

// AgentTool is the agent-facing form of a tool response.
func (v ResponderView) AgentTool(response ToolResponse) ToolResponse {
	v = v.resolved()
	return v.Playbooks.AgentTool(v.Findings.AgentTool(response))
}

// AgentEvidence is the evidence the agent's own reads may bind from.
func (v ResponderView) AgentEvidence(request IncidentRequest) IncidentRequest {
	return v.resolved().Findings.AgentEvidence(request)
}

// AgentBriefs are the investigator briefs that may start.
func (v ResponderView) AgentBriefs(briefs []investigatorBrief) []investigatorBrief {
	return v.resolved().Findings.AgentBriefs(briefs)
}

// AgentReflection is the agent-facing copy of a closing or cleanup turn's request, edited in place.
func (v ResponderView) AgentReflection(request *contracts.ReflectionRequest) {
	v = v.resolved()
	if request.GetClosure().GetRequest() != nil {
		v.stampTerms(request.Closure.Request)
	}
	v.Findings.AgentReflection(request)
	if request.GetClosure().GetRequest() != nil {
		v.Playbooks.AgentRequest(request.Closure.Request)
	}
	if request.GetMemorySnapshot() != nil {
		request.MemorySnapshot = v.Playbooks.Snapshot(request.MemorySnapshot)
	}
}

// CheckoutExclusions are the repository paths a responder's incident checkout leaves out of its working tree: the
// playbook catalog's, then the findings provider's.
func (v ResponderView) CheckoutExclusions() []string {
	v = v.resolved()
	excluded := slices.Clone(v.Playbooks.CheckoutExclusions())
	for _, pattern := range v.Findings.CheckoutExclusions() {
		if !slices.Contains(excluded, pattern) {
			excluded = append(excluded, pattern)
		}
	}
	return excluded
}

// RestoreTask copies a frozen agent task's evidence back into the controller's request.
func (v ResponderView) RestoreTask(controller *IncidentRequest, task *contracts.IncidentRequest) {
	v.resolved().Findings.RestoreTask(controller, task)
}

func newResponderView(components settings.Components, catalog PlaybookCatalog, incidents IncidentSource) ResponderView {
	return ResponderView{Findings: newFindingsProvider(components), Playbooks: catalog, Incidents: incidents}
}

// newPlaybookCatalog is the catalog the selection makes (implementations in playbook_catalog.go): none with
// response.playbooks none; with learned playbooks, the unranked complete listing for paged incidents, which carry no
// findings to rank playbooks by, and for response.playbooks listed, whose playbooks only the agent applies; the
// finding-ranked learned catalog otherwise.
func newPlaybookCatalog(components settings.Components) PlaybookCatalog {
	switch {
	case !components.LearnedPlaybooks:
		return noPlaybookCatalog{}
	case components.Incidents == settings.IncidentsPaged || components.ListedPlaybooks:
		return listedPlaybookCatalog{}
	}
	return learnedPlaybookCatalog{}
}

// newFindingsProvider selects the findings implementation (responder_findings.go). A paged incident's detectors
// never open, join or close it, so its task carries no detector source either, whichever findings it shows.
func newFindingsProvider(components settings.Components) FindingsProvider {
	var provider FindingsProvider = shownFindings{}
	if !components.FindingsVisible {
		provider = hiddenFindings{}
	}
	if components.Incidents == settings.IncidentsPaged {
		provider = withoutDetectorSource{provider}
	}
	return provider
}
