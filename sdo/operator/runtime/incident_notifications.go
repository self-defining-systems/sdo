package runtime

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"sdo.dev/operator/notify"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/requestmetrics"
	"sdo.dev/operator/sdk/traffic"
)

// Notifications tell the people on call about every alert onset and recovery
// (alert_firing, alert_resolved: symptom_pages.go), whatever the incidents
// do, and, as context (status info), what the incident transitions decided:
// an incident opened and closed. They change no transition: they are emitted
// where the transition is made, after it, and never reach the agent. The runtime knows only
// notify.Event and notify.Sink; the transports (webhook, Kubernetes Events)
// are supplied by the composition root through RuntimeOptions.Notifiers.
//
// Each incident notification is sent once: incident_opened when the save
// that holds the incident is durable (with incident_opened lifecycle
// telemetry), once more after a restart that restored the open incident (same
// ID, so a sink or receiver drops it); a close once per incident. Joins and
// late pages change the incident, not what is paged: the alert that joined or
// paged late already sent its alert_firing.

// SetNotifier attaches the incident notification sink. incidentPage locates
// the incident view SDO publishes (the controller state ConfigMap as
// NAMESPACE/NAME); every notification carries it.
func (c *Controller) SetNotifier(sink notify.Sink, incidentPage string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.notifier, c.incidentPage = sink, incidentPage
	if c.stateRestored {
		c.renotifyOpenedLocked()
	}
}

// renotifyOpenedLocked repeats incident_opened for a restored open incident:
// the process may have died after the save and before the notification left.
func (c *Controller) renotifyOpenedLocked() {
	request := c.currentIncidentRequest
	if c.notifier == nil || !c.incidentOpen || request == nil || c.incidentDetectedAt.IsZero() {
		return
	}
	c.notifier.Notify(c.openedNotificationLocked(request, c.incidentDetectedAt))
}

func (c *Controller) notifyLocked(event notify.Event) {
	if c.notifier != nil {
		c.notifier.Notify(event)
	}
}

// openedNotificationLocked is the incident_opened notification of request.
func (c *Controller) openedNotificationLocked(request *IncidentRequest, at time.Time) notify.Event {
	alerts := requestAlerts(request, openingKeys(request))
	event := c.notificationLocked(notify.Opened, request, at, alerts, "")
	if text := pageText(*request); text != "" && len(alerts) == 0 {
		event.Page = boundText(text, 1000)
	}
	return event
}

// closedNotificationLocked is the incident_closed notification: the whole
// alert set, and how the incident ended.
func (c *Controller) closedNotificationLocked(request *IncidentRequest, at time.Time, outcome string) notify.Event {
	event := c.notificationLocked(notify.Closed, request, at, requestAlerts(request, alertKeys(request)), "")
	event.Outcome = outcome
	return event
}

func (c *Controller) notificationLocked(kind notify.Kind, request *IncidentRequest, at time.Time, alerts []notify.Alert, discriminator string) notify.Event {
	detected := request.DetectedAt
	if detected.IsZero() {
		detected = c.incidentDetectedAt
	}
	if alerts == nil {
		alerts = []notify.Alert{}
	}
	return notify.Event{
		Schema: notify.Schema, ID: contentAddressedID("notification", request.IncidentID, string(kind), discriminator),
		Kind: kind, Status: notify.StatusInfo, IncidentID: request.IncidentID, Application: c.config.Application,
		Namespace: c.config.Namespace, At: at.UTC(), DetectedAt: detected.UTC(), Alerts: alerts,
		Summary: notificationSummary(kind, request.IncidentID, alerts, pageText(*request)), IncidentPage: c.incidentPage,
	}
}

// requestAlerts are the alerts of keys, from the findings the request holds.
// A key without a finding (a persisted request that lost it) still appears.
func requestAlerts(request *IncidentRequest, keys []string) []notify.Alert {
	alerts := make([]notify.Alert, 0, len(keys))
	for _, key := range keys {
		alert := notify.Alert{Key: key}
		for _, finding := range request.Findings {
			if findingKey(finding) == key {
				alert = notificationAlert(alertBaseline(*request, finding), request.DetectedAt)
				break
			}
		}
		alerts = append(alerts, alert)
	}
	return alerts
}

// notificationAlert describes one finding for a human: what fails, which user
// journey or route, on which object, and since when.
func notificationAlert(finding sdk.Finding, detected time.Time) notify.Alert {
	alert := notify.Alert{
		Key: findingKey(finding), Detector: finding.DetectorID, Rule: finding.RuleID,
		Description: boundText(finding.Summary, 300),
	}
	if ref := finding.PrimaryResource; ref.Name != "" {
		alert.Resource = ref.Kind + "/" + ref.Name
	}
	if scenario, ok := strings.CutPrefix(finding.RuleID, traffic.RuleIDPrefix); ok && isProbeFinding(finding) {
		alert.Journey = scenario
	}
	if finding.RuleID == requestmetrics.RuleErrors {
		alert.Route = boundText(cmp.Or(metaString(finding.Metadata, "route"), metaString(finding.Metadata, "operation")), 200)
	}
	first := firstFailure(finding.Metadata)
	if first.IsZero() {
		first = detected
	}
	if !first.IsZero() {
		first = first.UTC()
		alert.FirstFailureAt = &first
	}
	return alert
}

func notificationSummary(kind notify.Kind, incident string, alerts []notify.Alert, page string) string {
	var what []string
	for _, alert := range alerts {
		label := alert.Description
		if label == "" {
			label = alert.Key
		}
		switch {
		case alert.Journey != "":
			label = "user test " + alert.Journey + ": " + label
		case alert.Route != "":
			label = "route " + alert.Route + ": " + label
		}
		what = append(what, label)
	}
	if len(what) == 0 && page != "" {
		what = append(what, "page: "+page)
	}
	var head string
	switch kind {
	case notify.Opened:
		head = fmt.Sprintf("incident %s opened", incident)
	case notify.Closed:
		head = fmt.Sprintf("incident %s closed", incident)
	case notify.Firing, notify.Resolved:
		head = map[notify.Kind]string{notify.Firing: "alert firing", notify.Resolved: "alert resolved"}[kind]
		if incident != "" {
			head += fmt.Sprintf(" (incident %s open)", incident)
		}
	}
	return boundText(head+": "+strings.Join(what, "; "), 1000)
}

func boundText(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit-3]) + "..."
	}
	return text
}
