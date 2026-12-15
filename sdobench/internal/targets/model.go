// Package targets discovers an application's fault locations mechanically
// from a live Kubernetes namespace. It never relies on app or image names:
// dependency kinds come from protocol handshakes, links from established TCP
// connections observed inside pod network namespaces.
package targets

import "time"

// Location kinds.
const (
	KindEntry      = "entry"
	KindProcess    = "process"
	KindDependency = "dependency"
	KindLink       = "link"
	KindData       = "data"
	KindConfig     = "config"
	KindDelivery   = "delivery"
	KindPlatform   = "platform"
)

// Map is the target map of one namespace.
type Map struct {
	Namespace   string    `json:"namespace"`
	GeneratedAt time.Time `json:"generated_at"`
	SampleSecs  float64   `json:"sample_seconds"`
	Samples     int       `json:"samples"`
	Targets     []Target  `json:"targets"`
	Notes       []string  `json:"notes,omitempty"`
}

// Target is one concrete fault location candidate.
type Target struct {
	ID       string         `json:"id"`       // stable, e.g. link:api->postgres:5432
	Kind     string         `json:"kind"`     // location kind
	Attrs    map[string]any `json:"attrs"`    // kind-specific facts
	Evidence []string       `json:"evidence"` // how it was found
	Guess    bool           `json:"guess,omitempty"`
}

// Options controls discovery.
type Options struct {
	Sample   time.Duration // how long to sample connections; 0 = one sample
	Interval time.Duration // between samples; default 2s
}
