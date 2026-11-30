// Package traffic is SDO's app-agnostic synthetic-traffic health machinery.
//
// The detection designer writes, in the application's operational memory, Go
// generators (.sdo/diagnostics/traffic/generators/) that describe user
// journeys as Scenarios: ordered Steps whose Endpoints build requests from a
// seeded random source and shared per-iteration State, and check responses.
// Workload profiles (.sdo/diagnostics/traffic/workloads/<name>.yaml) say
// which scenarios run, how often, and against which SLO.
//
// The Engine owns everything about when and how much: scheduling, arrival,
// rate and concurrency caps, timeouts, latency measurement and the random
// seed of every iteration. Within one run an iteration replays exactly; a
// restarted prober counts from 0 again, so a per-run nonce keeps its values
// different from the last run's. Name created objects with Unique(prefix)
// (fixed-width token), never a constant or the iteration number alone.
// Generators only build requests and judge responses. The accepted memory host runs the
// engine; the controller runtime hands its observations to detectors built
// with NewDetector, which judge each scenario against a sliding-window SLO.
// The default SLO bounds median (p50) latency. Timeouts contribute to rate
// violations only when at least two occur in the window; raw evidence stays
// visible. The count floor is capped at the window size, so one-sample
// windows stay strict. Workload and per-scenario SLOs may override latencyPercentile,
// maxLatency and minTimeouts (one opts into strict timeout sensitivity).
// Nothing here knows about a particular application, and nothing calls an LLM.
package traffic

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strings"
)

// SideEffect classifies what a scenario does to application state.
type SideEffect string

const (
	// SideEffectRead scenarios send only GET and HEAD requests.
	SideEffectRead SideEffect = "read"
	// SideEffectIdempotentWrite scenarios write the same dedicated synthetic
	// data every time, so repeating them changes nothing further.
	SideEffectIdempotentWrite SideEffect = "idempotent-write"
	// SideEffectWriteWithCleanup scenarios create synthetic data and remove
	// it again with their Cleanup steps.
	SideEffectWriteWithCleanup SideEffect = "write-with-cleanup"
)

// FaultClass is a failure a scenario must detect. Every scenario must detect
// FaultUnreachable and FaultErrorStatus; the others are declared when the
// scenario's checks are strong enough to catch them.
type FaultClass string

const (
	// FaultUnreachable: the target refuses connections or does not resolve.
	FaultUnreachable FaultClass = "unreachable"
	// FaultErrorStatus: the target answers with a 5xx status, or an EXEC
	// exits non-zero.
	FaultErrorStatus FaultClass = "error-status"
	// FaultWrongBody: the target answers 200 with an empty or wrong body.
	FaultWrongBody FaultClass = "wrong-body"
	// FaultSlow: the target does not answer within the request timeout.
	FaultSlow FaultClass = "slow"
)

// RequiredFaultClasses are detected by every valid scenario.
var RequiredFaultClasses = []FaultClass{FaultUnreachable, FaultErrorStatus}

var knownFaultClasses = map[FaultClass]bool{
	FaultUnreachable: true, FaultErrorStatus: true, FaultWrongBody: true, FaultSlow: true,
}

const (
	// SyntheticHeader marks every synthetic request so application logs and
	// workload analysis can tell it apart from users.
	SyntheticHeader = "X-SDO-Synthetic"
	// MaxSteps bounds the steps (and, separately, cleanup steps) of a scenario.
	MaxSteps = 8
)

