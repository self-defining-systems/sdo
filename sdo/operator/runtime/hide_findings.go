package runtime

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/sdk"
)

// detection.hide_findings_from_agent (with detection.pages_only) is a
// benchmark arm that measures what SDO's detector findings are worth to the
// agent. The agent is told the page and nothing SDO's detectors found; it keeps
// its cluster access (kubectl, pod logs, exec) and the application's own
// metrics, logs and traces. SDO itself still uses them: the page's incident
// carries the active findings as clues (page.go), so the automatic stage
// matches learned playbooks through their own Diagnose and applies them as on
// any page under pages_only. Every agent-reachable surface is covered here or
// at its owner:
//
//   - the opening incident: the encoded agent task is hiddenFindingsRequest of
//     it (kubernetes_job_dispatcher.go); the task's request ConfigMap holds
//     that same payload;
//   - the agent's sdo commands: hiddenToolResponse below, at ResponderLoop.Handle
//     (the stage's own calls pass); the menu offers no finding-bound option
//     (listMenu);
//   - corpus captures in the session directory name no finding (captureFindings);
//   - investigators: none start (run.go), since each is briefed on a candidate node;
//   - the Kubernetes proxy every agent call goes through refuses SDO's control
//     namespace and cluster-wide lists of kinds that can hold SDO state
//     (kubeproxy.Config.HiddenNamespaces, from the sidecar's --hidden-namespaces).
//
// With the setting off nothing here runs.

// FindingsHiddenText is every hidden sdo command's answer.
const FindingsHiddenText = "SDO's detector output is hidden in this run. Use kubectl, pod logs and exec, and the application's own metrics, logs and traces (sdo metrics, sdo logs, sdo traces, sdo source)."

// PageReturnLine tells a responder working a page that it must return: no
// detector clears a page, so Recovered is judged only after the responder
// returned (awaitsResponderReturn). sdo detect shows it on every page; with
// findings hidden, status and detect answer it before FindingsHiddenText.
const PageReturnLine = "page: no detector clears a page; Recovered is judged after you return, once the alert set stays clear for the stability window. Return when it is fixed."

// hiddenFindingsCommands are the sdo commands whose answer stays available: the
// application's own telemetry, intended source state and the worker's session
// protocol (not agent commands).
var hiddenFindingsAllowed = []string{"source", "metrics", "logs", "traces", "session-open", "session-checkpoint"}

// hiddenFindingsRequest is the incident as the agent's task carries it: its
// identity, workspace, deadline, page and application context, and nothing a
// detector, the automatic stage or an earlier response found.
func hiddenFindingsRequest(request IncidentRequest) IncidentRequest {
	request.OpeningKeys, request.StandingKeys, request.JoinedKeys = nil, nil, nil
	request.Findings, request.DriftEvents, request.DetectorHistory = nil, nil, nil
	request.SurfacedPlaybooks, request.RelevantOutcomes = nil, nil
	request.PassingTests, request.RecentChanges, request.StateChanges = nil, nil, nil
	request.InitialProgramRuns, request.PlaybookCoverage = nil, nil
	request.PriorResponseProgress, request.PriorStages = nil, nil
	return request
}

// hiddenToolResponse answers one sdo command under hide_findings_from_agent.
// Allowed and playbook-scoped commands run as usual and lose every structured
// detector field (the loop never refreshes its findings from the controller's
// evidence, so a menu or diagnose sees none);
// verify keeps only its healthy bit; on a page status and detect answer
// PageReturnLine (detect --wait at once: a page is not Recovered before the
// responder returns); otherwise detect --wait waits only for Recovered; every
// other command answers FindingsHiddenText. No hidden answer carries a healthy
// bit.
func (l *ResponderLoop) hiddenToolResponse(ctx context.Context, request ToolRequest) ToolResponse {
	page := l.workingAPage()
	switch {
	case page && (request.Command == "status" || request.Command == "detect" && request.ProgramID == "" && request.Name == ""):
		text := PageReturnLine + "\n" + FindingsHiddenText
		return ToolResponse{Command: request.Command, Text: text, Summary: PageReturnLine, findingsHidden: true}
	case slices.Contains(hiddenFindingsAllowed, request.Command):
		return withoutDetectorFields(l.handle(ctx, request))
	case request.Command == "verify":
		verified := l.handle(ctx, request)
		state := "unhealthy"
		if verified.Healthy {
			state = "healthy"
		}
		response := ToolResponse{Command: request.Command, Healthy: verified.Healthy, VerificationStatus: verified.VerificationStatus,
			Summary: "verification: " + state + " (details are hidden in this run)"}
		if verified.Error != "" {
			response.Error, response.Summary = "verification unavailable", "verification unavailable"
		}
		return response
	case request.Command == "detect" && request.WaitSeconds != 0:
		return l.hiddenWait(ctx, request)
	case playbookScoped(request):
		// The named playbook's own runs (its diagnose verdict) are what the agent asked for.
		response := l.handle(ctx, request)
		runs := response.ProgramRuns
		response = withoutDetectorFields(response)
		response.ProgramRuns = runs
		return response
	}
	return ToolResponse{Command: request.Command, Text: FindingsHiddenText, Summary: FindingsHiddenText, findingsHidden: true}
}

