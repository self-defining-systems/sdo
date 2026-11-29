package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/sdk"
)

// IncidentSource is how incidents enter and leave the controller: SDO's detectors (detectedIncidents) or an external
// pager (pagedIncidents). The composition root picks one (Composition.Incidents); every decision that differs
// between the two is a method here, so the controller and the responder loop never test a mode.
type IncidentSource interface {
	// beforeObservation runs first in every observation tick. It reports whether the tick goes on to run detectors,
	// gate probes and drift.
	beforeObservation(ctx context.Context, c *Controller, now time.Time) (observe bool, err error)
	// admitsFindings reports whether a detector finding may open, join or refresh an incident. Otherwise findings are
	// tracked for the candidate view only.
	admitsFindings() bool
	// joinsPages reports whether a page read during observation joins or opens a detected incident.
	joinsPages() bool
	// openPage admits an external page as a new incident (Controller.OpenExternalIncident).
	openPage(c *Controller, now time.Time, alert ExternalIncident) error
	// close closes the open incident when the source's closing condition holds and reports whether the alert set
	// closed it on this observation.
	close(ctx, observationCtx context.Context, c *Controller, now time.Time, snapshot sdk.DetectionContext, observationErr error) bool
	// closesOnReturn reports that the responder's return alone closes the incident, so the controller wakes for it.
	closesOnReturn() bool
	// verify answers the controller's `sdo verify` for a running responder.
	verify(ctx context.Context, c *Controller, incidentID string, result *IncidentResult) ToolResponse
	// responderTool answers a responder tool the source owns; ok is false when the loop handles the command.
	responderTool(ctx context.Context, l *ResponderLoop, command string, response ToolResponse) (ToolResponse, bool)
	// responderAnswer bounds what any responder tool answer claims about detectors (Handle applies it to every answer).
	responderAnswer(ToolResponse) ToolResponse
	// responderDetectors are the detectors a responder loop of this source evaluates (sdo detect, the candidate
	// view), given the controller's (Composition.ResponderLoop): none for a paged incident unless clues keep them.
	responderDetectors(controller []sdk.Detector) []sdk.Detector
	// detectSignal is whether any detector reading reaches the responder: `sdo detect` renders the candidate view
	// (and so investigator briefs) and `sdo detect --wait` can see a change's effect only when it is live.
	detectSignal() contracts.DetectSignal
	// holdsStartup reports whether a new install holds incidents until it was seen healthy (response.startup_bound).
	holdsStartup() bool
	// stageHandoff reports whether an automatic stage that applied nothing hands the incident to the agent at once.
	stageHandoff() bool
	// admitsRequest reports whether a persisted incident request came from this source; RestoreState refuses others.
	admitsRequest(*contracts.IncidentRequest) bool
	// agentTerms is what the responder is told about how the incident opened and when to return
	// (responder_return.go), given the page the request carries and the opening the findings provider gives an
	// alert-opened incident.
	agentTerms(page pageEntry, alerts contracts.IncidentOpening) agentTerms
}

// detectedIncidents opens incidents on detector openers (and pages that join them) and closes one when its alert set
// has recovered.
type detectedIncidents struct {
	// pages lets a page read during observation join or open an incident; watch-only responds to none.
	pages bool
}

func (detectedIncidents) beforeObservation(context.Context, *Controller, time.Time) (bool, error) {
	return true, nil
}
func (detectedIncidents) admitsFindings() bool { return true }
func (d detectedIncidents) joinsPages() bool   { return d.pages }
func (detectedIncidents) openPage(*Controller, time.Time, ExternalIncident) error {
	return fmt.Errorf("external incident entry is disabled")
}
func (detectedIncidents) close(ctx, observationCtx context.Context, c *Controller, now time.Time, snapshot sdk.DetectionContext, observationErr error) bool {
	return c.closeRecoveredIncident(ctx, observationCtx, now, snapshot, observationErr)
}
func (detectedIncidents) closesOnReturn() bool { return false }
func (detectedIncidents) verify(ctx context.Context, c *Controller, incidentID string, result *IncidentResult) ToolResponse {
	return c.detectorVerification(ctx, incidentID, result)
}
func (detectedIncidents) responderTool(_ context.Context, _ *ResponderLoop, _ string, response ToolResponse) (ToolResponse, bool) {
	return response, false
}
func (detectedIncidents) responderAnswer(response ToolResponse) ToolResponse { return response }
func (detectedIncidents) responderDetectors(controller []sdk.Detector) []sdk.Detector {
	return controller
}
func (detectedIncidents) detectSignal() contracts.DetectSignal {
	return contracts.DetectSignal_DETECT_SIGNAL_LIVE
}
func (detectedIncidents) holdsStartup() bool { return true }
func (detectedIncidents) stageHandoff() bool { return true }
func (detectedIncidents) admitsRequest(request *contracts.IncidentRequest) bool {
	return request.GetExternalMessage() == ""
}

// agentTerms: SDO decides Recovered on the alert set, so the agent returns only to give up, unless the incident
// carries a page, which no detector clears: Recovered is judged after the responder returned.
func (d detectedIncidents) agentTerms(page pageEntry, alerts contracts.IncidentOpening) agentTerms {
	live := d.detectSignal()
	switch page {
	case pageOpening:
		return agentTerms{Opening: contracts.IncidentOpening_INCIDENT_OPENING_PAGE, Return: contracts.ResponderReturn_RESPONDER_RETURN_WHEN_FIXED, Signal: live}
	case pageJoined:
		return agentTerms{Opening: alerts, Return: contracts.ResponderReturn_RESPONDER_RETURN_WHEN_FIXED, Signal: live}
	}
	return agentTerms{Opening: alerts, Return: contracts.ResponderReturn_RESPONDER_RETURN_GIVE_UP, Signal: live}
}

