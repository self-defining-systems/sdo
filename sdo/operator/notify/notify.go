// Package notify carries SDO's incident notifications to the people on call.
//
// The controller (sdo/operator/runtime) emits one typed Event per alert
// onset (alert_firing) and recovery (alert_resolved), whatever the incidents
// do, and, as context, one when an incident opens or closes. The runtime stays
// transport-neutral: it knows only Event and Sink. A Queue fans each Event out
// to the configured Routes (the sinks package's webhook and Kubernetes Event
// deliverers) on its own goroutines, so delivery never blocks detection or
// incident handling; a failed delivery is retried with backoff, then logged and
// counted, never fatal.
package notify

import (
	"context"
	"errors"
	"time"

	"k8s.io/client-go/kubernetes"

	"sdo.dev/operator/contracts/settings"
)

// Schema names the JSON document version of Event.
const Schema = "sdo.dev/incident-notification/v1"

// Kind is what a notification reports.
type Kind string

const (
	// Firing: one alert (a failing user test, failing user traffic on a
	// route, or a Kubernetes failure condition) started failing. Sent once
	// per outage of its key, whatever the incidents do; IncidentID names the
	// open incident, if any, as context.
	Firing Kind = "alert_firing"
	// Resolved: an alert that fired passed for the closure stability window.
	Resolved Kind = "alert_resolved"
	// Opened: an incident opened; Alerts are its opening alerts (empty for an
	// incident a page opened, whose text is in Page). Context, not a page.
	Opened Kind = "incident_opened"
	// Closed: the incident closed; Outcome says how. Context, not a page.
	Closed Kind = "incident_closed"
	// MonitorDegraded: a probe scenario cannot measure because of the
	// monitor itself (its setup refused, a limit its own leftovers filled,
	// rate limiting of the probe user); never a user alert, never an
	// incident. MonitorRestored: it measures again.
	MonitorDegraded Kind = "monitor_degraded"
	MonitorRestored Kind = "monitor_restored"
)

// Status is firing for Firing, resolved for Resolved, info for the incident
// context kinds and monitor for the monitor's own channel: a receiver pages
// on firing alone.
const (
	StatusFiring   = "firing"
	StatusResolved = "resolved"
	StatusInfo     = "info"
	StatusMonitor  = "monitor"
)

// The outcomes of a Closed notification.
const (
	// OutcomeRecovered: the whole alert set cleared and stayed clear (Recovered).
	OutcomeRecovered = "recovered"
	// OutcomeUnverified: the incident closed without verified recovery.
	OutcomeUnverified = "unverified"
	// OutcomeExpired: the incident was retired after its bound.
	OutcomeExpired = "expired"
	// OutcomeReset: an operator reset it (sdo-operator incidents reset).
	OutcomeReset = "reset"
)

// Alert is one alert of a notification: a failing user test, failing user
// traffic on a route, or a Kubernetes condition.
type Alert struct {
	// Key is the alert's finding state key (detector and fingerprint).
	Key      string `json:"key"`
	Detector string `json:"detector"`
	Rule     string `json:"rule"`
	// Description is the detector's one-line human summary.
	Description string `json:"description"`
	// Journey is the user test (probe scenario) that fails, when one does.
	Journey string `json:"journey,omitempty"`
	// Route is the operation or HTTP route failing in real user traffic.
	Route string `json:"route,omitempty"`
	// Resource is the alert's primary object as Kind/Name.
	Resource string `json:"resource,omitempty"`
	// FirstFailureAt is when the alert's first failure was observed.
	FirstFailureAt *time.Time `json:"first_failure_at,omitempty"`
}

// Event is one incident notification. It is small on purpose: the incident
// page (IncidentPage) holds the detail.
type Event struct {
	Schema string `json:"schema"`
	// ID is stable per (alert key, outage, kind) for alerts and per
	// (incident, kind) for incidents, so a receiver can drop a duplicate
	// delivery.
	ID          string    `json:"id"`
	Kind        Kind      `json:"kind"`
	Status      string    `json:"status"`
	IncidentID  string    `json:"incident_id"`
	Application string    `json:"application,omitempty"`
	Namespace   string    `json:"namespace"`
	At          time.Time `json:"at"`
	DetectedAt  time.Time `json:"detected_at"`
	// Summary is one human line naming the transition and its alerts.
	Summary string  `json:"summary"`
	Alerts  []Alert `json:"alerts"`
	// Page is the text of the page that opened the incident, if one did.
	Page    string `json:"page,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	// IncidentPage locates the incident view SDO publishes: the controller
	// state ConfigMap as NAMESPACE/NAME.
	IncidentPage string `json:"incident_page"`
}

// Sink receives notifications from the controller. Notify must not block.
type Sink interface {
	Notify(Event)
}

// Deliverer sends one notification over one transport.
type Deliverer interface {
	// Name labels the deliverer in logs and counters.
	Name() string
	Deliver(context.Context, Event) error
}

// Policy bounds the delivery of one notification on one route.
type Policy struct {
	// Attempts is how many times one notification is tried; at least 1.
	Attempts int
	// InitialBackoff doubles after each failure up to MaxBackoff.
	InitialBackoff, MaxBackoff time.Duration
	// Timeout bounds one attempt; zero leaves it to the deliverer.
	Timeout time.Duration
}

// Route is one deliverer with its delivery policy.
type Route struct {
	Deliverer Deliverer
	Policy    Policy
}

// Target is what a Factory builds routes for.
type Target struct {
	Settings settings.Notify
	// Client writes Kubernetes Events; nil leaves them out.
	Client kubernetes.Interface
	// ControlNamespace holds the controller state ConfigMap Events are
	// attached to.
	ControlNamespace string
}

// Factory builds the routes of a configuration. The composition root supplies
// it so the runtime never links a transport.
type Factory func(Target) ([]Route, error)

type permanentError struct{ err error }

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

// Permanent marks a delivery error retrying cannot fix (a refused request).
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// IsPermanent reports whether err was marked Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}