var (
	namePattern     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	scenarioPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
	sshUserPattern  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`)
	methods         = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}
)

// State carries values between the steps of one iteration, for example an ID
// a create step saved for the read and cleanup steps that follow. Every
// iteration starts with State holding only the engine's own keys (StateNow and
// the probe users' credentials).
type State map[string]string

// StateNow is the State key holding the start time of the iteration, RFC 3339
// in UTC. The engine sets it and records the same instant as Sample.At, so
// replaying an iteration with that time rebuilds the same requests. Build
// reads the time from here and never from a clock.
const StateNow = "sdo.now"

// clone returns a copy of s; a nil State yields an empty one.
func (s State) clone() State {
	copied := make(State, len(s))
	for key, value := range s {
		copied[key] = value
	}
	return copied
}

// MethodExec is the method of a request to an "ssh" target: Path is the
// remote command line, run as the target's User signed in with the key of the
// scenario's probe user that declares SSHKey; Body is the command's standard
// input, closed after it is written. Its Response has the command's exit
// status as Status and its standard output, bounded by MaxResponseBody, as
// Body. Query and Headers are not allowed. An EXEC is always a write: it
// carries the Marker, so it runs only in setup, cleanup, or the steps of a
// write scenario.
const MethodExec = "EXEC"

// Request is one request relative to a step's target Service: an HTTP
// request, or an EXEC on an "ssh" target.
type Request struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Query   map[string]string `json:"query,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
	// readOnly is set by an HTTPEndpoint marked Reads.
	readOnly bool
}

// writes reports whether the request may change application state: any
// method but GET and HEAD, unless its endpoint was marked Reads.
func (r Request) writes() bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead && !r.readOnly
}

// Response is what the engine received for a Request. Body is bounded.
type Response struct {
	Status      int
	Header      http.Header
	Body        []byte
	credentials State
	// setup marks the answer to a setup step, whose ExactSet selects rather
	// than judges (selectInSetup).
	setup bool
}

// Verdict is an Endpoint's judgement of one response.
type Verdict struct {
	OK     bool
	Reason string
	// Pending marks "not yet": the effect the step looks for may still arrive.
	// For Setup and Steps, the engine re-builds and re-sends it until it passes, fails
	// (a Verdict that is neither OK nor Pending), or the iteration timeout
	// passes, which fails the step with the last Reason. A pending verdict
	// outside Steps (setup, cleanup) is a failure.
	Pending bool
}

// NotYet is a pending verdict; see Verdict.Pending. Only a read should return
// it: the step is sent again.
func NotYet(format string, args ...any) Verdict {
	return Verdict{Pending: true, Reason: fmt.Sprintf(format, args...)}
}

// Pass accepts a response.
func Pass() Verdict { return Verdict{OK: true} }

// Fail rejects a response with a reason that names what was wrong.
func Fail(format string, args ...any) Verdict {
	return Verdict{Reason: fmt.Sprintf(format, args...)}
}

// Endpoint builds one request and judges its response. Build must derive
// every varying value from rng and state; the engine seeds rng per iteration,
// so the same iteration always builds the same requests. Check may save values
// into state for later steps. Neither may measure time or send requests.
type Endpoint interface {
	Build(ctx context.Context, rng *rand.Rand, state State) (Request, error)
	Check(response Response, state State) Verdict
}

// Step is one named request of a scenario. Target, when set, overrides the
// scenario's target for this step, so one journey can, for example, register
// a key over HTTP and then use it over SSH. Its Service must be the
// scenario's target or one of its DependsOn.
type Step struct {
	Name     string
	Endpoint Endpoint
	Target   *Target
}

// Target is the Service, in the application namespace, a scenario calls.
// Scheme is "http" (the default), "https" or "ssh"; User is the SSH login
// name and is set exactly when Scheme is "ssh".
type Target struct {
	Service string `json:"service"`
	Port    int    `json:"port"`
	Scheme  string `json:"scheme,omitempty"`
	User    string `json:"user,omitempty"`
}

