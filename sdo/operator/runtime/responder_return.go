package runtime

import (
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
)

// agentTerms is what the responder is told about its incident: how it opened (IncidentRequest.opening) and when
// its return matters (IncidentRequest.responder_return). The composition chooses both: the incident source
// (IncidentSource.agentTerms), given the opening the findings provider gives an alert-opened incident
// (FindingsProvider.AlertOpening). The worker renders the first message's return line from them, and every
// Go-rendered sentence that tells the agent when to return comes from this file (an architecture test keeps it so).
type agentTerms struct {
	Opening contracts.IncidentOpening
	Return  contracts.ResponderReturn
}

// pageEntry is the page an incident request carries: none, the page that opened the incident, or one that joined
// an alert-opened incident.
type pageEntry int

const (
	noPage pageEntry = iota
	pageOpening
	pageJoined
)

// pageEntryOf reads the page a request carries from its page text and opening alert keys.
func pageEntryOf(page string, openingKeys []string) pageEntry {
	switch {
	case page == "":
		return noPage
	case len(openingKeys) == 0:
		return pageOpening
	}
	return pageJoined
}

// requestIncidentSource is the incident source of a request when no composition supplied one (a test or a tool
// replay): a paged request without clues, otherwise detected, so a paged request never gains detector authority.
func requestIncidentSource(externalMessage string) IncidentSource {
	if externalMessage != "" {
		return pagedIncidents{}
	}
	return detectedIncidents{pages: true}
}

// The sentences that tell the agent when to return.
const (
	// returnGiveUp: SDO decides Recovered on the alert set and then moves the session to its closing turn.
	returnGiveUp = "SDO decides recovery and ends your work when it holds; until then, return only to give up."
	// returnWhenFixedPaged: no detector verifies an external incident; the responder's return closes it.
	returnWhenFixedPaged = "No detector verifies this incident, so your return closes it: return `completed` once you verify the reported problem is fixed, or `failed` to give up."
	// returnWhenFixedPage: no detector clears a page; SDO judges Recovered only after the responder returned.
	returnWhenFixedPage = "No detector clears a page: SDO judges recovery after you return, once the alert set stays clear for the stability window. Return `completed` once you verify the reported problem is fixed, or `failed` to give up."
	// returnAfterRecovered is the recovered notice: SDO refuses writes once Recovered holds, and the session moves
	// to its closing turn when it returns.
	returnAfterRecovered = "recovered: SDO refuses writes now; return unless a test of this incident fails"
)

// returnSentence is the one sentence that tells the agent when to return under these terms.
func (t agentTerms) returnSentence() string {
	switch {
	case t.Return != contracts.ResponderReturn_RESPONDER_RETURN_WHEN_FIXED:
		return returnGiveUp
	case t.Opening == contracts.IncidentOpening_INCIDENT_OPENING_EXTERNAL:
		return returnWhenFixedPaged
	}
	return returnWhenFixedPage
}

// returnClause is the short form of returnSentence a line of `sdo detect` carries.
func (t agentTerms) returnClause() string {
	if t.Return == contracts.ResponderReturn_RESPONDER_RETURN_WHEN_FIXED {
		return "no detector clears it; return `completed` once you verify the reported problem is fixed, or `failed` to give up"
	}
	return "SDO decides recovery; until then, return only to give up"
}

// verifiedHealthy is the clause a verification that found health clear ends with: what the agent does next.
func (t agentTerms) verifiedHealthy() string {
	if t.Return == contracts.ResponderReturn_RESPONDER_RETURN_WHEN_FIXED {
		return "return `completed` once you verify the reported problem is fixed"
	}
	return "SDO ends your work once recovery holds"
}
