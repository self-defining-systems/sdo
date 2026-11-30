package runtime

import (
	"fmt"
	"log/slog"
	"sort"
	"time"

	"sdo.dev/operator/notify"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/traffic"
)

// Monitor pages are SDO's own channel for the monitor's failures, apart from
// the alerts users feel: a probe that cannot measure because of itself (its
// setup refused, a limit its own leftovers filled, rate limiting of the probe
// user, a response too large to judge, a probe user it could not provision).
// The SDK records such a sample as invalid with a Defect, so it never fails a
// user test and never opens or holds an incident; this channel tells the
// operator the probe is blind. A scenario whose newest sample is such a
// sample sends monitor_degraded once; when a newer sample measures again
// (passing or failing) it sends monitor_restored. Status is monitor: a
// receiver that pages on firing pages on neither. The state is in memory; a
// restart re-announces a scenario still degraded with the same ID.
func (c *Controller) pageMonitor(snapshot sdk.DetectionContext, now time.Time) {
	set, ok := snapshot.(traffic.WindowSet)
	if !ok {
		return
	}
	windows := set.TrafficWindows()
	names := make([]string, 0, len(windows))
	for name := range windows {
		names = append(names, name)
	}
	sort.Strings(names)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.monitorDegraded == nil {
		c.monitorDegraded = map[string]monitorState{}
	}
	for _, name := range names {
		window := windows[name]
		if window.Workload.Purpose != traffic.PurposeHealthProbe || window.LoadError != "" {
			continue
		}
		for _, observed := range window.Scenarios {
			newest, ok := newestSample(observed.Samples)
			if !ok {
				continue
			}
			key := name + "/" + observed.Scenario.ID
			reason := monitorReason(newest)
			prior, degraded := c.monitorDegraded[key]
			switch {
			case reason != "" && !degraded:
				state := monitorState{reason: reason, since: newest}
				c.monitorDegraded[key] = state
				slog.Warn("monitor_degraded", "probe", key, "reason", reason)
				c.notifyLocked(c.monitorNotificationLocked(notify.MonitorDegraded, key, observed.Scenario.ID, state, now))
			case reason == "" && degraded:
				delete(c.monitorDegraded, key)
				slog.Info("monitor_restored", "probe", key)
				c.notifyLocked(c.monitorNotificationLocked(notify.MonitorRestored, key, observed.Scenario.ID, prior, now))
			}
		}
	}
}

// monitorState is one degraded probe scenario.
type monitorState struct {
	reason string
	since  traffic.Sample
}

// monitorReason says why sample is the monitor's own failure, or "".
func monitorReason(sample traffic.Sample) string {
	if sample.Outcome != traffic.OutcomeInvalid {
		return ""
	}
	switch {
	case sample.Defect != "":
		return fmt.Sprintf("probe defect %s at step %s: %s", sample.Defect, sample.Step, boundText(sample.Error, 300))
	case sample.Step == "probe-users" && sample.IdentityWait == 0:
		return "probe users could not be provisioned: " + boundText(sample.Error, 300)
	}
	return ""
}

func newestSample(samples []traffic.Sample) (traffic.Sample, bool) {
	var newest traffic.Sample
	found := false
	for _, sample := range samples {
		if !found || sample.At.After(newest.At) {
			newest, found = sample, true
		}
	}
	return newest, found
}

func (c *Controller) monitorNotificationLocked(kind notify.Kind, key string, scenario string, state monitorState, at time.Time) notify.Event {
	alert := notify.Alert{Key: key, Rule: state.since.Defect, Description: state.reason, Journey: scenario}
	first := state.since.At.UTC()
	alert.FirstFailureAt = &first
	event := notify.Event{
		Schema: notify.Schema, ID: contentAddressedID("notification", string(kind), key, fmt.Sprint(state.since.Iteration)),
		Kind: kind, Status: notify.StatusMonitor, Application: c.config.Application, Namespace: c.config.Namespace,
		At: at.UTC(), DetectedAt: first, Alerts: []notify.Alert{alert}, IncidentPage: c.incidentPage,
	}
	if request := c.currentIncidentRequest; c.incidentOpen && request != nil {
		event.IncidentID = request.IncidentID
	}
	head := "monitor degraded"
	if kind == notify.MonitorRestored {
		head = "monitor restored"
	}
	event.Summary = boundText(head+": user test "+scenario+": "+state.reason, 1000)
	return event
}
