package runtime

import (
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
)

// The incident-source parts of the composition root: which incident source is wired, whether the detector source
// is, and how a watch-only composition responds. Implementations live in incident_sources.go.

// newIncidentSource is the incident source the selection makes (incident_sources.go).
func newIncidentSource(components settings.Components) IncidentSource {
	if components.Incidents == settings.IncidentsPaged {
		return pagedIncidents{clues: components.Detectors == settings.DetectorsClues}
	}
	return detectedIncidents{pages: components.Responds}
}

// ResponderLoop is a responder loop of this composition, the only constructor of one (a concurrent read copies its
// parent's): the incident source answers the tools it owns and bounds every answer's detector claims, the loop
// evaluates the detectors the source keeps of the controller's, and the view shapes what the agent reads.
func (c Composition) ResponderLoop(request IncidentRequest, programs program.ProgramRegistry, provider SnapshotProvider, detectors []sdk.Detector, executor PlanExecutor, maxBatches int, options ResponderLoopOptions) (*ResponderLoop, error) {
	// The agent never sees a detector the catalog withholds (a learned detector with playbooks none).
	agentSees := newAgentDetectors(c.Playbooks, detectors)
	loop, err := newResponderLoop(agentSees.request(request), programs, provider, executor, maxBatches, options)
	if err != nil {
		return nil, err
	}
	loop.Incidents, loop.Detectors, loop.View = c.Incidents, agentSees.detectors(c.Incidents.responderDetectors(detectors)), c.View
	return loop, nil
}

// Detectors is the detector set the controller runs, given the accepted memory's: none when detectors are off (the
// detector source is not wired).
func (c Composition) Detectors(accepted []sdk.Detector) []sdk.Detector {
	if c.Selected.Detectors == settings.DetectorsOff {
		return nil
	}
	return accepted
}

// ObservesWorkload reports whether the workload is observed for detectors: synthetic traffic and the state baseline
// run whenever detectors are wired, as openers or as clues.
func (c Composition) ObservesWorkload() bool { return c.Selected.Detectors != settings.DetectorsOff }

// DriftDetection reports whether the controller watches for drift from the accepted source: detected incidents only.
func (c Composition) DriftDetection() bool { return c.Selected.Incidents == settings.IncidentsDetected }

// HealthyBaseline reports whether the controller adopts a healthy reachability baseline: detected incidents only.
func (c Composition) HealthyBaseline() bool {
	return c.Selected.Incidents == settings.IncidentsDetected
}

// Responds reports whether a responder session works incidents. Watch-only wires an idle dispatcher instead
// (Dispatcher), so nothing waits for a session's final result.
func (c Composition) Responds() bool { return c.Selected.Responds }

// Dispatcher is the response dispatcher the controller uses, given the configured one: watch-only replaces it with
// one that idles until the incident ends.
func (c Composition) Dispatcher(configured Dispatcher) Dispatcher {
	if !c.Selected.Responds {
		return watchOnlyDispatcher{}
	}
	return configured
}

// FrozenMemory reports whether the broker learns nothing (every mode but operate).
func (c Composition) FrozenMemory() bool { return c.Selected.FrozenMemory }

// PlainResponder reports whether the responder is a plain agent on the incident page (response.page_only): its
// worker runs without sdo commands, skills or memory, and no closing or cleanup turn follows.
func (c Composition) PlainResponder() bool { return c.Selected.PlainResponder }
