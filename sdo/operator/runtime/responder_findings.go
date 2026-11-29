package runtime

import (
	"maps"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/memory/layout"
)

// shownFindings passes SDO's findings to the agent unchanged (response.findings shown).
type shownFindings struct{}

func (shownFindings) AgentRequest(*contracts.IncidentRequest) {}
func (shownFindings) AlertOpening() contracts.IncidentOpening {
	return contracts.IncidentOpening_INCIDENT_OPENING_ALERTS
}
func (shownFindings) AgentTool(response ToolResponse) ToolResponse               { return response }
func (shownFindings) AgentEvidence(request IncidentRequest) IncidentRequest      { return request }
func (shownFindings) AgentBriefs(briefs []investigatorBrief) []investigatorBrief { return briefs }
func (shownFindings) AgentReflection(*contracts.ReflectionRequest)               {}
func (shownFindings) CheckoutExclusions() []string                               { return nil }
func (shownFindings) RestoreTask(controller *IncidentRequest, task *contracts.IncidentRequest) {
	controller.InitialProgramRuns = nil
	for _, run := range task.GetInitialProgramRuns() {
		controller.InitialProgramRuns = append(controller.InitialProgramRuns, programRunState(run))
	}
	controller.PlaybookCoverage = cloneCoverage(task.GetPlaybookCoverage())
	controller.PriorStages = cloneStageReports(task.GetPriorStages())
	controller.Findings = findingsState(task.GetFindings())
}

// withoutDetectorSource is a findings provider whose task also withholds the detector source: a paged incident's
// detectors never open, join or close it, whichever findings its agent sees.
type withoutDetectorSource struct{ FindingsProvider }

func (f withoutDetectorSource) AgentRequest(request *contracts.IncidentRequest) {
	f.FindingsProvider.AgentRequest(request)
	if request.GetMemorySnapshot() != nil {
		request.MemorySnapshot = proto.Clone(request.MemorySnapshot).(*contracts.OperationalMemorySnapshot) //assertcheck:ok proto.Clone of a T returns a T
		request.MemorySnapshot.Detectors = nil
	}
}

// hiddenFindings keeps every detector finding from the agent (response.findings hidden): the agent learns only
// that an incident is open in its namespace (the task's opening says SDO withholds its findings) and investigates
// with live reads. Detection, incident opening, the automatic stage and closure still read the controller's own
// copies.
type hiddenFindings struct{}

func (hiddenFindings) AlertOpening() contracts.IncidentOpening {
	return contracts.IncidentOpening_INCIDENT_OPENING_ALERTS_WITHHELD
}

// hiddenFindingsNotice stands where a findings page would be.
const hiddenFindingsNotice = "SDO does not show its detector findings in this configuration. An incident is open in this application's namespace; investigate it with live reads (kubectl, sdo metrics, sdo logs, sdo traces, sdo source)."

// hiddenRecoveryWithdrawn replaces the name of the alert that withdrew a verified recovery.
const hiddenRecoveryWithdrawn = "an alert of this incident failed again after recovery was verified"

func (hiddenFindings) AgentRequest(request *contracts.IncidentRequest) {
	request.Findings, request.DetectorHistory, request.DriftEvents, request.StateChanges = nil, nil, nil, nil
	request.SurfacedPlaybooks, request.RelevantOutcomes, request.InitialProgramRuns, request.PlaybookCoverage = nil, nil, nil, nil
	request.OpeningKeys, request.StandingKeys, request.JoinedKeys, request.PassingTests = nil, nil, nil, nil
	request.RecentChanges, request.LatePages = nil, nil
	request.PriorStages = stageReportsWithoutFindings(request.PriorStages)
	request.PriorSession, _, _ = strings.Cut(request.PriorSession, priorSessionFailingHeader)
	request.PriorSession = strings.TrimRight(request.PriorSession, "\n")
	if request.GetMemorySnapshot() != nil {
		// Earlier attempts are chosen by the incident's opening keys.
		request.MemorySnapshot = proto.Clone(request.MemorySnapshot).(*contracts.OperationalMemorySnapshot)
		request.MemorySnapshot.EarlierAttempts = nil
	}
}

func stageReportsWithoutFindings(reports []*contracts.StageReport) []*contracts.StageReport {
	reports = cloneStageReports(reports)
	for _, report := range reports {
		report.RemainingFindingFingerprints, report.ClearedFindingFingerprints, report.HandoffKeys = nil, nil, nil
		for _, mitigation := range report.GetMitigations() {
			mitigation.ClearedFindingFingerprints, mitigation.RemainingFindingFingerprints = nil, nil
		}
	}
	return reports
}

