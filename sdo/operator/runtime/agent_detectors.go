package runtime

import (
	"slices"

	"sdo.dev/operator/sdk"
)

// agentDetectors keeps the detectors the playbook catalog hides from the agent (PlaybookCatalog.AgentDetector) out of
// the responder loop: the loop never evaluates them, and their findings and evaluations are dropped from every
// controller copy the loop receives (its request, the controller's current evidence and cached findings), so no
// tool answer or page is rendered from them. The controller still runs them: detection, incident opening, closure,
// telemetry and outcomes read its own copies. With every detector visible it changes nothing.
type agentDetectors struct {
	hidden map[string]bool
}

func newAgentDetectors(catalog PlaybookCatalog, detectors []sdk.Detector) agentDetectors {
	hidden := map[string]bool{}
	for _, detector := range detectors {
		if spec := detector.Spec(); catalog != nil && !catalog.AgentDetector(spec) {
			hidden[spec.ID] = true
		}
	}
	return agentDetectors{hidden: hidden}
}

// detectors are the detectors the loop may evaluate.
func (a agentDetectors) detectors(detectors []sdk.Detector) []sdk.Detector {
	if len(a.hidden) == 0 {
		return detectors
	}
	return slices.DeleteFunc(slices.Clone(detectors), func(detector sdk.Detector) bool { return a.hidden[detector.Spec().ID] })
}

func (a agentDetectors) findings(findings []sdk.Finding) []sdk.Finding {
	if len(a.hidden) == 0 {
		return findings
	}
	return slices.DeleteFunc(slices.Clone(findings), func(finding sdk.Finding) bool { return a.hidden[finding.DetectorID] })
}

// request is the loop's copy of a controller request.
func (a agentDetectors) request(request IncidentRequest) IncidentRequest {
	if len(a.hidden) == 0 {
		return request
	}
	request.Findings = a.findings(request.Findings)
	request.DetectorHistory = slices.DeleteFunc(slices.Clone(request.DetectorHistory), func(evaluation DetectorEvaluation) bool {
		return a.hidden[evaluation.DetectorID]
	})
	return request
}

// evidence is the loop's copy of the controller's current evidence.
func (a agentDetectors) evidence(request *IncidentRequest) *IncidentRequest {
	if request == nil || len(a.hidden) == 0 {
		return request
	}
	filtered := a.request(*request)
	return &filtered
}

// tool is the loop's copy of a controller-rendered findings answer.
func (a agentDetectors) tool(response ToolResponse) ToolResponse {
	if len(a.hidden) == 0 {
		return response
	}
	response.Findings, response.Drift = a.findings(response.Findings), a.findings(response.Drift)
	response.BeforeFindings, response.ControllerFindings = a.findings(response.BeforeFindings), a.findings(response.ControllerFindings)
	response.NewSinceDispatch = a.findings(response.NewSinceDispatch)
	response.DetectorStates = slices.DeleteFunc(slices.Clone(response.DetectorStates), func(evaluation DetectorEvaluation) bool {
		return a.hidden[evaluation.DetectorID]
	})
	return response
}

// isolatesMemory reports whether the agent is kept from learned memory: its checkout leaves memory out, and its pod
// mounts no compiled accepted memory (worker_registry.KubernetesExecutor.IsolatedMemory).
func (v ResponderView) isolatesMemory() bool {
	return len(v.resolved().Playbooks.CheckoutExclusions()) > 0
}
