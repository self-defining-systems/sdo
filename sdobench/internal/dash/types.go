package dash

import "github.com/self-defining-systems/sdo/sdobench/internal/benchview"

// SchemaVersion is the version of the Runs API payloads; the page checks it.
const SchemaVersion = 1

// Status is GET /api/bench: experiments, hosts and lanes now.
type Status struct {
	Schema      int         `json:"schema"`
	Root        string      `json:"root"`
	At          string      `json:"at"`
	Experiments []ExpStatus `json:"experiments"`
	Hosts       []HostRow   `json:"hosts"`
	Lanes       []LaneRow   `json:"lanes"`
	Inflight    []string    `json:"inflight"`
}

// ExpStatus is one experiment's progress.
type ExpStatus struct {
	Name     string   `json:"name"`
	App      string   `json:"app"`
	Operator string   `json:"operator"`
	State    string   `json:"state"` // active, paused, finished, removing, removed (bench.Exp*)
	Wave     int      `json:"wave"`
	Queued   int      `json:"queued"`
	Running  int      `json:"running"`
	Done     int      `json:"done"`
	Invalid  int      `json:"invalid"`
	Dropped  int      `json:"dropped"`
	Reasons  []string `json:"reasons"` // "2 capped"
	SpecErr  string   `json:"spec_error,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// HostRow is one host.
type HostRow struct {
	Name      string   `json:"name"`
	At        string   `json:"at"` // the manager's last probe ("" never)
	Load5     float64  `json:"load5"`
	MaxLoad5  float64  `json:"max_load5"`
	Builds    int      `json:"builds"`
	MaxBuilds int      `json:"max_builds"`
	Free      *int64   `json:"free,omitempty"` // bytes free on the staging filesystem; nil unknown
	MinFree   *int64   `json:"min_free,omitempty"`
	Lanes     int      `json:"lanes"`
	Busy      int      `json:"busy"`
	Error     string   `json:"error,omitempty"`
	Inflight  []string `json:"inflight"`
}

// LaneRow is one lane.
type LaneRow struct {
	Lane string `json:"lane"`
	Host string `json:"host"`
	// State is the bench's (free, building, ready, running, down); Display is
	// what the lane does: building, gating, in run, undoing, settling,
	// collecting, cleaning up, idle, down.
	State      string `json:"state"`
	Display    string `json:"display"`
	Phase      string `json:"phase,omitempty"`
	PhaseSince string `json:"phase_since,omitempty"`
	Since      string `json:"since"`
	Experiment string `json:"experiment,omitempty"`
	Fault      string `json:"fault,omitempty"`
	Sequence   int    `json:"sequence,omitempty"`
	Position   int    `json:"position,omitempty"`
	Attempt    int    `json:"attempt,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	Step       string `json:"step,omitempty"` // build, run, release, recover
	StepSince  string `json:"step_since,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Gone       bool   `json:"gone,omitempty"`
}

// Experiment is GET /api/bench/experiments/{exp}.
type Experiment struct {
	Schema     int       `json:"schema"`
	Status     ExpStatus `json:"status"`
	AppPack    string    `json:"app_pack"`    // the spec's app (a pack path in the pinned sdobench)
	CatalogApp string    `json:"catalog_app"` // the same pack's app in this checkout ("" none)
	SDOBench   string    `json:"sdobench"`
	Spec       []KV      `json:"spec"`
	Graded     Graded    `json:"graded"`
	Cells      []CellRow `json:"cells"`
	Columns    []string  `json:"columns"` // the operator's summary keys, in first-seen order
	Runs       []RunRow  `json:"runs"`
	Gates      []GateRow `json:"gates"`
}

// KV is one labelled value.
type KV struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Graded says how current the experiment's results/ are.
type Graded struct {
	Present   bool     `json:"present"` // results/grades.json exists
	At        string   `json:"at,omitempty"`
	SDOBench  string   `json:"sdobench,omitempty"`
	With      []string `json:"with"`
	RunsSince int      `json:"runs_since"` // done runs newer than the grades
	Note      string   `json:"note,omitempty"`
}

// CellRow is the graded cell of one (fault, operator label): pinned sdobench's grade.
type CellRow struct {
	Fault    string   `json:"fault"`
	Operator string   `json:"operator"`
	Grade    string   `json:"grade"`
	Runs     int      `json:"runs"`
	NoopRuns int      `json:"noop_runs"`
	Bad      float64  `json:"bad"`
	NoopBad  *float64 `json:"noop_bad,omitempty"`
	BestBad  *float64 `json:"best_bad,omitempty"`
	Flags    []string `json:"flags"`
}

// RunRow is one run of an experiment.
type RunRow struct {
	ID        string `json:"id"`
	Fault     string `json:"fault"`
	Template  string `json:"template,omitempty"`
	Sequence  int    `json:"sequence"`
	Position  int    `json:"position"`
	Attempt   int    `json:"attempt"`
	Seed      int    `json:"seed"`
	Status    string `json:"status"` // done, invalid, dropped
	Reason    string `json:"reason,omitempty"`
	Valid     bool   `json:"valid"` // done and the record valid
	Lane      string `json:"lane,omitempty"`
	Host      string `json:"host,omitempty"`
	Operator  string `json:"operator"`
	Started   string `json:"started,omitempty"`
	InjectAt  string `json:"inject_at,omitempty"`
	HasRecord bool   `json:"has_record"`

	Grade   string   `json:"grade,omitempty"`
	Bad     *float64 `json:"bad,omitempty"` // window + added + tail bad seconds (record)
	NoopBad *float64 `json:"noop_bad,omitempty"`
	BestBad *float64 `json:"best_bad,omitempty"`
	Lost    *int     `json:"lost,omitempty"`
	// RecoverySec: users' last bad second + 1 when they recovered in the window.
	RecoverySec *float64 `json:"recovery_sec,omitempty"`
	Recovered   *bool    `json:"recovered,omitempty"`

	// Life says where the lifecycle came from: "graded", "ambiguous" (two runs
	// of the cell share the seed), "not graded".
	Life        string   `json:"life"`
	Detected    string   `json:"detected,omitempty"`
	DetectSec   *float64 `json:"detect_sec,omitempty"`
	Localized   string   `json:"localized,omitempty"`
	LocalSec    *float64 `json:"local_sec,omitempty"`
	Diagnosed   string   `json:"diagnosed,omitempty"`
	DiagSec     *float64 `json:"diag_sec,omitempty"`
	FirstTarget string   `json:"first_target,omitempty"`
	FirstSec    *float64 `json:"first_sec,omitempty"`
	RightTarget string   `json:"right_target,omitempty"`
	Actions     *int     `json:"actions,omitempty"`
	Thrash      *bool    `json:"thrash,omitempty"`
	Reach       string   `json:"reach,omitempty"`

	Facts     []string `json:"facts"`      // recorded facts of this run (harmful change, not durable, ...)
	CellFlags []string `json:"cell_flags"` // the graded cell's flags (all runs of the fault and label)

	Transcripts *Coverage                 `json:"transcripts,omitempty"`
	Summary     map[string]benchview.Cell `json:"summary"`
}

// Coverage is the operator's transcript coverage (operator/transcripts.json).
type Coverage struct {
	Incidents int      `json:"incidents"`
	Rollouts  int      `json:"rollouts"`
	Missing   []string `json:"missing"`
}

// GateRow is one failed gate or build check.
type GateRow struct {
	At      string   `json:"at"`
	Lane    string   `json:"lane"`
	Where   string   `json:"where"`
	Run     string   `json:"run,omitempty"`
	Alarm   bool     `json:"alarm"`
	Reasons []string `json:"reasons"`
}

// RunDetail is GET /api/bench/experiments/{exp}/runs/{run}.
type RunDetail struct {
	Schema         int                 `json:"schema"`
	Experiment     string              `json:"experiment"`
	CatalogApp     string              `json:"catalog_app"`
	SDOBench       string              `json:"sdobench"`
	MeasureVersion int                 `json:"measure_version"`
	Row            RunRow              `json:"row"`
	Timeline       Timeline            `json:"timeline"`
	RootCause      string              `json:"root_cause,omitempty"` // the resolved root cause's component
	RootSummary    string              `json:"root_summary,omitempty"`
	Touched        []string            `json:"touched"` // components the observed actions changed
	View           *benchview.View     `json:"view,omitempty"`
	ViewProblems   []benchview.Problem `json:"view_problems"`
	Files          []FileInfo          `json:"files"`
	Error          string              `json:"error,omitempty"` // the record's error
}

// Timeline is one run on one clock (RFC 3339 times).
type Timeline struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Marks []Mark `json:"marks"`
	// Users is the per-second series (nil for a record from before it was kept).
	Users *Users `json:"users,omitempty"`
	// Actions are what sdobench saw change in the namespace, folded into
	// actions when Folded (the record's measure version is this build's),
	// else the raw changes.
	Actions    []Action          `json:"actions"`
	Folded     bool              `json:"folded"`
	Observed   bool              `json:"observed"` // the namespace was read during the window
	Statements []Statement       `json:"statements"`
	Events     []benchview.Event `json:"events"`
}

// Mark is a named instant.
type Mark struct {
	Name string `json:"name"` // gate, inject, first bad, recovered, window end, undo, undone, tail end, settled
	At   string `json:"at"`
}

// Users is users per second.
type Users struct {
	Start  string `json:"start"`
	Total  []int  `json:"total"`
	Failed []int  `json:"failed"`
	Bad    []int  `json:"bad"`
}

// Action is one change sdobench observed.
type Action struct {
	At     string `json:"at"`
	Op     string `json:"op"`
	Object string `json:"object"`
	Target string `json:"target"`
	Revert bool   `json:"revert,omitempty"`
	Churn  bool   `json:"churn,omitempty"`
}

// Statement is one thing the operator said, with when sdobench first saw it.
type Statement struct {
	Seen      string `json:"seen"`
	Source    string `json:"source"`
	Event     string `json:"event,omitempty"`
	Claimed   string `json:"claimed,omitempty"`
	Component string `json:"component,omitempty"`
	Mechanism string `json:"mechanism,omitempty"`
	Reach     string `json:"reach,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// FileInfo is one file of a run directory.
type FileInfo struct {
	Path string `json:"path"` // relative to the run directory, slash-separated
	Size int64  `json:"size"`
	Text bool   `json:"text"` // viewable inline
}

// Transcript is GET .../transcript?file=: one transcript panel's entries.
type Transcript = benchview.Transcript

// Comparison is GET /api/bench/compare?exp=A&exp=B...
type Comparison struct {
	Schema      int          `json:"schema"`
	Experiments []string     `json:"experiments"`
	Warnings    []string     `json:"warnings"`
	Columns     []string     `json:"columns"` // operator summary keys
	Rows        []CompareRow `json:"rows"`
	Summary     []CompareSum `json:"summary"` // one per experiment after the first
	OnlyIn      []KV         `json:"only_in"` // fault -> the experiments that have it
}

// CompareRow is one fault (and operator position) across the experiments.
type CompareRow struct {
	Fault    string        `json:"fault"`
	Position int           `json:"position"`
	Cells    []CompareCell `json:"cells"` // one per experiment, in order
}

// CompareCell is one experiment's runs of a fault, with deltas against the first experiment.
type CompareCell struct {
	Runs        int               `json:"runs"`
	Grade       string            `json:"grade,omitempty"`
	Bad         *float64          `json:"bad,omitempty"`
	Recovered   int               `json:"recovered"`
	RecoverySec *float64          `json:"recovery_sec,omitempty"`
	Detected    int               `json:"detected"`
	DetectKnown int               `json:"detect_known"`
	TTD         *float64          `json:"ttd,omitempty"`
	Lost        int               `json:"lost"`
	Summary     map[string]string `json:"summary"`
	DBad        *float64          `json:"d_bad,omitempty"`
	DRecovery   *float64          `json:"d_recovery,omitempty"`
	GradeChange string            `json:"grade_change,omitempty"` // up, down, same, changed
}

// CompareSum is one experiment against the first.
type CompareSum struct {
	Experiment string   `json:"experiment"`
	Compared   int      `json:"compared"`
	Up         int      `json:"up"`
	Down       int      `json:"down"`
	Same       int      `json:"same"`
	Changed    int      `json:"changed"`
	MeanDBad   *float64 `json:"mean_d_bad,omitempty"`
}

// FaultRuns is GET /api/bench/faults?app=A: how many runs of each of A's
// catalog faults and templates the root holds (runs of the experiments whose
// pack is A; dropped runs and runs that inject nothing are not counted). The
// catalog page links a fault with a count to RunList.
type FaultRuns struct {
	Schema    int            `json:"schema"`
	App       string         `json:"app"`
	Faults    map[string]int `json:"faults"`    // by instance ID (template@target)
	Templates map[string]int `json:"templates"` // by template name
}

// RunList is GET /api/bench/runs?app=A&fault=ID or &template=NAME: the runs
// across experiments that FaultRuns counted for that fault or template.
type RunList struct {
	Schema   int         `json:"schema"`
	App      string      `json:"app"`
	Fault    string      `json:"fault,omitempty"`
	Template string      `json:"template,omitempty"`
	Runs     []ListedRun `json:"runs"`
}

// ListedRun is one run with the experiment it belongs to.
type ListedRun struct {
	Experiment string `json:"experiment"`
	Run        RunRow `json:"run"`
}