// Scenario is one user journey. DependsOn names the Services on its request
// path, as described in .sdo/arch.md, so a failing scenario localizes the
// fault. Writes must use dedicated synthetic data whose Marker appears in
// every write request.
//
// Setup steps create the scenario's own test data (a test identity, a
// fixture a later read must find) so the scenario never depends on data set up
// by hand. The engine runs them at the start of the first iterations until
// each has succeeded once; a retry resumes at the first step that has not
// succeeded, with the State the earlier ones saved, so a step that succeeded
// (one that created a credential, say) is not repeated when a later one fails.
// Data lost afterwards then fails the Steps instead of being written again,
// also in the controller's verify bursts, which share the continuous probe's
// setup. Setup requests may write in any scenario and must carry the Marker;
// make them idempotent (OrExisting) because a restarted prober runs them
// again. Values they save are visible to every iteration.
type Scenario struct {
	ID          string
	Description string
	Target      Target
	DependsOn   []string
	SideEffect  SideEffect
	Marker      string
	Setup       []Step
	Steps       []Step
	Cleanup     []Step
	Detects     []FaultClass
	// Users are the probe users the scenario signs in as; see ProbeUser.
	Users []ProbeUser
	// Sweep, on a write-with-cleanup scenario that creates a record per
	// iteration, removes its stale leftovers after every iteration; see Sweep.
	Sweep *Sweep
}

// Descriptor is the serializable description of a scenario that travels with
// its observations, so detectors can explain and localize failures without
// the generator code.
type Descriptor struct {
	ID          string       `json:"id"`
	Description string       `json:"description,omitempty"`
	Target      Target       `json:"target"`
	DependsOn   []string     `json:"dependsOn,omitempty"`
	SideEffect  SideEffect   `json:"sideEffect"`
	Setup       []string     `json:"setup,omitempty"`
	Steps       []string     `json:"steps"`
	Detects     []FaultClass `json:"detects"`
}

// Describe returns the scenario's descriptor with its effective fault classes.
func (s Scenario) Describe() Descriptor {
	names := func(steps []Step) []string {
		out := make([]string, 0, len(steps))
		for _, step := range steps {
			out = append(out, step.Name)
		}
		return out
	}
	descriptor := Descriptor{
		ID: s.ID, Description: s.Description, Target: s.normalizedTarget(),
		DependsOn: append([]string(nil), s.DependsOn...), SideEffect: s.SideEffect,
		Steps: names(s.Steps), Detects: s.FaultClasses(),
	}
	if len(s.Setup) > 0 {
		descriptor.Setup = names(s.Setup)
	}
	return descriptor
}

// EventualEndpoint is a read step that waits for the effect of an earlier
// write, made by work the application does after it answered (a background
// job, a queue consumer, a scheduled task). See Eventually.
type EventualEndpoint struct {
	Endpoint Endpoint
}

// Eventually wraps the read that observes a write's asynchronous effect (a
// status that moves on, a result that becomes readable). While the read gets
// an answer below 500 that its check rejects (a wrong body, a 404 while the
// result does not exist yet), the check answers NotYet and the engine sends
// it again until it passes or the iteration deadline nears, which fails the
// step with the last reason: the effect did not arrive in time. A 5xx, a
// 429, a transport error or a timeout fails at once. Only a GET or HEAD may
// be wrapped. The time until the effect appeared is the sample's
// Convergence; the workload's iterationTimeout is the deadline.
func Eventually(endpoint Endpoint) *EventualEndpoint { return &EventualEndpoint{Endpoint: endpoint} }

// Build builds the wrapped read and refuses anything but GET or HEAD, since a
// repeated write could duplicate user-visible data.
func (e *EventualEndpoint) Build(ctx context.Context, rng *rand.Rand, state State) (Request, error) {
	if e == nil || e.Endpoint == nil {
		return Request{}, fmt.Errorf("an eventual step needs the read it repeats")
	}
	request, err := e.Endpoint.Build(ctx, rng, state)
	if err != nil {
		return Request{}, err
	}
	if request.Method != "GET" && request.Method != "HEAD" {
		return Request{}, fmt.Errorf("an eventual step repeats its request, so it must be a GET or HEAD, not %s", request.Method)
	}
	return request, nil
}

