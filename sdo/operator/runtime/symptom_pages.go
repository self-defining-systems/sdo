package runtime

import (
	"fmt"
	"log/slog"
	"time"

	"sdo.dev/operator/notify"
	"sdo.dev/operator/sdk"
)

// Symptom pages tell the people on call about every alert, one key at a
// time, whatever the incidents do: a failing user test, failing user traffic
// on a route, or a Kubernetes failure condition (the findings that open
// incidents). A key that starts failing (after its detector's persistence
// policy) sends alert_firing; once it has passed for the closure stability
// window it sends alert_resolved. A key that fails again inside that window
// is the same outage and sends nothing. The incident lifecycle (open, join,
// Recovered, dispatch) never gates, suppresses or delays a page: an incident
// that stays open for hours on one stuck key still lets every later outage
// page. The open incident's ID rides along as context. The only hold is the
// install's start-up period, the same one that holds incidents: an install
// that has never been seen healthy pages nothing until it has, then pages
// every key still failing.
//
// The state is in memory. After a restart a key that is failing pages again
// with the same ID (the ID derives from the durable activation count), so a
// receiver drops the repeat; a key that cleared just before the restart
// sends no resolved.
type symptomPage struct {
	finding    sdk.Finding
	activation int
	firingSent bool
	// clearedAt is when the key last cleared; zero while it fails.
	clearedAt time.Time
}

// symptomKeys are the keys of findings that page: the openers.
func (c *Controller) symptomKeys(findings []sdk.Finding, changes FindingChanges) map[string]bool {
	keys := map[string]bool{}
	consider := func(finding sdk.Finding) {
		key := findingKey(finding)
		if _, seen := keys[key]; !seen {
			keys[key] = c.opens(finding)
		}
	}
	for _, finding := range findings {
		consider(finding)
	}
	for _, transition := range changes.Transitions {
		consider(transition.Finding)
	}
	return keys
}

// pageSymptomsLocked advances the symptom pages of one detector's evaluation.
// pages names the keys that page (symptomKeys). The caller holds c.mu.
func (c *Controller) pageSymptomsLocked(detectorID string, now time.Time, findings []sdk.Finding, changes FindingChanges, pages map[string]bool) {
	if c.symptoms == nil {
		c.symptoms = map[string]*symptomPage{}
	}
	for _, transition := range changes.Transitions {
		key := findingKey(transition.Finding)
		if !pages[key] {
			continue
		}
		page := c.symptoms[key]
		switch transition.Event {
		case FiringActivated:
			if page != nil && !page.clearedAt.IsZero() && now.Sub(page.clearedAt) < c.config.ClosureStabilityWindow {
				page.clearedAt, page.finding = time.Time{}, transition.Finding
				continue
			}
			c.symptoms[key] = &symptomPage{finding: transition.Finding, activation: transition.Sequence}
		case FiringCleared:
			if page == nil {
				continue
			}
			if !page.firingSent {
				delete(c.symptoms, key)
				continue
			}
			page.clearedAt = now
		}
	}
	// A key active in the tracker with no page (failing when the controller
	// restarted) is an outage too.
	for _, finding := range findings {
		key := findingKey(finding)
		if !pages[key] || finding.Status != sdk.FindingActive || c.symptoms[key] != nil {
			continue
		}
		state, ok := c.tracker.states[key]
		if !ok || !state.Active {
			continue
		}
		c.symptoms[key] = &symptomPage{finding: finding, activation: state.Activations}
	}
	holding := c.startup.holding(now)
	for key, page := range c.symptoms {
		if page.finding.DetectorID != detectorID {
			continue
		}
		if !page.clearedAt.IsZero() {
			if now.Sub(page.clearedAt) >= c.config.ClosureStabilityWindow {
				c.notifyLocked(c.symptomNotificationLocked(notify.Resolved, key, page, now))
				delete(c.symptoms, key)
			}
			continue
		}
		if !page.firingSent && !holding {
			page.firingSent = true
			slog.Info("alert_firing_paged", "finding_key", key, "activation", page.activation)
			c.notifyLocked(c.symptomNotificationLocked(notify.Firing, key, page, now))
		}
	}
}

// symptomNotificationLocked is the alert_firing or alert_resolved page of one
// key. Its ID is stable per (key, outage, kind).
func (c *Controller) symptomNotificationLocked(kind notify.Kind, key string, page *symptomPage, at time.Time) notify.Event {
	status := notify.StatusFiring
	if kind == notify.Resolved {
		status = notify.StatusResolved
	}
	alert := notificationAlert(page.finding, time.Time{})
	detected := at
	if alert.FirstFailureAt != nil {
		detected = *alert.FirstFailureAt
	}
	event := notify.Event{
		Schema: notify.Schema, ID: contentAddressedID("notification", string(kind), key, fmt.Sprint(page.activation)),
		Kind: kind, Status: status, Application: c.config.Application, Namespace: c.config.Namespace,
		At: at.UTC(), DetectedAt: detected.UTC(), Alerts: []notify.Alert{alert}, IncidentPage: c.incidentPage,
	}
	if request := c.currentIncidentRequest; c.incidentOpen && request != nil {
		event.IncidentID = request.IncidentID
	}
	event.Summary = notificationSummary(kind, event.IncidentID, event.Alerts, "")
	return event
}
