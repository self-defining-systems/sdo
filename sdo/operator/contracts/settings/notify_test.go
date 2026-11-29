package settings_test

import (
	"strings"
	"testing"
	"time"

	"sdo.dev/operator/contracts/settings"
)

// Kubernetes Events are on and the webhook is off until a URL is set; the
// URL and token file come from a file or the environment like every key.
func TestNotifyDefaultsFileEnvironmentAndValidation(t *testing.T) {
	notify := settings.Default().Notify
	if !notify.Events || notify.WebhookURL != "" || notify.WebhookTokenFile != "" || notify.WebhookEnabled() {
		t.Fatalf("defaults must turn Events on and the webhook off: %+v", notify)
	}
	if time.Duration(notify.WebhookTimeout) != 5*time.Second || notify.WebhookAttempts != 5 {
		t.Fatalf("webhook delivery defaults changed: %+v", notify)
	}
	cfg, err := settings.Resolve([]string{writeFile(t, "notify:\n  events: false\n  webhook_token_file: /sdo/credentials/NOTIFY_WEBHOOK_TOKEN\n")},
		[]string{"SDO_AGENT_MODEL=m", "SDO_NOTIFY_WEBHOOK_URL=http://inbox.alerts.svc.cluster.local/"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a webhook URL with a token file must validate: %v", err)
	}
	if cfg.Notify.Events || !cfg.Notify.WebhookEnabled() || cfg.Notify.WebhookTokenFile != "/sdo/credentials/NOTIFY_WEBHOOK_TOKEN" {
		t.Fatalf("file and environment must set notify: %+v", cfg.Notify)
	}
	for _, c := range []struct {
		name, key string
		edit      func(*settings.Notify)
	}{
		{"relative URL", "notify.webhook_url", func(n *settings.Notify) { n.WebhookURL = "/alerts" }},
		{"unsupported scheme", "notify.webhook_url", func(n *settings.Notify) { n.WebhookURL = "ftp://host/alerts" }},
		{"no host", "notify.webhook_url", func(n *settings.Notify) { n.WebhookURL = "http:///alerts" }},
		{"credentials in URL", "notify.webhook_url", func(n *settings.Notify) { n.WebhookURL = "https://user:secret@host/alerts" }},
		{"token without URL", "notify.webhook_token_file", func(n *settings.Notify) { n.WebhookTokenFile = "/sdo/notify/token" }},
		{"relative token file", "notify.webhook_token_file", func(n *settings.Notify) {
			n.WebhookURL, n.WebhookTokenFile = "https://host/alerts", "token"
		}},
		{"zero timeout", "notify.webhook_timeout", func(n *settings.Notify) { n.WebhookTimeout = 0 }},
		{"no attempt", "notify.webhook_attempts", func(n *settings.Notify) { n.WebhookAttempts = 0 }},
		{"too many attempts", "notify.webhook_attempts", func(n *settings.Notify) { n.WebhookAttempts = 21 }},
	} {
		bad := settings.Default()
		bad.Agent.Model = "m"
		c.edit(&bad.Notify)
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), c.key) {
			t.Errorf("%s: want an error naming %s, got %v", c.name, c.key, err)
		}
	}
}