// Check passes what the wrapped check passes and answers NotYet for a
// rejected answer below 500 other than 429.
func (e *EventualEndpoint) Check(response Response, state State) Verdict {
	verdict := e.Endpoint.Check(response, state)
	if verdict.OK || verdict.Pending || response.Status >= 500 || response.Status == http.StatusTooManyRequests {
		return verdict
	}
	return NotYet("%s", verdict.Reason)
}

// WaitsForEffect reports whether a step of the scenario waits for an
// asynchronous effect (Eventually).
func (s Scenario) WaitsForEffect() bool {
	for _, step := range s.Steps {
		if _, ok := step.Endpoint.(*EventualEndpoint); ok {
			return true
		}
	}
	return false
}

// StatusOnly reports whether every step (setup excluded) is a declarative
// HTTPEndpoint that checks nothing but the status, so the scenario cannot
// tell a wrong or empty answer from a correct one. An eventual step is judged
// by the read it wraps.
func (s Scenario) StatusOnly() bool {
	for _, step := range s.Steps {
		inner := step.Endpoint
		if eventual, ok := inner.(*EventualEndpoint); ok {
			inner = eventual.Endpoint
		}
		endpoint, ok := inner.(*HTTPEndpoint)
		if !ok || endpoint.ChecksContent() {
			return false
		}
	}
	return len(s.Steps) > 0
}

// FaultClasses returns the required classes followed by the declared ones.
func (s Scenario) FaultClasses() []FaultClass {
	classes := append([]FaultClass(nil), RequiredFaultClasses...)
	for _, class := range s.Detects {
		seen := false
		for _, existing := range classes {
			seen = seen || existing == class
		}
		if !seen {
			classes = append(classes, class)
		}
	}
	return classes
}

func (s Scenario) normalizedTarget() Target { return s.Target.normalized() }

func (t Target) normalized() Target {
	if t.Scheme == "" {
		t.Scheme = "http"
	}
	return t
}

// stepTarget is the target step calls.
func (s Scenario) stepTarget(step Step) Target {
	if step.Target != nil {
		return step.Target.normalized()
	}
	return s.normalizedTarget()
}

func (t Target) validate() error {
	target := t.normalized()
	if !namePattern.MatchString(target.Service) {
		return fmt.Errorf("target service %q must be a Service name", target.Service)
	}
	if target.Port < 1 || target.Port > 65535 {
		return fmt.Errorf("target port %d is out of range", target.Port)
	}
	switch target.Scheme {
	case "http", "https":
		if target.User != "" {
			return fmt.Errorf("target %s: only an ssh target has a User", target.Service)
		}
	case "ssh":
		if !sshUserPattern.MatchString(target.User) {
			return fmt.Errorf("target %s: an ssh target needs a User, one word of letters, digits, '_', '.' or '-'", target.Service)
		}
	default:
		return fmt.Errorf("target %s: scheme must be http, https or ssh", target.Service)
	}
	return nil
}

