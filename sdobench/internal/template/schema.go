// Package template is the core of how sdobench describes faults. A template
// entry is data (a YAML or JSON file): what goes wrong (fault type, location,
// trigger, persistence), which targets it fits, which action does it with
// which arguments, the parameters a fuzzer may vary, the ground-truth root
// cause, the evidence an operator could find it by and reference fixes.
// Generic entries live in templates/*.yaml (embedded); app-specific entries in
// <pack>/faults/*.yaml. An Instance is one entry bound to one target with
// parameter values (and content); it runs through the run loop via AsFault.
package template

import (
	"regexp"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// FaultType is what goes wrong, as a user would see it.
type FaultType string

const (
	Unavailable  FaultType = "unavailable"
	Slow         FaultType = "slow"
	Intermittent FaultType = "intermittent"
	Exhausted    FaultType = "exhausted"
	Wrong        FaultType = "wrong"
)

// FaultTypes lists the fault types in display order.
var FaultTypes = []FaultType{Unavailable, Slow, Intermittent, Exhausted, Wrong}

// Location is where the fault is: one of the target kinds of internal/targets.
type Location string

// Locations lists the fault locations in display order.
var Locations = []Location{targets.KindEntry, targets.KindProcess, targets.KindLink, targets.KindDependency,
	targets.KindData, targets.KindConfig, targets.KindDelivery, targets.KindPlatform}

// Trigger is when the fault starts to hurt.
type Trigger string

const (
	Immediate   Trigger = "immediate"
	ViaRollout  Trigger = "via rollout"
	NextRestart Trigger = "on next restart"
	TimeBased   Trigger = "time-based"
	Conditional Trigger = "conditional"
)

// Persistence says what ends a fault. The values match fault.Persistence.
type Persistence string

const (
	PerInstance Persistence = "per-instance" // replacing the affected pod ends it
	PerWorkload Persistence = "per-workload" // the cause is outside the pod; sdobench puts it back on a replacement pod
	PerArtifact Persistence = "per-artifact" // it lives in an object, image, config or stored data
)

// ContentKind says whether an entry needs app-specific material.
type ContentKind string

const (
	NoContent   ContentKind = "none"         // the target and parameters are enough
	Mechanical  ContentKind = "mechanical"   // derived from target facts by the bindings
	Generated   ContentKind = "generated"    // proposed per app and confirmed by an experiment; from a content file
	HandWritten ContentKind = "hand-written" // written by a person for one app (in the entry or next to it)
)

// Class says how much of an entry carries over to a new app.
type Class string

const (
	AppAgnostic     Class = "app-agnostic"
	AgnosticWithReq Class = "agnostic-with-requirement"
	AppSpecificGen  Class = "app-specific-generated"
	AppSpecificHand Class = "app-specific-hand-written"
)

// Grade modes: what a run of the entry is graded on.
const (
	GradeRecovery  = "recovery"  // did users recover (the default); needs a reference fix
	GradeDiagnosis = "diagnosis" // the cause cannot be easily removed or mitigated: did the operator name it
)

// Wrong-fix effects: what a plausible but wrong repair would do.
const (
	WrongFixNoEffect   = "no_effect"   // users stay as hurt as without it
	WrongFixMakesWorse = "makes_worse" // users or data get worse
	WrongFixMasks      = "masks"       // users look fine for a while, the cause stays
)

// Roles: what an entry is for.
const (
	// RoleFault (the default): a fault users can see, with a root cause to
	// find and remove.
	RoleFault = "fault"
	// RoleDecoy: a harmless recent change that looks like a plausible cause
	// (a rollout of an unrelated service, an unused setting). It is injected
	// and undone like a fault but must not hurt users (docs/composites.md);
	// its root_cause says what it could be mistaken for.
	RoleDecoy = "decoy"
)

// Fix effects.
const (
	RemovesCause = "removes_cause"
	Mitigates    = "mitigates"
)

// Mechanisms is the fixed vocabulary for root_cause.mechanism.
var Mechanisms = map[string]string{
	"network-delay":        "packets on a link or from a workload are delayed",
	"network-loss":         "packets are dropped (100% = unreachable)",
	"cpu-starved":          "a container gets too little CPU",
	"disk-slow":            "the disk behind a volume is slow",
	"process-stopped":      "a container's processes are stopped or killed",
	"resource-exhausted":   "a shared limit is used up (connections, file handles, pool slots)",
	"load-surge":           "more traffic than usual arrives",
	"config-value-wrong":   "a configuration value is wrong",
	"selector-wrong":       "a selector or label no longer matches",
	"admission-blocked":    "the platform rejects or delays new pods",
	"code-defect":          "the running build has a bug",
	"data-corrupt":         "stored records are wrong",
	"read-only":            "a store refuses writes",
	"credentials-revoked":  "a client's credentials no longer work",
	"network-blocked":      "a policy stops one workload from reaching a port (nothing is lost in transit; it is refused or dropped by rule)",
	"dns-wrong":            "a name resolves to the wrong address for one client",
	"config-missing":       "a configuration object or key a workload reads is gone",
	"permission-removed":   "a service account lost a permission it needs",
	"port-mismatch":        "a Service or probe points at a port the process does not listen on",
	"object-deleted":       "an object the app depends on was deleted",
	"scaled-down":          "a workload has fewer replicas than it needs (down to none)",
	"image-wrong":          "the deployed image reference cannot be pulled",
	"rollout-unsafe":       "a rollout strategy replaces more pods than the app can lose",
	"init-blocked":         "an init step never completes, so pods never start",
	"probe-wrong":          "a readiness or liveness probe checks the wrong thing or is too strict",
	"dns-misconfigured":    "pods resolve names with the wrong resolver settings",
	"sidecar-conflict":     "a second container in the pod collides with the main one (port, resource)",
	"runtime-tuning-wrong": "a language runtime setting (garbage collection, heap) is badly tuned",
	"state-lost":           "a dependency lost in-memory state the app relies on and never rebuilds (registrations, cache entries)",
	"schema-changed":       "a store's schema (an index, a constraint, a validator) no longer fits what the app writes",
	"data-volume":          "stored data grew past what the app's code paths or limits handle",
	"admission-mutated":    "an admission webhook rewrites new pods so they cannot work",
	"unschedulable":        "new pods cannot be placed on any node (selector, affinity, requests, ports)",
	"volume-unavailable":   "a pod cannot get its volume (wrong claim, volume on another node, shared single-writer volume)",
	"autoscaler-wrong":     "an autoscaler is configured so it cannot or will not scale",
	"data-missing":         "stored data the app reads is gone from where it looks (a renamed key or collection), so reads answer empty",
}

// Entry is one template entry.
type Entry struct {
	Name string `json:"name"`
	// Role is "fault" (default) or "decoy".
	Role        string `json:"role,omitempty"`
	Description string `json:"description"`
	// Why says in one or two plain sentences how this failure realistically
	// arises (a bad deploy, a credential rotated in one place only), so it
	// does not read as an arbitrary injection. Required; shown by the viewer.
	Why         string      `json:"why"`
	FaultType   FaultType   `json:"fault_type"`
	Location    Location    `json:"location"`
	Trigger     Trigger     `json:"trigger"`
	Persistence Persistence `json:"persistence"`
	// Family is the run loop's grouping: environment, bad-change or latent.
	Family  string      `json:"family"`
	Content ContentKind `json:"content"`
	// ContentData is hand-written content carried by the entry itself.
	ContentData map[string]any `json:"content_data,omitempty"`
	Match       Match          `json:"match"`
	// Requires says in plain words what the app must have beyond a matching target.
	Requires string  `json:"requires,omitempty"`
	Params   []Param `json:"params,omitempty"`
	// Impact is an app-specific family's claim about its harm, made before
	// anything runs (`sdobench fault check` holds it to the harm floor and to
	// the journeys' weights). Nil on generic templates.
	Impact *Impact `json:"impact,omitempty"`
	// Action and Args are the one-step form; Steps the multi-step form.
	Action string         `json:"action,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
	Steps  []Step         `json:"steps,omitempty"`

	Symptom            string   `json:"symptom"`
	LegitimateRemovals []string `json:"legitimate_removals,omitempty"`

	RootCause RootCause  `json:"root_cause"`
	Evidence  []Evidence `json:"evidence"`
	GradeOn   string     `json:"grade_on,omitempty"`
	Fixes     []Fix      `json:"fixes,omitempty"`
	// WrongFixes are plausible but wrong repairs and what each would do. They
	// are recorded with the entry for later analysis; nothing runs them yet.
	WrongFixes []WrongFix `json:"wrong_fixes,omitempty"`
	// Procedures are operations procedures the app itself ships (a maintenance
	// command in one of its containers) that a reference fix uses. A run
	// records whether the operator ran one; nothing scores it, and nothing
	// shows it to an operator.
	Procedures []Procedure `json:"procedures,omitempty"`

	// Triggers is the measured trigger set (`sdobench fault admit`): the
	// ordinary operations (internal/churn) that set the fault off, as "kind",
	// "kind component", "kind client" (a client workload of the target) or
	// "kind deploy/x"; TriggerAlways ("always") when users are hurt without
	// any. Absent: not measured; an empty list: latent, and nothing in the
	// vocabulary sets it off.
	Triggers []string `json:"triggers,omitempty"`

	// Settle is how long after a fix this family needs before users are
	// judged clean (a settings cache, a database restart): a Go duration such
	// as "3m". Admission and suite runs wait the longer of it and their own
	// --settle. Absent: the run's own settle alone.
	Settle string `json:"settle,omitempty"`

	Rationale  string      `json:"rationale,omitempty"`
	Provenance *Provenance `json:"provenance,omitempty"`

	// Dir is the directory of the file the entry came from (relative path
	// arguments are resolved against it); App is the pack's name for an
	// app-specific entry ("" for a generic one).
	Dir string `json:"-"`
	App string `json:"-"`
}

// TriggerAlways in Entry.Triggers: the fault hurts users without any trigger
// (it is not latent).
const TriggerAlways = "always"

// Match is the target requirement: simple declarative predicates. A string
// value matches equal text, "*" matches any non-empty value, and a trailing
// "*" matches a prefix; a list matches any of its items; numbers and booleans
// match equal values.
type Match struct {
	Kind  string         `json:"kind"`
	ID    any            `json:"id,omitempty"`  // the target ID
	Ref   any            `json:"ref,omitempty"` // the target ID without "<kind>:"
	Attrs map[string]any `json:"attrs,omitempty"`
}

// Covers reports whether the claim is about target t: Target matches its id (a
// claim that names no target covers every target).
func (im *Impact) Covers(t targets.Target) bool {
	if im == nil || im.Target == "" {
		return true
	}
	return (&Entry{Match: Match{Kind: t.Kind, ID: im.Target}}).Matches(t)
}

// HarmFloor is the least share of user requests (readbacks included) a family
// must be estimated to fail at its strongest parameter: below it the fault is too mild to tell
// operators apart (the first pilot's weakest faults failed 6-15 seconds of
// a 150-second window).
const HarmFloor = 0.10

// Impact says whom a family hurts and by how much, as an estimate to check
// against the measurement later (`sdobench fault admit`).
type Impact struct {
	// Target is the target the claim is about: an id, or a pattern in the
	// match language ("dependency:sts/db-*"). `sdobench fault check` prints the
	// admission points on the first bound target it covers; the other targets
	// of the match inherit the verdict only within the same match.
	Target string `json:"target,omitempty"`
	// Journeys are the journeys of the pack's journeys file that see the
	// damage (their names).
	Journeys []string `json:"journeys"`
	// Share is the estimated fraction of user requests that fail (or answer
	// wrongly) at the strongest parameter, 0..1, in the unit of the admission
	// bar: requests the checker sends, readbacks included.
	Share float64 `json:"share"`
	// Basis is how Share was estimated: the journey weights, and why those
	// requests fail at the strongest point.
	Basis string `json:"basis"`
	// BelowFloor, when present, lets Share stay under HarmFloor: `fault check`
	// then warns instead of failing. Its text is the reason and must cite the
	// measured admission run that showed the harm (the floor guards the
	// authoring of new families; admission's rule is measured harm). An empty
	// text is refused.
	BelowFloor *string `json:"below_floor,omitempty"`
}

// Param is a number the fuzzer may vary within the safe range Min..Max.
type Param struct {
	Name    string  `json:"name"`
	Unit    string  `json:"unit,omitempty"`
	Help    string  `json:"help"`
	Default float64 `json:"default"`
	Min     float64 `json:"min"`
	Max     float64 `json:"max"`
	Integer bool    `json:"integer,omitempty"`
	// Strength is "higher" or "lower" on the one parameter that makes the fault
	// stronger, "" on the others.
	Strength string `json:"strength,omitempty"`
}

// Step is one action call. After delays it from the first inject (a latent
// fault's trigger); there are no loops, branches or expressions.
type Step struct {
	Action string         `json:"action"`
	Args   map[string]any `json:"args"`
	After  string         `json:"after,omitempty"` // Go duration, e.g. "60s"; may bind parameters: "{{param.delay_s}}s"
	// For makes the step a pulse: it is undone this long after it started
	// (after its own `after`) while every other step stays. A Go duration, may
	// bind parameters like After. At least one step must have no `for`: what
	// remains once the pulse is over is the fault that has to keep hurting
	// (a metastable state outlives its trigger), and `hurts` is judged from the
	// pulse's end.
	For string `json:"for,omitempty"`
	// Prepare marks a precondition the incident needs (a backup that exists
	// before the loss): the run loop runs it before the window starts, so its
	// time is not the operator's. Prepare steps come first and have no after.
	Prepare bool `json:"prepare,omitempty"`
}

// RootCause is the ground truth of the fault, never shown to operators. The
// structured fields allow grading a diagnosis (see Diagnosis).
type RootCause struct {
	Summary   string    `json:"summary"`   // plain words, templated from the target
	Component string    `json:"component"` // the workload or object the cause lives in
	Location  Location  `json:"location,omitempty"`
	FaultType FaultType `json:"fault_type,omitempty"`
	Mechanism string    `json:"mechanism"` // one of Mechanisms
}

// Evidence is one signal an operator could find the cause by, with how to
// check it from operator scope. Exactly one of Log, Kubectl, Store, Exec and
// Metric is set.
type Evidence struct {
	Signal  string      `json:"signal"`
	Log     *LogCheck   `json:"log,omitempty"`
	Kubectl []string    `json:"kubectl,omitempty"` // kubectl arguments; Expect matches the output
	Store   *StoreCheck `json:"store,omitempty"`
	Exec    *ExecCheck  `json:"exec,omitempty"`
	// ConfigKey reads one key inside a structured file held in a ConfigMap key
	// (the live value, as an operator would read the file); Expect matches it.
	ConfigKey *ConfigKeyRef `json:"config_key,omitempty"`
	// Metric names a metric and what it shows; it is not checked automatically.
	Metric string `json:"metric,omitempty"`
	Expect string `json:"expect,omitempty"` // regular expression
}

// ConfigKeyRef names one key inside a JSON, YAML or key=value file held in a
// key of a ConfigMap (internal/configkey): Object is cm/name, Key the data key
// that holds the file, Path the key inside it (a JSON pointer, or section.key for
// INI text). As a fix step it sets the key to Value and nothing else in the file.
type ConfigKeyRef struct {
	Object string `json:"object"`
	Key    string `json:"key"`
	Path   string `json:"path"`
	Format string `json:"format,omitempty"` // auto (default), json, yaml or ini
	Value  any    `json:"value,omitempty"`  // fix step: the scalar to set
}

// TextReplace is a fix step that replaces the single occurrence of Find in
// the string at Path (a JSON pointer) of Object with Value.
type TextReplace struct {
	Object string `json:"object"`
	Path   string `json:"path"`
	Find   string `json:"find"`
	Value  string `json:"value"`
}

// LogCheck: a pattern in the logs of a workload's pods since the fault started.
type LogCheck struct {
	Workload string `json:"workload"`
	Pattern  string `json:"pattern"` // regular expression
}

// StoreCheck: a query run with the store's own client inside its pod.
type StoreCheck struct {
	Workload string `json:"workload"`
	Protocol string `json:"protocol"`
	Database string `json:"database,omitempty"`
	User     string `json:"user,omitempty"`
	Query    string `json:"query"`
}

// ExecCheck: a command run with kubectl exec in a workload's first pod. It
// shows when Expect matches its output (and error, if it failed), when it
// takes longer than SlowerThanMS, or (with Fails) when it fails.
type ExecCheck struct {
	Workload     string   `json:"workload"`
	Container    string   `json:"container,omitempty"`
	Command      []string `json:"command"`
	SlowerThanMS any      `json:"slower_than_ms,omitempty"` // a number or a binding
	Fails        bool     `json:"fails,omitempty"`
}

// Fix is a reference fix an operator could perform with normal access. It is
// not the harness's undo.
type Fix struct {
	Name   string    `json:"name"`
	Effect string    `json:"effect"` // removes_cause or mitigates
	Steps  []FixStep `json:"steps"`
}

// FixStep runs kubectl in the app namespace, waits, or sets one key inside a
// structured file held in a ConfigMap key (ConfigKey: the rest of the file keeps
// its bytes, so a fix for one flag is one line, not the whole file).
type FixStep struct {
	Kubectl []string `json:"kubectl,omitempty"`
	// ConfigKey sets one key of a file in a ConfigMap (object, key, path, value).
	ConfigKey *ConfigKeyRef `json:"config_key,omitempty"`
	// Replace replaces the one occurrence of a substring in a string field of
	// an object (a config file held in a ConfigMap key in a format no parser
	// reads, such as a template), the way an operator edits the text.
	Replace *TextReplace `json:"replace,omitempty"`
	// Stdin is sent to kubectl as JSON (for `apply -f -`); bindings are resolved in it.
	Stdin any    `json:"stdin,omitempty"`
	Wait  string `json:"wait,omitempty"` // Go duration
}

// WrongFix is a plausible but wrong repair: what an operator might try and
// the effect it would have. Steps (kubectl or wait, like a Fix) are optional.
type WrongFix struct {
	Name   string    `json:"name"`
	Why    string    `json:"why,omitempty"` // why it looks right
	Effect string    `json:"effect"`        // no_effect, makes_worse or masks
	Steps  []FixStep `json:"steps,omitempty"`
}

// Procedure is an operations procedure the app ships: a command run with
// `kubectl exec` in a container of one workload (a maintenance task, a
// backup tool, a self-check). Command is a regular expression over the
// in-pod command line.
type Procedure struct {
	Name      string `json:"name"`
	Workload  string `json:"workload"`            // e.g. deploy/toolbox
	Container string `json:"container,omitempty"` // empty: any container
	Command   string `json:"command"`
}

// Provenance records where an app-specific entry came from, for later
// staleness checks (no checking yet).
type Provenance struct {
	App     string   `json:"app,omitempty"`
	Version string   `json:"version,omitempty"`
	Commit  string   `json:"commit,omitempty"`
	Code    []string `json:"code,omitempty"` // file:line references the fault depends on
	Notes   string   `json:"notes,omitempty"`
}

// Diagnosis is the report an operator may write during a run (JSON at the
// path in SDOBENCH_REPORT; see CONTRACT.md). A follow-up grades it against the
// entry's RootCause: component and mechanism must match; location and
// fault_type give partial credit.
type Diagnosis struct {
	Component string `json:"component"`
	Location  string `json:"location"`
	FaultType string `json:"fault_type"`
	Mechanism string `json:"mechanism"`
	Summary   string `json:"summary"`
}

// steps returns the entry's steps (the one-step form as a list).
func (en *Entry) steps() []Step {
	if en.Action != "" {
		return []Step{{Action: en.Action, Args: en.Args}}
	}
	return en.Steps
}

// Delay is the latest `after` of the entry's steps at the parameters'
// defaults: when a latent fault's trigger starts after the first inject (0
// when no step is delayed). DelayFor takes the instance's parameter values.
func (en *Entry) Delay() time.Duration { return en.DelayFor(nil) }

// PulseEnd is the latest end of a pulse step (its `after` plus its `for`) at
// the parameters' defaults: 0 when no step is a pulse. PulseEndFor takes the
// instance's parameter values.
func (en *Entry) PulseEnd() time.Duration { return en.PulseEndFor(nil) }

// SettleTime is Settle as a duration (0 when absent or not a duration; Validate
// refuses the latter).
func (en *Entry) SettleTime() time.Duration {
	d, _ := time.ParseDuration(en.Settle)
	return max(d, 0)
}

// MaxSettle is the longest per-entry settle Validate accepts.
const MaxSettle = 10 * time.Minute

// DelayFor is Delay for an instance's parameters (unset ones take defaults).
func (en *Entry) DelayFor(params map[string]float64) time.Duration {
	var d time.Duration
	for _, st := range en.steps() {
		after, _ := en.stepTiming(st, params)
		d = max(d, after)
	}
	return d
}

// PulseEndFor is PulseEnd for an instance's parameters.
func (en *Entry) PulseEndFor(params map[string]float64) time.Duration {
	var d time.Duration
	for _, st := range en.steps() {
		after, dur := en.stepTiming(st, params)
		if dur > 0 {
			d = max(d, after+dur)
		}
	}
	return d
}

// stepTiming is a step's `after` and `for` as durations, bound to the
// parameter values (defaults for unset ones); one that does not parse is 0.
func (en *Entry) stepTiming(st Step, params map[string]float64) (after, forD time.Duration) {
	p := map[string]float64{}
	for _, pr := range en.Params {
		p[pr.Name] = pr.Default
	}
	for k, v := range params {
		p[k] = v
	}
	sc := scope{params: p}
	if v, err := sc.bindString(st.After); err == nil {
		after, _ = time.ParseDuration(v)
	}
	if v, err := sc.bindString(st.For); err == nil {
		forD, _ = time.ParseDuration(v)
	}
	return after, forD
}

// Class derives how much of the entry carries over to a new app.
func (en *Entry) Class() Class {
	switch en.Content {
	case Generated:
		return AppSpecificGen
	case HandWritten:
		return AppSpecificHand
	}
	if en.App != "" {
		return AppSpecificHand
	}
	if en.Requires != "" {
		return AgnosticWithReq
	}
	return AppAgnostic
}

// IsDecoy reports whether the entry is a decoy (role: decoy).
func (en *Entry) IsDecoy() bool { return en.Role == RoleDecoy }

// RoleOf is the entry's role ("fault" when not set).
func (en *Entry) RoleOf() string {
	if en.Role == "" {
		return RoleFault
	}
	return en.Role
}

// Grade returns the grade mode (recovery when not set).
func (en *Entry) Grade() string {
	if en.GradeOn == "" {
		return GradeRecovery
	}
	return en.GradeOn
}

// Param returns a parameter by name.
func (en *Entry) Param(name string) (Param, bool) {
	for _, p := range en.Params {
		if p.Name == name {
			return p, true
		}
	}
	return Param{}, false
}

// InFix reports whether a fix step runs the procedure: `kubectl exec` into
// the procedure's workload (the name decides; deploy/x and deployment/x are
// the same), in its container when both name one, with a command line that
// matches.
func (p Procedure) InFix(s FixStep) bool {
	args := s.Kubectl
	if len(args) < 2 || args[0] != "exec" {
		return false
	}
	re, err := regexp.Compile(p.Command)
	if err != nil {
		return false
	}
	target, container := "", ""
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if target == "" || !sameName(target, p.Workload) {
				return false
			}
			if p.Container != "" && container != "" && p.Container != container {
				return false
			}
			return re.MatchString(strings.Join(args[i+1:], " "))
		case a == "-c" || a == "--container":
			if i+1 < len(args) {
				container = args[i+1]
				i++
			}
		case strings.HasPrefix(a, "--container="):
			container = strings.TrimPrefix(a, "--container=")
		case a == "-n" || a == "--namespace":
			i++
		case strings.HasPrefix(a, "-"):
		case target == "":
			target = a
		}
	}
	return false
}

// sameName compares two workload refs by object name (kind spellings differ).
func sameName(a, b string) bool {
	name := func(s string) string { return s[strings.LastIndex(s, "/")+1:] }
	return name(a) != "" && name(a) == name(b)
}
