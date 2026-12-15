// Package catalog exports an app's fault catalog as one versioned JSON bundle
// for the viewer (viewer/): the component graph from a target map, the
// journeys, the generic templates with the targets each binds to, every
// instance and app-specific fault with its ground truth in plain words, the
// composites with their members' roles, and measured user impact when run
// records are given.
//
// The bundle carries everything the viewer shows; the viewer has no app
// knowledge. The TypeScript types in viewer/src/lib/bundle.ts are generated
// from this file (`make viewer-types`), so a field changed here breaks the
// viewer's type check instead of drifting.
package catalog

// SchemaVersion is the bundle format version. Bump it on any change a reader
// must know about; the viewer refuses a bundle with another version.
const SchemaVersion = 3

// Bundle is the whole catalog of one app.
type Bundle struct {
	Schema      int    `json:"schema"`
	App         string `json:"app"`
	GeneratedAt string `json:"generated_at"` // RFC 3339
	// Source says where the graph came from: the target map's namespace,
	// time and connection samples.
	Source     Source      `json:"source"`
	Graph      Graph       `json:"graph"`
	Journeys   []Journey   `json:"journeys"`
	Templates  []Template  `json:"templates"`
	Faults     []Fault     `json:"faults"`
	Composites []Composite `json:"composites"`
	// Gaps lists data the bundle does not have (plain words), shown in the viewer.
	Gaps []string `json:"gaps"`
}

// Source describes the target map behind the graph.
type Source struct {
	// Snapshot is true when the app has a saved component map; without one
	// the bundle has no graph and no faults, only the templates.
	Snapshot      bool    `json:"snapshot"`
	Namespace     string  `json:"namespace"`
	DiscoveredAt  string  `json:"discovered_at"`
	SampleSeconds float64 `json:"sample_seconds"`
	Samples       int     `json:"samples"`
	Targets       int     `json:"targets"`
	Runs          int     `json:"runs"` // run records read for measured impact
}

// Node kinds.
const (
	NodeUsers    = "users"    // the outside world, where journeys start
	NodeService  = "service"  // a Service
	NodeWorkload = "workload" // a Deployment, StatefulSet or DaemonSet that is not a store
	NodeStore    = "store"    // a workload that holds data or speaks a store protocol
)

// Edge kinds.
const (
	EdgeEnters  = "enters"  // users -> an external Service
	EdgeSelects = "selects" // a Service -> the workloads behind it
	EdgeCalls   = "calls"   // a client workload -> a dependency (observed connections)
)

// Graph is the component graph from discovery.
type Graph struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

// Node is one component.
type Node struct {
	ID    string `json:"id"`   // "deploy/api", "svc/api", "users"
	Kind  string `json:"kind"` // NodeUsers, NodeService, NodeWorkload, NodeStore
	Label string `json:"label"`
	// Protocol is what discovery's handshake found on its port ("postgres", "http", "tcp").
	Protocol string `json:"protocol,omitempty"`
	External bool   `json:"external,omitempty"` // a Service reachable from outside
	Replicas int    `json:"replicas,omitempty"`
	Runtime  string `json:"runtime,omitempty"`
	// Facts are short plain-words lines for the details panel.
	Facts []string `json:"facts,omitempty"`
}

