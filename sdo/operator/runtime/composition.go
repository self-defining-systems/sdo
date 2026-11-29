package runtime

import (
	"slices"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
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
	return Composition{Selected: components, Playbooks: catalog, View: newResponderView(components, catalog),
		Incidents: newIncidentSource(components)}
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
	// CheckoutExclusions are the repository paths an agent checkout leaves out of its working tree without deleting
	// them: publication treats them as untouched. Empty keeps the full checkout.
	CheckoutExclusions() []string
	// AgentRequest removes learned-playbook evidence from the agent-facing copy of an incident request.
	AgentRequest(*contracts.IncidentRequest)
	// AgentTool removes learned-playbook evidence from a tool response the agent reads.
	AgentTool(ToolResponse) ToolResponse
}

// FindingsProvider decides which of SDO's detector findings reach the agent.
type FindingsProvider interface {
	// AgentRequest removes hidden findings from the agent-facing copy of an incident request.
	AgentRequest(*contracts.IncidentRequest)
	// AgentTool removes hidden findings from a tool response the agent reads.
	AgentTool(ToolResponse) ToolResponse
}

// ResponderView is the one boundary for everything the responder agent sees: its task, every sdo tool output, the
// menu and the closing turn. It applies the findings provider and the playbook catalog in one place.
type ResponderView struct {
	Findings  FindingsProvider
	Playbooks PlaybookCatalog
}

// AgentRequest is the agent-facing copy of an incident request, edited in place.
func (v ResponderView) AgentRequest(request *contracts.IncidentRequest) {
	v.Findings.AgentRequest(request)
	v.Playbooks.AgentRequest(request)
}

// AgentTool is the agent-facing form of a tool response.
func (v ResponderView) AgentTool(response ToolResponse) ToolResponse {
	return v.Playbooks.AgentTool(v.Findings.AgentTool(response))
}

func newResponderView(components settings.Components, catalog PlaybookCatalog) ResponderView {
	return ResponderView{Findings: newFindingsProvider(components), Playbooks: catalog}
}

// newPlaybookCatalog is replaced by the catalog implementations (playbook_catalog.go).
func newPlaybookCatalog(settings.Components) PlaybookCatalog { return learnedPlaybookCatalog{} }

// newFindingsProvider is replaced by the findings implementations (responder_findings.go).
func newFindingsProvider(settings.Components) FindingsProvider { return shownFindings{} }

// learnedPlaybookCatalog passes accepted memory through unchanged.
type learnedPlaybookCatalog struct{}

func (learnedPlaybookCatalog) Programs(accepted program.ProgramRegistry) program.ProgramRegistry {
	return accepted
}
func (learnedPlaybookCatalog) Snapshot(accepted *contracts.OperationalMemorySnapshot) *contracts.OperationalMemorySnapshot {
	return accepted
}
func (learnedPlaybookCatalog) CheckoutExclusions() []string            { return nil }
func (learnedPlaybookCatalog) AgentRequest(*contracts.IncidentRequest) {}
func (learnedPlaybookCatalog) AgentTool(response ToolResponse) ToolResponse {
	return response
}

// shownFindings passes findings through unchanged.
type shownFindings struct{}

func (shownFindings) AgentRequest(*contracts.IncidentRequest)      {}
func (shownFindings) AgentTool(response ToolResponse) ToolResponse { return response }
