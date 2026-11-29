package sinks

import (
	"errors"
	"time"

	"sdo.dev/operator/notify"
	"sdo.dev/operator/notify/internal/notifyio"
)

// Retry bounds shared by every route.
const (
	initialBackoff = time.Second
	maxBackoff     = 30 * time.Second
	eventTimeout   = 10 * time.Second
	eventAttempts  = 5
)

// FromSettings builds the routes a configuration selects: Kubernetes Events
// when notify.events is on and a client is available, and the webhook when
// notify.webhook_url is set. It is the notify.Factory of the controller.
func FromSettings(target notify.Target) ([]notify.Route, error) {
	return build(target, notifyio.NewClient())
}

func build(target notify.Target, client Doer) ([]notify.Route, error) {
	cfg := target.Settings
	var routes []notify.Route
	if cfg.Events && target.Client != nil {
		if target.ControlNamespace == "" {
			return nil, errors.New("notify: Kubernetes Events need the control namespace")
		}
		routes = append(routes, notify.Route{
			Deliverer: KubeEvents{Client: target.Client, Namespace: target.ControlNamespace},
			Policy:    notify.Policy{Attempts: eventAttempts, InitialBackoff: initialBackoff, MaxBackoff: maxBackoff, Timeout: eventTimeout},
		})
	}
	if cfg.WebhookEnabled() {
		routes = append(routes, notify.Route{
			Deliverer: Webhook{URL: cfg.WebhookURL, TokenFile: cfg.WebhookTokenFile, Client: client},
			Policy: notify.Policy{Attempts: cfg.WebhookAttempts, InitialBackoff: initialBackoff, MaxBackoff: maxBackoff,
				Timeout: time.Duration(cfg.WebhookTimeout)},
		})
	}
	return routes, nil
}