// hiddenToolFindingFields are the ToolResponse fields that carry or are rendered from findings; hidden findings
// remove or rewrite each. hiddenToolKeptFields carry none. Every field is in exactly one set (a test checks).
var (
	hiddenToolFindingFields = map[string]bool{
		"Text": true, "Data": true, "Summary": true, "Burst": true, "Finish": true, "VerificationBlockers": true,
		"UnexplainedRemovalBlockers": true, "Drift": true, "BeforeFindings": true, "ControllerFindings": true,
		"NewSinceDispatch": true, "Progress": true, "RecoveryWithdrawn": true, "MitigationHealth": true,
		"ProgramRuns": true, "Findings": true, "DriftEvents": true, "DetectorStates": true, "Menu": true,
		"MenuParameters": true, "MenuCommands": true,
	}
	// Playbooks is the catalog's unranked complete listing: it names no finding.
	hiddenToolKeptFields = map[string]bool{
		"Playbooks": true, "NextCommands": true,
		"VerificationStatus": true, "MemoryCheckReport": true, "MemoryCheckTimedOut": true, "DataEffects": true,
		"ActionReports": true, "ProgramRevisions": true, "Provenance": true, "OptionReports": true,
		"IncidentVerified": true, "FailureReason": true, "Receipt": true, "MitigationRoundsUsed": true,
		"MitigationRoundsAllowed": true, "ResponseLoopsUsed": true, "ResponseLoopsAllowed": true, "RolloutPending": true,
		"MenuExecution": true, "Report": true, "Session": true, "Command": true, "Source": true, "Error": true,
		"PlanID": true, "ApplicationID": true, "Patches": true, "ProgramRunsOmitted": true,
		"ProgramRunsUnrelatedOmitted": true, "LoopsUsed": true, "LoopsAllowed": true, "TargetedHealthy": true,
		"Healthy": true, "Unresolved": true, "Trust": true,
	}
	// hiddenFreeTextCommands answer from live reads, playbook programs or SDO's own write records: their text and
	// summary never quote a finding. Every other command's text is a findings page or summary and is replaced.
	hiddenFreeTextCommands = map[string]bool{
		"source": true, "metrics": true, "logs": true, "traces": true, "session-open": true,
		"session-checkpoint": true, "finish": true, "plan": true, "menu": true, "report": true, "diagnose": true,
	}
	// hiddenPageCommands render a page of findings, alerts or the candidate view; the notice stands in its place.
	hiddenPageCommands = map[string]bool{
		"status": true, "detect": true, "check": true, "changes": true, "timeline": true, "map": true, "investigations": true,
	}
)

func (hiddenFindings) AgentTool(response ToolResponse) ToolResponse {
	response.Findings, response.Drift, response.NewSinceDispatch = nil, nil, nil
	response.BeforeFindings, response.ControllerFindings = nil, nil
	response.Progress, response.DriftEvents, response.DetectorStates, response.Burst = nil, nil, nil, nil
	response.VerificationBlockers, response.UnexplainedRemovalBlockers = nil, nil
	if response.MitigationHealth != nil {
		health := *response.MitigationHealth
		health.Findings, health.TargetedFindings, health.TargetedFindingFingerprints = nil, nil, nil
		response.MitigationHealth = &health
	}
	if len(response.ProgramRuns) > 0 {
		response.ProgramRuns = slices.Clone(response.ProgramRuns)
		for index := range response.ProgramRuns {
			response.ProgramRuns[index].FindingFingerprint = ""
		}
	}
	if response.RecoveryWithdrawn != "" {
		response.RecoveryWithdrawn = hiddenRecoveryWithdrawn
	}
	if response.Finish != nil && response.Finish.Message != "" {
		answer := *response.Finish
		answer.Message = "SDO's verdict: not recovered. The incident is still open; SDO does not show which alerts fail.\n\n" + NotRecoveredAsk
		response.Finish = &answer
	}
	hideUnexplainedRemovalOptions(&response)
	switch {
	case hiddenFreeTextCommands[response.Command]:
	case hiddenPageCommands[response.Command]:
		response.Text, response.Data, response.Summary = hiddenFindingsNotice, nil, hiddenFindingsNotice
	default:
		response.Text, response.Data, response.Summary = "", nil, hiddenOutcomeSummary(response)
	}
	if response.Error != "" {
		response.Summary = response.Error
	}
	return response
}

