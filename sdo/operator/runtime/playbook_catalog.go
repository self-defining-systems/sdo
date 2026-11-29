package runtime

import (
	"slices"
	"sort"
	"strings"

	"google.golang.org/protobuf/proto"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
)

// PlaybookListing is one playbook of an unranked listing: its ID, its own one-line description and the commands
// that diagnose and apply it.
type PlaybookListing struct {
	ID          string `json:"id"`
	Description string `json:"description,omitempty"`
	Diagnose    string `json:"diagnose"`
	Mitigate    string `json:"mitigate,omitempty"`
}

// learnedPlaybook reports whether id names learned memory: any playbook but SDO's built-in source restore and the
// detection designer's health objective.
func learnedPlaybook(id string) bool {
	return id != SourceRestoreID && id != layout.HealthObjectivePlaybook
}

// learnedPlaybookCatalog passes accepted memory through unchanged: the response diagnoses, ranks and applies every
// accepted playbook against the incident's findings.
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
func (learnedPlaybookCatalog) Listing(program.ProgramRegistry, func(string) string) []PlaybookListing {
	return nil
}

// listedPlaybookCatalog is the learned catalog for incidents that carry no findings to rank playbooks by (paged
// incidents): sdo menu lists every playbook, sorted by name, each with its own description, and the agent picks.
type listedPlaybookCatalog struct{ learnedPlaybookCatalog }

func (listedPlaybookCatalog) Listing(registry program.ProgramRegistry, describe func(id string) string) []PlaybookListing {
	if registry == nil {
		return nil
	}
	listing := []PlaybookListing{}
	for _, spec := range registry.List() {
		if spec.ID == SourceRestoreID {
			// The built-in restore binds a component the agent names; it is a menu option, not memory.
			continue
		}
		entry := PlaybookListing{ID: spec.ID, Description: describe(spec.ID), Diagnose: "sdo diagnose " + shellWord(spec.ID)}
		if _, ok := registry.Mitigator(spec.ID); ok {
			entry.Mitigate = "sdo mitigate " + shellWord(spec.ID)
			for _, param := range spec.Params {
				if param.Required && param.Default == nil {
					entry.Mitigate += " --bind " + param.Name + "=..."
				}
			}
		}
		listing = append(listing, entry)
	}
	sort.Slice(listing, func(i, j int) bool { return listing[i].ID < listing[j].ID })
	return listing
}

// noPlaybookCatalog is response.playbooks none: no learned program, playbook note or reference reaches the
// automatic stage or the agent. The built-in source restore (added by the responder loop) and the designer-owned
// health objective stay.
type noPlaybookCatalog struct{}