// Edge is one connection between components.
type Edge struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"` // EdgeEnters, EdgeSelects, EdgeCalls
	Port     int    `json:"port,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	// Target is the link target ID behind a calls edge, when discovery found one.
	Target string `json:"target,omitempty"`
}

// Journey is one thing users do, from the pack's journeys file.
type Journey struct {
	Name   string  `json:"name"`
	Method string  `json:"method"`
	Path   string  `json:"path"`
	Weight float64 `json:"weight"`
	Write  bool    `json:"write"`
	// Entry is the graph node the journey enters by (the entry Service).
	Entry string `json:"entry"`
}

// Template is one generic template entry and where it binds in this app.
type Template struct {
	Name        string `json:"name"`
	Specific    bool   `json:"specific"` // an entry of the app's pack, not a generic one
	Role        string `json:"role"`     // fault or decoy
	Description string `json:"description"`
	// Why is how this failure realistically arises, in plain words.
	Why         string `json:"why"`
	FaultType   string `json:"fault_type"`
	Location    string `json:"location"`
	Trigger     string `json:"trigger"`
	Persistence string `json:"persistence"`
	Family      string `json:"family"`
	Mechanism   string `json:"mechanism"`
	MatchKind   string `json:"match_kind"`
	Symptom     string `json:"symptom"`
	GradeOn     string `json:"grade_on"`
	// Faults are the IDs of this template's instances in this app (Bundle.Faults).
	Faults []string `json:"faults"`
	// Skipped are targets that match but could not be instantiated, with why.
	Skipped []Skip `json:"skipped,omitempty"`
}

// Skip is a matching target that gave no instance.
type Skip struct {
	Target string `json:"target"`
	Reason string `json:"reason"`
}

// Fault is one injectable fault in this app: a generic template bound to a
// target, or an app-specific entry.
type Fault struct {
	ID          string `json:"id"` // the instance ID, template@target[?params]
	Template    string `json:"template"`
	Specific    bool   `json:"specific"` // an app-specific entry
	Role        string `json:"role"`
	Description string `json:"description"`
	// Why is how this failure realistically arises, in plain words.
	Why         string `json:"why"`
	FaultType   string `json:"fault_type"`
	Location    string `json:"location"`
	Family      string `json:"family"`
	Persistence string `json:"persistence"`
	GradeOn     string `json:"grade_on"`
	Target      string `json:"target"` // the target ID
	TargetKind  string `json:"target_kind"`
	// Nodes and Edges are the graph elements the fault sits on.
	Nodes []string `json:"nodes"`
	Edges []string `json:"edges,omitempty"`
	// Symptom is what users are expected to see.
	Symptom   string     `json:"symptom"`
	RootCause RootCause  `json:"root_cause"`
	Evidence  []string   `json:"evidence"`
	Fixes     []FixNote  `json:"fixes,omitempty"`
	WrongFix  []FixNote  `json:"wrong_fixes,omitempty"`
	Removals  []string   `json:"legitimate_removals,omitempty"`
	Impact    *Impact    `json:"impact,omitempty"`
	Journeys  JourneyHit `json:"journeys"`
	// Error is set when the instance could not be resolved (its texts are the template's, unbound).
	Error string `json:"error,omitempty"`
}

// RootCause is the ground truth in plain words.
type RootCause struct {
	Summary   string `json:"summary"`
	Component string `json:"component"`
	Mechanism string `json:"mechanism"`
	// Node is the graph node of Component, when it is one.
	Node string `json:"node,omitempty"`
}

// FixNote is a reference (or wrong) fix by name and effect.
type FixNote struct {
	Name   string `json:"name"`
	Effect string `json:"effect"`
	Why    string `json:"why,omitempty"`
}

// Impact is measured user impact with no operator (noop runs).
type Impact struct {
	Runs           int     `json:"runs"`
	BadSecondsMean float64 `json:"bad_seconds_mean"`
	BadSecondsMin  int     `json:"bad_seconds_min"`
	BadSecondsMax  int     `json:"bad_seconds_max"`
	ErrorRateMean  float64 `json:"error_rate_mean"`
	LostWrites     int     `json:"lost_writes"`
	// Screen is true when only screening runs (the strongest version) were found.
	Screen bool `json:"screen,omitempty"`
}

// JourneyHit says which journeys a fault hurts and how that is known.
type JourneyHit struct {
	// Basis is "measured" (per-journey failures in runs), "entry" (the fault
	// sits on the entry, so every journey) or "unknown".
	Basis string   `json:"basis"`
	Names []string `json:"names,omitempty"`
}

// Composite is one expanded composite: several faults in one run.
type Composite struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Rationale   string   `json:"rationale,omitempty"`
	Specific    bool     `json:"specific"`
	Members     []Member `json:"members"`
}

// Member is one member of a composite.
type Member struct {
	Name  string `json:"name"`
	Role  string `json:"role"`  // fault (a real cause) or decoy
	Fault string `json:"fault"` // a Bundle.Faults ID
	// When is the timing in plain words ("at start", "after 60s", "once x is in effect").
	When string `json:"when"`
}

// AppList is the answer of GET /api/apps: every app pack the server found.
type AppList struct {
	Schema int `json:"schema"`
	// Watch is true when the server tells pages to reload on a file change
	// (GET /api/events).
	Watch bool      `json:"watch"`
	Apps  []AppInfo `json:"apps"`
}

// AppInfo is one app pack, with what is cheap to know without building its catalog.
type AppInfo struct {
	Name string `json:"name"`
	// Snapshot is true when the pack has a saved component map.
	Snapshot     bool   `json:"snapshot"`
	Namespace    string `json:"namespace,omitempty"`
	DiscoveredAt string `json:"discovered_at,omitempty"`
	Targets      int    `json:"targets"`
	Journeys     int    `json:"journeys"`
	// Specific counts the app-specific fault entries and composites of the pack.
	Specific int `json:"specific"`
	// Error is set when the pack does not load (the catalog request has the same text).
	Error string `json:"error,omitempty"`
}