// hiddenOutcomeSummary says how a write or a verification left the incident, without naming an alert.
func hiddenOutcomeSummary(response ToolResponse) string {
	switch {
	case response.IncidentVerified != nil:
		return response.Command + ": SDO verified that this incident recovered"
	case response.Healthy:
		return response.Command + ": no alert of this incident fails now; SDO closes it once recovery holds"
	default:
		return response.Command + ": this incident is not recovered; investigate with live reads"
	}
}

// hideUnexplainedRemovalOptions drops the menu's unexplained-object removals: each is offered for a drift finding.
func hideUnexplainedRemovalOptions(response *ToolResponse) {
	if response.Menu == nil {
		return
	}
	menu := proto.Clone(response.Menu).(*contracts.MitigationMenu)
	response.MenuParameters, response.MenuCommands = maps.Clone(response.MenuParameters), maps.Clone(response.MenuCommands)
	menu.Options = slices.DeleteFunc(menu.Options, func(option *contracts.MitigationOption) bool {
		if option.GetProgramId() != unexplainedRemovalProgramID {
			return false
		}
		delete(response.MenuParameters, option.GetOptionId())
		delete(response.MenuCommands, option.GetOptionId())
		return true
	})
	response.Menu = menu
}

func (hiddenFindings) AgentEvidence(request IncidentRequest) IncidentRequest {
	request.Findings, request.DriftEvents, request.PlaybookCoverage, request.SurfacedPlaybooks = nil, nil, nil, nil
	request.OpeningKeys, request.JoinedKeys, request.StandingKeys = nil, nil, nil
	return request
}

func (hiddenFindings) AgentBriefs([]investigatorBrief) []investigatorBrief { return nil }

func (f hiddenFindings) AgentReflection(request *contracts.ReflectionRequest) {
	if closure := request.GetClosure(); closure != nil {
		if closure.GetRequest() != nil {
			f.AgentRequest(closure.Request)
		}
		closure.FinalDetectorStates, closure.LearnedDetectorStates, closure.PartialDetectorStates = nil, nil, nil
		closure.DetectorTimeline, closure.FinalStateChanges = nil, nil
		closure.LearnedDetectorFiredBeforeDispatch, closure.LearnedDetectorFiredAfterDispatch, closure.NoLearnedDetectorFired = false, false, false
		if result := closure.GetResult(); result != nil {
			result.FinalDetectorStates, result.UnresolvedFindings, result.DriftEvents, result.DriftReprompt = nil, nil, nil, nil
			result.ProgramToolCalls = nil
			result.VerificationEvidence = slices.DeleteFunc(result.VerificationEvidence, func(evidence *contracts.VerificationEvidence) bool {
				return evidence.GetName() == controllerResponseVerification
			})
		}
		if closure.GetRecoveryVerification() != nil {
			closure.RecoveryVerification.OpeningKeys, closure.RecoveryVerification.JoinedKeys = nil, nil
		}
	}
	if outcome := request.GetOutcome(); outcome != nil {
		outcome.DetectorHistory, outcome.Findings, outcome.FinalHealthDetectorState, outcome.DriftEvents = nil, nil, nil, nil
		outcome.SurfacedPlaybooks, outcome.PlaybookCoverage = nil, nil
		// Recorded tool calls keep SDO's findings; the closing turn is the session that made them.
		outcome.ProgramToolCalls = nil
		outcome.PriorStages = stageReportsWithoutFindings(outcome.PriorStages)
	}
	if request.GetMemorySnapshot() != nil {
		request.MemorySnapshot = proto.Clone(request.MemorySnapshot).(*contracts.OperationalMemorySnapshot)
		request.MemorySnapshot.EarlierAttempts = nil
	}
}

// CheckoutExclusions leave past outcomes and captured corpus cases out of the incident checkout: each records
// SDO's findings of an earlier incident (its opening keys, detector history and each join's alerts), which the
// task already withholds as earlier attempts and relevant outcomes.
func (hiddenFindings) CheckoutExclusions() []string {
	return []string{layout.OutcomesDir + "/", layout.CorpusDir + "/"}
}

// RestoreTask keeps the controller's copies: a hidden-findings task carries none of them.
func (hiddenFindings) RestoreTask(*IncidentRequest, *contracts.IncidentRequest) {}
