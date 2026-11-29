// Package notifyio owns the webhook transport of incident notifications. It is
// a declared edge package because it builds a concrete HTTP client (sockets).
package notifyio

import "net/http"

// Doer is the transport a webhook needs.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// NewClient returns the webhook HTTP client. It follows no redirect: a
// notification goes only to the configured URL. Each attempt is bounded by
// its request context.
func NewClient() Doer {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