// pagedIncidents opens an incident only on an external page and closes it when the responder returns. Detectors,
// when wired (clues), are tracked for the candidate view and never open, join or close an incident.
type pagedIncidents struct {
	// clues keeps detectors observing as clues behind the page.
	clues bool
}

// beforeObservation closes a returned incident and reads the inbox once. Inbox content the contract refuses is
// logged once per reason; it never stops the controller.
func (p pagedIncidents) beforeObservation(ctx context.Context, c *Controller, now time.Time) (bool, error) {
	c.maybeCloseIncident(ctx, now, nil)
	if c.ExternalIncidents != nil {
		alert, err := c.ExternalIncidents(ctx)
		if err == nil && alert != nil {
			err = c.openExternalIncident(now, *alert)
		}
		switch {
		case err == nil || errors.Is(err, ErrExternalIncidentBusy):
			c.rejectedExternalIncident = ""
		case errors.Is(err, ErrInvalidExternalIncident):
			if reason := err.Error(); reason != c.rejectedExternalIncident {
				c.rejectedExternalIncident = reason
				slog.Warn("external_incident_rejected", "error", reason)
			}
		default:
			return false, err
		}
	}
	if !p.clues {
		c.refreshIncidentView(now, false)
	}
	return p.clues, nil
}
func (pagedIncidents) admitsFindings() bool { return false }
func (pagedIncidents) joinsPages() bool     { return false }
func (pagedIncidents) openPage(c *Controller, now time.Time, alert ExternalIncident) error {
	return c.openExternalIncident(now, alert)
}
func (pagedIncidents) close(_, _ context.Context, c *Controller, now time.Time, _ sdk.DetectionContext, _ error) bool {
	c.closeExternalIncident(now)
	return false
}
func (pagedIncidents) closesOnReturn() bool { return true }

// verify is a paged incident's `sdo verify` from the controller (the result check): no detector verifies a page;
// the responder's own verify re-runs the Diagnose of the playbooks it applied (responderTool).
func (p pagedIncidents) verify(context.Context, *Controller, string, *IncidentResult) ToolResponse {
	return ToolResponse{Command: "verify", VerificationStatus: VerificationAwaitingResponderCompletion,
		Summary: "External incident. " + p.agentTerms(noPage, 0).returnSentence()}
}

// responderTool answers check and verify for a paged incident, and detect unless clues give it the candidate view.
// Verify re-runs the Diagnose of every playbook the agent applied this incident and reports their verdicts.
func (p pagedIncidents) responderTool(ctx context.Context, l *ResponderLoop, command string, response ToolResponse) (ToolResponse, bool) {
	if command != "check" && command != "verify" && (command != "detect" || p.clues) {
		return response, false
	}
	response.VerificationStatus = VerificationAwaitingResponderCompletion
	response.Summary = "External incident: investigate with live reads. " + p.agentTerms(noPage, 0).returnSentence()
	if command == "verify" && l != nil {
		runs, err := l.appliedPlaybookDiagnoses(ctx)
		if err != nil {
			response.Error = "diagnose the applied playbooks: " + err.Error()
		}
		response.ProgramRuns = runs
		response.Summary += appliedPlaybookSummary(runs)
	}
	return response, true
}

// responderAnswer withholds detector authority from every answer: no detector verifies a page.
func (pagedIncidents) responderAnswer(response ToolResponse) ToolResponse {
	response.Healthy, response.DetectorStates, response.IncidentVerified = false, nil, nil
	response.VerificationStatus = VerificationAwaitingResponderCompletion
	return response
}
func (p pagedIncidents) responderDetectors(controller []sdk.Detector) []sdk.Detector {
	if !p.clues {
		return nil
	}
	return controller
}
func (p pagedIncidents) detectSignal() contracts.DetectSignal {
	if p.clues {
		return contracts.DetectSignal_DETECT_SIGNAL_LIVE
	}
	return contracts.DetectSignal_DETECT_SIGNAL_NONE
}
func (pagedIncidents) holdsStartup() bool { return false }
func (pagedIncidents) stageHandoff() bool { return false }
func (pagedIncidents) admitsRequest(request *contracts.IncidentRequest) bool {
	return request.GetExternalMessage() != ""
}

// agentTerms: an external alert opened the incident, and the responder's return closes it.
func (p pagedIncidents) agentTerms(pageEntry, contracts.IncidentOpening) agentTerms {
	return agentTerms{Opening: contracts.IncidentOpening_INCIDENT_OPENING_EXTERNAL, Return: contracts.ResponderReturn_RESPONDER_RETURN_WHEN_FIXED,
		Signal: p.detectSignal()}
}

// incidents is the controller's incident source.
func (c *Controller) incidents() IncidentSource { return c.config.Composition.Incidents }

// agentTerms are the loop's terms for a request (responder_return.go): the opening its task carries and when its
// return matters. Tool outputs render the return sentence from them.
func (l *ResponderLoop) agentTerms(request IncidentRequest) agentTerms {
	return l.Incidents.agentTerms(pageEntryOf(request.Page, request.OpeningKeys), l.view().Findings.AlertOpening())
}