func (noPlaybookCatalog) Programs(accepted program.ProgramRegistry) program.ProgramRegistry {
	if accepted == nil {
		return nil
	}
	kept := map[string]bool{}
	for _, spec := range accepted.List() {
		if !learnedPlaybook(spec.ID) {
			kept[spec.ID] = true
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return onlyPrograms{ProgramRegistry: accepted, ids: kept}
}

func (noPlaybookCatalog) Snapshot(accepted *contracts.OperationalMemorySnapshot) *contracts.OperationalMemorySnapshot {
	if accepted == nil {
		return nil
	}
	snapshot := proto.Clone(accepted).(*contracts.OperationalMemorySnapshot) //assertcheck:ok proto.Clone of a T returns a T
	stripLearnedSnapshot(snapshot)
	return snapshot
}

// CheckoutExclusions leave learned playbook, library and corpus files out of the responder's checkout without
// deleting them. Outcomes stay: they are the controller's incident history, and the snapshot already strips the
// earlier attempts that name a learned playbook.
func (noPlaybookCatalog) CheckoutExclusions() []string {
	return []string{
		layout.PlaybooksDir + "/*",
		"!" + layout.PlaybookDir(layout.HealthObjectivePlaybook) + "/",
		layout.LibrariesDir + "/",
		layout.CorpusDir + "/",
	}
}

func (noPlaybookCatalog) AgentRequest(request *contracts.IncidentRequest) {
	if request == nil {
		return
	}
	for _, finding := range request.Findings {
		finding.PlaybookIds = slices.DeleteFunc(finding.PlaybookIds, learnedPlaybook)
	}
	request.SurfacedPlaybooks = slices.DeleteFunc(request.SurfacedPlaybooks, func(surfaced *contracts.SurfacedPlaybook) bool {
		return learnedPlaybook(surfaced.GetPlaybookId())
	})
	// A prior outcome that applied a learned playbook is that playbook's evidence: its summaries name it.
	request.RelevantOutcomes = slices.DeleteFunc(request.RelevantOutcomes, func(prior *contracts.PriorOutcomeEvidence) bool {
		return slices.ContainsFunc(prior.GetAppliedPlaybookIds(), learnedPlaybook)
	})
	request.InitialProgramRuns = slices.DeleteFunc(request.InitialProgramRuns, func(run *contracts.ProgramRun) bool {
		return learnedPlaybook(run.GetProgramId())
	})
	if coverage := request.PlaybookCoverage; coverage != nil {
		coverage.Matches = slices.DeleteFunc(coverage.Matches, func(match *contracts.PlaybookMatch) bool { return learnedPlaybook(match.GetPlaybookId()) })
		coverage.Unresolved = slices.DeleteFunc(coverage.Unresolved, func(verdict *contracts.PlaybookVerdict) bool { return learnedPlaybook(verdict.GetPlaybookId()) })
	}
	for _, stage := range request.PriorStages {
		stage.Diagnoses = slices.DeleteFunc(stage.Diagnoses, func(verdict *contracts.PlaybookVerdict) bool { return learnedPlaybook(verdict.GetPlaybookId()) })
		stage.Mitigations = slices.DeleteFunc(stage.Mitigations, func(mitigation *contracts.StageMitigation) bool {
			return learnedPlaybook(mitigation.GetPlaybookId())
		})
	}
	request.MemorySnapshot = noPlaybookCatalog{}.Snapshot(request.MemorySnapshot)
}

// AgentTool strips the learned playbook references a tool response carries beyond its registry: detector playbook
// hints on findings (detection reads them, so only the agent's copy loses them) and program trust, an outcome
// counter of learned memory. Program runs and menu options come from the response's registry, which holds no
// learned program, so the agent's own checkout playbooks stay usable.
func (noPlaybookCatalog) AgentTool(response ToolResponse) ToolResponse {
	for _, findings := range []*[]sdk.Finding{&response.Findings, &response.BeforeFindings, &response.ControllerFindings, &response.NewSinceDispatch, &response.Drift} {
		*findings = slices.Clone(*findings)
		for index := range *findings {
			finding := &(*findings)[index]
			finding.Playbooks = slices.DeleteFunc(slices.Clone(finding.Playbooks), func(reference string) bool {
				id, err := layout.PlaybookID(reference)
				return err != nil || learnedPlaybook(id)
			})
		}
	}
	response.Trust = nil
	response.Playbooks = nil
	return response
}

func (noPlaybookCatalog) Listing(program.ProgramRegistry, func(string) string) []PlaybookListing {
	return nil
}

// stripLearnedSnapshot removes learned playbooks and references to them from a memory snapshot in place.
func stripLearnedSnapshot(snapshot *contracts.OperationalMemorySnapshot) {
	if snapshot == nil {
		return
	}
	var learned []string
	for _, playbook := range snapshot.Playbooks {
		if learnedPlaybook(playbook.GetId()) {
			learned = append(learned, playbook.GetId())
		}
	}
	// The index is generated from every playbook directory; with none it would only list learned ones.
	snapshot.PlaybookIndexMarkdown = ""
	snapshot.Playbooks = slices.DeleteFunc(snapshot.Playbooks, func(playbook *contracts.MemoryPlaybook) bool { return learnedPlaybook(playbook.GetId()) })
	for _, detector := range snapshot.Detectors {
		for _, id := range detector.PossiblePlaybookIds {
			if learnedPlaybook(id) && !slices.Contains(learned, id) {
				learned = append(learned, id)
			}
		}
		detector.PossiblePlaybookIds = slices.DeleteFunc(detector.PossiblePlaybookIds, learnedPlaybook)
	}
	for _, attempt := range snapshot.EarlierAttempts {
		attempt.Changes = slices.DeleteFunc(attempt.Changes, func(change string) bool { return namesPlaybook(change, learned) })
		attempt.Findings = slices.DeleteFunc(attempt.Findings, func(finding *contracts.IncidentFinding) bool {
			return namesPlaybook(finding.GetStatement()+"\n"+finding.GetSeenIn()+"\n"+finding.GetReasoning(), learned)
		})
	}
}

// namesPlaybook reports whether text names one of the playbook IDs as a whole word.
func namesPlaybook(text string, ids []string) bool {
	word := func(b byte) bool { return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '_' }
	for _, id := range ids {
		for start := 0; ; {
			index := strings.Index(text[start:], id)
			if index < 0 {
				break
			}
			index += start
			end := index + len(id)
			if (index == 0 || !word(text[index-1])) && (end == len(text) || !word(text[end])) {
				return true
			}
			start = index + 1
		}
	}
	return false
}
