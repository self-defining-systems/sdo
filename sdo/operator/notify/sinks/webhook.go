// Package sinks holds the concrete deliverers of incident notifications: a
// generic JSON webhook and Kubernetes Events. The composition root passes
// FromSettings to the runtime, which itself links no transport.
package sinks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"sdo.dev/operator/notify"
)

// Doer is the HTTP transport of a Webhook.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Webhook POSTs each notification as one JSON document.
type Webhook struct {
	URL string
	// TokenFile, when set, holds the bearer token; it is read at each
	// delivery so a rotated Secret takes effect without a restart.
	TokenFile string
	Client    Doer
}

func (w Webhook) Name() string { return "webhook" }

// Deliver POSTs the notification. A 2xx answer delivers it; 408, 429, 5xx
// and transport errors are retried; any other answer is permanent.
func (w Webhook) Deliver(ctx context.Context, event notify.Event) error {
	body, err := json.Marshal(event)
	if err != nil {
		return notify.Permanent(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return notify.Permanent(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "sdo-operator")
	if w.TokenFile != "" {
		token, err := os.ReadFile(w.TokenFile)
		if err != nil {
			return fmt.Errorf("read webhook token: %w", err)
		}
		if value := strings.TrimSpace(string(token)); value != "" {
			request.Header.Set("Authorization", "Bearer "+value)
		}
	}
	response, err := w.Client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	switch code := response.StatusCode; {
	case code >= 200 && code < 300:
		return nil
	case code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500:
		return fmt.Errorf("webhook answered %s", response.Status)
	default:
		return notify.Permanent(fmt.Errorf("webhook answered %s", response.Status))
	}
}