// Validate reports the first problem that makes the scenario unsafe or
// ambiguous. Rules that depend on built requests (read scenarios send only
// GET/HEAD; writes carry the marker) are enforced by the engine per request;
// a declarative HTTPEndpoint step of a read scenario is also checked here.
func (s Scenario) Validate() error {
	if !scenarioPattern.MatchString(s.ID) {
		return fmt.Errorf("scenario id %q must be lowercase letters, digits, '.', '_', or '-'", s.ID)
	}
	if err := s.Target.validate(); err != nil {
		return fmt.Errorf("scenario %s: %w", s.ID, err)
	}
	onPath := map[string]bool{s.Target.Service: true}
	for _, service := range s.DependsOn {
		if !namePattern.MatchString(service) {
			return fmt.Errorf("scenario %s: dependency %q must be a Service name", s.ID, service)
		}
		onPath[service] = true
	}
	if len(s.Steps) == 0 || len(s.Steps) > MaxSteps {
		return fmt.Errorf("scenario %s: needs 1 to %d steps", s.ID, MaxSteps)
	}
	if len(s.Cleanup) > MaxSteps || len(s.Setup) > MaxSteps {
		return fmt.Errorf("scenario %s: at most %d setup and %d cleanup steps", s.ID, MaxSteps, MaxSteps)
	}
	for _, step := range append(append(append([]Step(nil), s.Setup...), s.Steps...), s.Cleanup...) {
		if !scenarioPattern.MatchString(step.Name) {
			return fmt.Errorf("scenario %s: step name %q must be lowercase letters, digits, '.', '_', or '-'", s.ID, step.Name)
		}
		if step.Endpoint == nil {
			return fmt.Errorf("scenario %s: step %s has no endpoint", s.ID, step.Name)
		}
		if step.Target != nil {
			if err := step.Target.validate(); err != nil {
				return fmt.Errorf("scenario %s: step %s: %w", s.ID, step.Name, err)
			}
			if !onPath[step.Target.Service] {
				return fmt.Errorf("scenario %s: step %s calls Service %s, which is neither the scenario's target nor in DependsOn", s.ID, step.Name, step.Target.Service)
			}
		}
	}
	if err := s.validateUsers(); err != nil {
		return err
	}
	if s.Sweep != nil {
		if err := s.Sweep.validate(s); err != nil {
			return err
		}
	}
	for _, class := range s.Detects {
		if !knownFaultClasses[class] {
			return fmt.Errorf("scenario %s: unknown fault class %q", s.ID, class)
		}
	}
	if len(s.Setup) > 0 && (strings.TrimSpace(s.Marker) == "" || len(s.Marker) < 6) {
		return fmt.Errorf("scenario %s: setup steps write; they need a Marker of at least 6 characters naming their synthetic data", s.ID)
	}
	switch s.SideEffect {
	case SideEffectRead:
		if len(s.Cleanup) > 0 {
			return fmt.Errorf("scenario %s: SideEffectRead never has Cleanup; remove it, or use SideEffectWriteWithCleanup for a write followed by deletion", s.ID)
		}
		for _, step := range s.Steps {
			if s.stepTarget(step).Scheme == "ssh" {
				return fmt.Errorf("scenario %s: read scenario step %s runs an EXEC on an ssh target, which writes; move it to a setup step or declare a write side effect", s.ID, step.Name)
			}
			if endpoint, ok := step.Endpoint.(*HTTPEndpoint); ok && endpoint.Method != http.MethodGet && endpoint.Method != http.MethodHead && !endpoint.readOnly {
				return fmt.Errorf("scenario %s: read scenario step %s sends %s; mark it .Reads() if it changes nothing (a search, a sign-in), move the write to a setup step, or declare a write side effect", s.ID, step.Name, endpoint.Method)
			}
		}
	case SideEffectIdempotentWrite, SideEffectWriteWithCleanup:
		if strings.TrimSpace(s.Marker) == "" || len(s.Marker) < 6 {
			return fmt.Errorf("scenario %s: a write scenario needs a Marker of at least 6 characters naming its synthetic data", s.ID)
		}
		if s.SideEffect == SideEffectWriteWithCleanup && len(s.Cleanup) == 0 {
			return fmt.Errorf("scenario %s: SideEffectWriteWithCleanup needs Cleanup steps ending in a read that verifies deletion; use SideEffectIdempotentWrite only for writes that reuse bounded synthetic data", s.ID)
		}
		if s.SideEffect == SideEffectIdempotentWrite && len(s.Cleanup) > 0 {
			return fmt.Errorf("scenario %s: SideEffectIdempotentWrite cannot have Cleanup; use SideEffectWriteWithCleanup for writes that depend on deletion", s.ID)
		}
	case "":
		if _, err := InferSideEffect(s); err != nil {
			return fmt.Errorf("scenario %s: %w", s.ID, err)
		}
		return fmt.Errorf("scenario %s: SideEffect is empty; run it through CompleteCatalog, which infers it", s.ID)
	default:
		return fmt.Errorf("scenario %s: sideEffect must be %q, %q, or %q",
			s.ID, SideEffectRead, SideEffectIdempotentWrite, SideEffectWriteWithCleanup)
	}
	return nil
}

