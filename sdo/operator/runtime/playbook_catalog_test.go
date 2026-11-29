package runtime

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
)

type catalogTestProgram struct{ spec program.ProgramSpec }

func (p catalogTestProgram) Spec() program.ProgramSpec { return p.spec }
func (p catalogTestProgram) Diagnose(context.Context, program.ReadView, program.Bindings) (program.Verdict, error) {
	return program.Verdict{Result: program.NoMatch}, nil
}
func (p catalogTestProgram) Mitigate(context.Context, program.ReadView, program.Bindings) (program.Plan, error) {
	return program.Plan{}, nil
}

func catalogTestRegistry(t *testing.T, ids ...string) program.ProgramRegistry {
	t.Helper()
	var diagnosers []program.Diagnoser
	var mitigators []program.Mitigator
	for _, id := range ids {
		p := catalogTestProgram{spec: program.ProgramSpec{ID: id, Params: []program.ParamSpec{{Name: "target", Kind: program.Kind("Deployment"), Required: true}}}}
		diagnosers, mitigators = append(diagnosers, p), append(mitigators, p)
	}
	registry, err := program.NewRegistry(diagnosers, mitigators)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func catalogOf(edit func(*settings.Components)) PlaybookCatalog {
	components := DefaultComposition().Selected
	edit(&components)
	return composeComponents(components).Playbooks
}

var (
	playbooksNone = func(c *settings.Components) { c.LearnedPlaybooks, c.FrozenMemory = false, true }
	detectorsOff  = func(c *settings.Components) {
		c.Incidents, c.Detectors, c.FrozenMemory = settings.IncidentsPaged, settings.DetectorsOff, true
	}
	defaultSettings = func(*settings.Components) {}
)

func specIDs(registry program.ProgramRegistry) []string {
	if registry == nil {
		return nil
	}
	var ids []string
	for _, spec := range registry.List() {
		ids = append(ids, spec.ID)
	}
	return ids
}

// The learned catalog passes accepted memory through: today's behaviour.
func TestLearnedCatalogPassesAcceptedMemoryThrough(t *testing.T) {
	catalog := catalogOf(defaultSettings)
	registry := catalogTestRegistry(t, "restart-worker")
	if got := specIDs(catalog.Programs(registry)); !slices.Equal(got, []string{"restart-worker"}) {
		t.Fatalf("Programs = %v", got)
	}
	snapshot := catalogTestSnapshot()
	if got := catalog.Snapshot(snapshot); !proto.Equal(got, catalogTestSnapshot()) {
		t.Fatalf("Snapshot changed: %v", got)
	}
	if got := catalog.CheckoutExclusions(); len(got) != 0 {
		t.Fatalf("CheckoutExclusions = %v", got)
	}
	request := catalogTestRequest()
	catalog.AgentRequest(request)
	if !proto.Equal(request, catalogTestRequest()) {
		t.Fatalf("AgentRequest changed the request: %v", request)
	}
	response := catalogTestToolResponse()
	if got := catalog.AgentTool(response); len(got.ProgramRuns) != 2 || len(got.Findings[0].Playbooks) != 3 || len(got.Trust) != 1 {
		t.Fatalf("AgentTool changed the response: %+v", got)
	}
	if got := catalog.Listing(registry, func(string) string { return "" }); got != nil {
		t.Fatalf("Listing = %v, want nil (the menu ranks by findings)", got)
	}
}

// With playbooks none no learned program, playbook note or reference reaches the response or the agent; the
// built-in source restore and the designer-owned health objective stay.
func TestNoPlaybookCatalogKeepsOnlyBuiltinAndDesignerPlaybooks(t *testing.T) {
	catalog := catalogOf(playbooksNone)
	if got := catalog.Programs(catalogTestRegistry(t, "restart-worker")); got != nil && len(got.List()) > 0 {
		t.Fatalf("Programs = %v, want no learned program", specIDs(got))
	}
	if got := catalog.Programs(nil); got != nil {
		t.Fatalf("Programs(nil) = %v", got)
	}
	// The loop adds the built-in source restore beside whatever the catalog gives it.
	loop := NewResponderLoop(IncidentRequest{IncidentID: "i"}, catalog.Programs(catalogTestRegistry(t, "restart-worker")), nil, nil, PlanExecutor{}, 1)
	if got := specIDs(loop.Programs); !slices.Equal(got, []string{SourceRestoreID}) {
		t.Fatalf("loop programs = %v, want only %s", got, SourceRestoreID)
	}

	snapshot := catalog.Snapshot(catalogTestSnapshot())
	if snapshot.GetPlaybookIndexMarkdown() != "" {
		t.Fatalf("playbook index kept: %q", snapshot.GetPlaybookIndexMarkdown())
	}
	if len(snapshot.GetPlaybooks()) != 1 || snapshot.GetPlaybooks()[0].GetId() != layout.HealthObjectivePlaybook {
		t.Fatalf("playbooks = %v, want only the health objective", snapshot.GetPlaybooks())
	}
	if got := snapshot.GetDetectors()[0].GetPossiblePlaybookIds(); !slices.Equal(got, []string{layout.HealthObjectivePlaybook}) {
		t.Fatalf("detector playbook IDs = %v", got)
	}
	attempt := snapshot.GetEarlierAttempts()[0]
	if !slices.Equal(attempt.GetChanges(), []string{"scaled deployment/api to 2"}) || len(attempt.GetFindings()) != 1 {
		t.Fatalf("earlier attempt kept a learned playbook reference: %v", attempt)
	}
	if !proto.Equal(catalogTestSnapshot(), catalogTestSnapshot()) || len(catalogTestSnapshot().GetPlaybooks()) != 2 {
		t.Fatal("Snapshot must not edit the accepted snapshot")
	}

	exclusions := catalog.CheckoutExclusions()
	for _, want := range []string{layout.PlaybooksDir + "/*", "!" + layout.PlaybookDir(layout.HealthObjectivePlaybook) + "/", layout.LibrariesDir + "/", layout.CorpusDir + "/",
		layout.OutcomesDir + "/", layout.DetectorsDir + "/learned/"} {
		if !slices.Contains(exclusions, want) {
			t.Fatalf("CheckoutExclusions = %v, missing %q", exclusions, want)
		}
	}

	request := catalogTestRequest()
	catalog.AgentRequest(request)
	if got := request.GetFindings()[0].GetPlaybookIds(); !slices.Equal(got, []string{layout.HealthObjectivePlaybook, SourceRestoreID}) {
		t.Fatalf("finding playbook IDs = %v", got)
	}
	if len(request.GetSurfacedPlaybooks()) != 1 || request.GetSurfacedPlaybooks()[0].GetPlaybookId() != SourceRestoreID {
		t.Fatalf("surfaced playbooks = %v", request.GetSurfacedPlaybooks())
	}
	if len(request.GetRelevantOutcomes()) != 1 || request.GetRelevantOutcomes()[0].GetIncidentId() != "plain" {
		t.Fatalf("relevant outcomes = %v, want only the outcome that applied no learned playbook", request.GetRelevantOutcomes())
	}
	if len(request.GetInitialProgramRuns()) != 1 || request.GetInitialProgramRuns()[0].GetProgramId() != SourceRestoreID {
		t.Fatalf("initial program runs = %v", request.GetInitialProgramRuns())
	}
	if len(request.GetPlaybookCoverage().GetMatches()) != 1 || len(request.GetPlaybookCoverage().GetUnresolved()) != 0 {
		t.Fatalf("coverage = %v", request.GetPlaybookCoverage())
	}
	stage := request.GetPriorStages()[0]
	if len(stage.GetDiagnoses()) != 1 || len(stage.GetMitigations()) != 1 {
		t.Fatalf("prior stage = %v", stage)
	}
	if len(request.GetMemorySnapshot().GetPlaybooks()) != 1 {
		t.Fatalf("request snapshot playbooks = %v", request.GetMemorySnapshot().GetPlaybooks())
	}

	response := catalog.AgentTool(catalogTestToolResponse())
	if got := response.Findings[0].Playbooks; !slices.Equal(got, []string{layout.HealthObjectivePlaybook, SourceRestoreID}) {
		t.Fatalf("tool finding playbooks = %v", got)
	}
	// Program runs, revisions and menu options come from the response's registry, which holds no learned program
	// (above); the agent's own checkout playbooks stay usable. Trust is learned memory: none reaches the agent.
	if len(response.Trust) != 0 {
		t.Fatalf("tool trust %v", response.Trust)
	}
	if got := catalog.Listing(catalogTestRegistry(t, "restart-worker"), func(string) string { return "" }); got != nil {
		t.Fatalf("Listing = %v", got)
	}
}

// The playbook-free catalog hides learned detectors from the agent: their findings, evaluations and snapshot entries
// (named for their playbook, describing it), and free text of prior outcomes or handoffs naming a learned playbook.
func TestNoPlaybookCatalogHidesLearnedDetectors(t *testing.T) {
	catalog := catalogOf(func(c *settings.Components) { c.LearnedPlaybooks = false })
	learnedSpec := sdk.DetectorSpec{ID: "worker-stuck", Class: sdk.DetectorClassLearned}
	if catalog.AgentDetector(learnedSpec) || !catalog.AgentDetector(sdk.DetectorSpec{ID: "availability", Class: sdk.DetectorClassHealth}) {
		t.Fatal("the playbook-free catalog must hide learned detectors and only them")
	}
	if !catalogOf(func(*settings.Components) {}).AgentDetector(learnedSpec) {
		t.Fatal("the learned catalog hides a learned detector")
	}
	request := &contracts.IncidentRequest{
		Findings:        []*contracts.Finding{{DetectorId: "worker-stuck", Summary: "stuck"}, {DetectorId: "availability", Summary: "down"}},
		DetectorHistory: []*contracts.DetectorEvaluation{{DetectorId: "worker-stuck"}, {DetectorId: "availability"}},
		RelevantOutcomes: []*contracts.PriorOutcomeEvidence{
			{IncidentId: "named", RepairActionSummaries: []string{"ran restart-worker by hand"}},
			{IncidentId: "plain", RepairActionSummaries: []string{"scaled api"}},
		},
		PriorStages: []*contracts.StageReport{{HandoffState: &contracts.HandoffState{AppliedPlaybookIds: []string{"restart-worker", SourceRestoreID}}}},
		MemorySnapshot: &contracts.OperationalMemorySnapshot{
			Playbooks: []*contracts.MemoryPlaybook{{Id: "restart-worker", Markdown: "restart"}},
			Detectors: []*contracts.MemoryDetector{
				{Id: "worker-stuck", DetectorClass: string(sdk.DetectorClassLearned), PossiblePlaybookIds: []string{"restart-worker"}, Description: "learned"},
				{Id: "availability", DetectorClass: string(sdk.DetectorClassHealth)},
			},
		},
	}
	catalog.AgentRequest(request)
	if len(request.GetFindings()) != 1 || request.GetFindings()[0].GetDetectorId() != "availability" || len(request.GetDetectorHistory()) != 1 {
		t.Fatalf("findings %v, history %v: the learned detector reached the agent", request.GetFindings(), request.GetDetectorHistory())
	}
	if len(request.GetRelevantOutcomes()) != 1 || request.GetRelevantOutcomes()[0].GetIncidentId() != "plain" {
		t.Fatalf("relevant outcomes = %v", request.GetRelevantOutcomes())
	}
	if got := request.GetPriorStages()[0].GetHandoffState().GetAppliedPlaybookIds(); !slices.Equal(got, []string{SourceRestoreID}) {
		t.Fatalf("handoff applied playbooks = %v", got)
	}
	if detectors := request.GetMemorySnapshot().GetDetectors(); len(detectors) != 1 || detectors[0].GetId() != "availability" {
		t.Fatalf("snapshot detectors = %v", detectors)
	}
}

// With no findings to rank by (paged incidents) the agent gets every playbook, name-sorted, each with its own
// description and commands, and no ranking.
func TestListingCatalogListsEveryPlaybookUnranked(t *testing.T) {
	catalog := catalogOf(detectorsOff)
	registry := withSourceRestore(catalogTestRegistry(t, "zeta-fix", "alpha-fix", "mid-fix"), nil)
	if got := specIDs(catalog.Programs(registry)); len(got) != 4 {
		t.Fatalf("Programs = %v", got)
	}
	descriptions := map[string]string{"alpha-fix": "Alpha.", "mid-fix": "Mid.", "zeta-fix": "Zeta."}
	listing := catalog.Listing(registry, func(id string) string { return descriptions[id] })
	var ids []string
	for _, entry := range listing {
		ids = append(ids, entry.ID)
		if entry.Description != descriptions[entry.ID] || entry.Diagnose != "sdo diagnose "+entry.ID || entry.Mitigate != "sdo mitigate "+entry.ID+" --bind target=..." {
			t.Fatalf("entry = %+v", entry)
		}
	}
	if !slices.Equal(ids, []string{"alpha-fix", "mid-fix", "zeta-fix"}) {
		t.Fatalf("listing = %v, want every learned playbook sorted by name", ids)
	}
	if catalogOf(func(c *settings.Components) { detectorsOff(c); c.Detectors = settings.DetectorsClues }).Listing(registry, func(string) string { return "" }) == nil {
		t.Fatal("paged incidents with detector clues carry no findings either; they list too")
	}
	if catalogOf(func(c *settings.Components) { detectorsOff(c); playbooksNone(c) }).Listing(registry, func(string) string { return "" }) != nil {
		t.Fatal("playbooks none lists nothing")
	}
}

func catalogTestSnapshot() *contracts.OperationalMemorySnapshot {
	return &contracts.OperationalMemorySnapshot{
		AcceptedCommit: "c", PlaybookIndexMarkdown: "# Playbooks\n\n- [Restart](restart-worker/README.md)\n",
		Playbooks: []*contracts.MemoryPlaybook{{Id: "restart-worker", Markdown: "restart"}, {Id: layout.HealthObjectivePlaybook, Markdown: "objective"}},
		Detectors: []*contracts.MemoryDetector{{Id: "d", PossiblePlaybookIds: []string{"restart-worker", layout.HealthObjectivePlaybook}}},
		EarlierAttempts: []*contracts.EarlierAttempt{{IncidentId: "e", Changes: []string{"applied restart-worker to deployment/api", "scaled deployment/api to 2"}, Findings: []*contracts.IncidentFinding{
			{Kind: "observation", Statement: "the restart-worker playbook matched", SeenIn: "sdo diagnose"},
			{Kind: "observation", Statement: "api pods crash on start", SeenIn: "kubectl logs"},
		}}},
	}
}

func catalogTestRequest() *contracts.IncidentRequest {
	runs := func(ids ...string) []*contracts.ProgramRun {
		var out []*contracts.ProgramRun
		for _, id := range ids {
			out = append(out, &contracts.ProgramRun{ProgramId: id, Verdict: &contracts.Verdict{Result: contracts.Verdict_RESULT_NO_MATCH}, Duration: durationpb.New(0)})
		}
		return out
	}
	return &contracts.IncidentRequest{
		IncidentId:        "i",
		Findings:          []*contracts.Finding{{DetectorId: "d", PlaybookIds: []string{"restart-worker", layout.HealthObjectivePlaybook, SourceRestoreID}}},
		SurfacedPlaybooks: []*contracts.SurfacedPlaybook{{PlaybookId: "restart-worker"}, {PlaybookId: SourceRestoreID}},
		RelevantOutcomes: []*contracts.PriorOutcomeEvidence{
			{IncidentId: "learned", AppliedPlaybookIds: []string{"restart-worker"}, RepairActionSummaries: []string{"restart-worker applied"}},
			{IncidentId: "plain", RepairActionSummaries: []string{"scaled api"}},
		},
		InitialProgramRuns: runs("restart-worker", SourceRestoreID),
		PlaybookCoverage: &contracts.PlaybookCoverage{
			Matches:    []*contracts.PlaybookMatch{{PlaybookId: "restart-worker"}, {PlaybookId: SourceRestoreID}},
			Unresolved: []*contracts.PlaybookVerdict{{PlaybookId: "restart-worker", Result: "unknown"}},
		},
		PriorStages: []*contracts.StageReport{{Stage: "deterministic",
			Diagnoses:   []*contracts.PlaybookVerdict{{PlaybookId: "restart-worker", Result: "match"}, {PlaybookId: SourceRestoreID, Result: "no_match"}},
			Mitigations: []*contracts.StageMitigation{{PlaybookId: "restart-worker", Result: "skipped"}, {PlaybookId: SourceRestoreID, Result: "skipped"}},
		}},
		MemorySnapshot: catalogTestSnapshot(),
	}
}

func catalogTestToolResponse() ToolResponse {
	return ToolResponse{
		Command:     "menu",
		Findings:    []sdk.Finding{{DetectorID: "d", Playbooks: []string{"restart-worker", layout.HealthObjectivePlaybook, SourceRestoreID}}},
		ProgramRuns: []ProgramRun{{ProgramID: "restart-worker"}, {ProgramID: SourceRestoreID}},
		Trust:       map[string]ProgramTrust{"restart-worker": {}},
		ProgramRevisions: map[string]string{
			"restart-worker": "r1", SourceRestoreID: "builtin",
		},
		Menu: &contracts.MitigationMenu{Options: []*contracts.MitigationOption{
			{OptionId: "program-a", ProgramId: "restart-worker"}, {OptionId: "program-b", ProgramId: SourceRestoreID},
		}},
		MenuCommands:   map[string]string{"program-a": "sdo mitigate restart-worker", "program-b": "sdo mitigate source-restore"},
		MenuParameters: map[string][]MenuParameter{"program-a": nil, "program-b": nil},
	}
}

// Detected incidents with response.playbooks listed: the agent sees every learned playbook, listed unranked beside
// the findings-bound menu, the response keeps them for sdo diagnose and mitigate, and no automatic stage runs.
func TestListedPlaybooksOnDetectedIncidentsListAndRunNoStage(t *testing.T) {
	listed := func(c *settings.Components) { c.ListedPlaybooks, c.BuiltinRestoreAuto = true, false }
	catalog := catalogOf(listed)
	registry := withSourceRestore(catalogTestRegistry(t, "zeta-fix", "alpha-fix"), nil)
	if got := specIDs(catalog.Programs(registry)); len(got) != 3 {
		t.Fatalf("Programs = %v, want every learned playbook and the built-in restore", got)
	}
	var ids []string
	for _, entry := range catalog.Listing(registry, func(string) string { return "" }) {
		ids = append(ids, entry.ID)
	}
	if !slices.Equal(ids, []string{"alpha-fix", "zeta-fix"}) {
		t.Fatalf("listing = %v, want every learned playbook sorted by name", ids)
	}
	components := DefaultComposition().Selected
	listed(&components)
	if got := composeComponents(components).ResponseStages([]string{"deterministic", "agent"}); !slices.Equal(got, []string{"agent"}) {
		t.Fatalf("listed playbooks stages = %v, want the agent alone", got)
	}
	if DefaultComposition().Playbooks.Listing(registry, func(string) string { return "" }) != nil {
		t.Fatal("detected incidents with learned playbooks keep the findings-bound menu alone")
	}
}