// workingAPage reports an incident only the responder's return can make
// Recovered (a page).
func (l *ResponderLoop) workingAPage() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return awaitsResponderReturn(&l.Request)
}

// playbookScoped reports a command that runs or lists one learned playbook the
// agent named (`sdo diagnose NAME`, `sdo menu NAME`, `sdo mitigate NAME`): the
// way an agent uses a playbook by hand. It stays available with findings hidden
// and answers without detector fields; with no NAME these commands show
// detector output and stay hidden.
func playbookScoped(request ToolRequest) bool {
	switch request.Command {
	case "diagnose", "menu":
		return request.ProgramID != ""
	case "mitigate":
		// The CLI sends `sdo mitigate NAME --bind ...` as targets.
		return request.Selection != nil || request.SelectionSet != nil || len(request.Targets) > 0
	}
	return false
}

// hiddenWait is `sdo detect --wait` with findings hidden: it returns when the
// incident is Recovered or the time passes, and says only which.
func (l *ResponderLoop) hiddenWait(ctx context.Context, request ToolRequest) ToolResponse {
	if request.WaitSeconds < 0 || request.WaitSeconds > detectMaxWaitSeconds {
		return ToolResponse{Command: request.Command, Error: fmt.Sprintf("--wait must be between 1 and %d seconds", detectMaxWaitSeconds)}
	}
	clock := timerClock(l.WaitClock)
	started := clock.Now()
	deadline := started.Add(time.Duration(request.WaitSeconds * float64(time.Second)))
	line := ""
	for {
		if l.detectIncidentRecovered() {
			line = fmt.Sprintf("wait: after %ds, recovered: SDO is ending your incident work", int64(clock.Now().Sub(started).Round(time.Second)/time.Second))
			break
		}
		remaining := deadline.Sub(clock.Now())
		if remaining <= 0 || waitOnClock(ctx, clock, min(detectPollInterval, remaining)) != nil {
			line = fmt.Sprintf("wait: not recovered after %ds", int64(clock.Now().Sub(started).Round(time.Second)/time.Second))
			break
		}
	}
	text := strings.Join([]string{line, FindingsHiddenText}, "\n")
	return ToolResponse{Command: request.Command, Text: text, Summary: line, findingsHidden: true}
}

// withoutDetectorFields clears every structured field that carries a finding,
// a detector state or a verification of the alert set.
func withoutDetectorFields(response ToolResponse) ToolResponse {
	response.Drift, response.BeforeFindings, response.ControllerFindings, response.NewSinceDispatch = nil, nil, nil, nil
	response.Findings, response.DriftEvents, response.DetectorStates, response.ProgramRuns = nil, nil, nil, nil
	response.Progress, response.IncidentVerified, response.PriorStages, response.VerificationBlockers = nil, nil, nil, nil
	response.MitigationHealth, response.Burst, response.Healthy = nil, nil, false
	response.UnexplainedRemovalBlockers, response.TargetedHealthy, response.Unresolved = nil, false, false
	response.findingsHidden = true
	return response
}

// captureFindings are the findings whose objects and routes a corpus capture
// names: none with findings hidden, since captures land in the agent's
// session directory.
func captureFindings(hide bool, findings []sdk.Finding) []sdk.Finding {
	if hide {
		return nil
	}
	return findings
}

// agentInvestigators is response.investigators, or none under
// hide_findings_from_agent: every investigator is briefed on a detector's
// candidate node.
func agentInvestigators(policy settings.Config) int {
	if policy.Detection.HideFindingsFromAgent {
		return 0
	}
	return policy.Response.Investigators
}