// Catalog is the set of scenarios an application's generators provide.
type Catalog []Scenario

// Validate validates every scenario and rejects duplicate IDs.
func (c Catalog) Validate() error {
	if len(c) == 0 {
		return fmt.Errorf("traffic catalog has no scenarios")
	}
	seen := make(map[string]bool, len(c))
	for _, scenario := range c {
		if err := scenario.Validate(); err != nil {
			return err
		}
		if seen[scenario.ID] {
			return fmt.Errorf("duplicate scenario id %q", scenario.ID)
		}
		seen[scenario.ID] = true
	}
	return nil
}

// Scenario returns the scenario with the given ID.
func (c Catalog) Scenario(id string) (Scenario, bool) {
	for _, scenario := range c {
		if scenario.ID == id {
			return scenario, true
		}
	}
	return Scenario{}, false
}

// checkRequest enforces the per-request safety rules the engine applies to
// every built request. Writes carry the marker (reads never need it); a read
// scenario writes only in its setup steps.
func checkRequest(scenario Scenario, target Target, request Request, phase stepPhase, state State) error {
	if target.Scheme == "ssh" {
		if request.Method != MethodExec {
			return fmt.Errorf("an ssh target runs only %s requests, not %q", MethodExec, request.Method)
		}
		if strings.TrimSpace(request.Path) == "" || strings.ContainsAny(request.Path, "\x00\r\n") {
			return fmt.Errorf("EXEC command must be one non-empty line")
		}
		if len(request.Query) > 0 || len(request.Headers) > 0 {
			return fmt.Errorf("an EXEC request has no query or headers")
		}
	} else if !methods[request.Method] {
		return fmt.Errorf("method %q is not one of GET, HEAD, POST, PUT, PATCH, DELETE", request.Method)
	} else if !strings.HasPrefix(request.Path, "/") || strings.HasPrefix(request.Path, "//") ||
		strings.Contains(request.Path, "://") || strings.ContainsAny(request.Path, "?# \t\r\n") {
		return fmt.Errorf("path %q must be an absolute path on the target, without a host, query, or fragment", request.Path)
	}
	for name := range request.Headers {
		if strings.EqualFold(name, "Host") || strings.EqualFold(name, SyntheticHeader) {
			return fmt.Errorf("headers may not set %s", name)
		}
	}
	write := request.writes()
	if write && scenario.SideEffect == SideEffectRead && phase != phaseSetup {
		return fmt.Errorf("read scenario sent %s; mark the step .Reads() if it changes nothing, declare a write side effect, or move the write to a setup step", request.Method)
	}
	// Only writes carry the marker: a read changes nothing, wherever it runs.
	marked := write && (phase != phaseStep || scenario.SideEffect != SideEffectRead)
	if marked && !requestMentions(request, scenario.Marker) && !namesOwnValue(request, state) {
		return fmt.Errorf("request must carry the synthetic marker %q in its path, body or query, or address a record by the value a marked write of this scenario saved (SaveJSON)", scenario.Marker)
	}
	return nil
}

// stepPhase is the part of a scenario a step belongs to.
type stepPhase int

const (
	phaseStep stepPhase = iota
	phaseSetup
	phaseCleanup
)

func requestMentions(request Request, marker string) bool {
	if marker == "" {
		return false
	}
	if strings.Contains(request.Body, marker) || strings.Contains(request.Path, marker) {
		return true
	}
	for _, values := range []map[string]string{request.Query, request.Headers} {
		for key, value := range values {
			if strings.Contains(key, marker) || strings.Contains(value, marker) {
				return true
			}
		}
	}
	return false
}
