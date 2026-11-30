package program

import (
	"fmt"
	"net/url"
	"sdo.dev/operator/sdk"
	"strings"
)

// Command runs inside a named container. Output is discarded; observations are
// exit codes. Stdin permits scripts and byte streams (including tar for cp).
// Credentials must be resolved inside the container through environment refs.
type Command struct {
	Pod       sdk.ObjectRef `json:"pod"`
	Container string        `json:"container"`
	Args      []string      `json:"args"`
	Stdin     string        `json:"stdin,omitempty"`
}

func (c Command) Validate() error {
	if c.Pod.APIVersion != "v1" || c.Pod.Kind != "Pod" || c.Pod.Namespace == "" || c.Pod.Name == "" || c.Container == "" || len(c.Args) == 0 || c.Args[0] == "" {
		return fmt.Errorf("command requires named Pod, container and executable")
	}
	return nil
}

// HTTPRequest uses curl inside a selected container. Its result is curl's exit
// code, including HTTP errors with --fail. Response bodies and stderr are never
// captured. Bearer names an environment variable; it is expanded only there.
type HTTPRequest struct {
	Pod       sdk.ObjectRef            `json:"pod"`
	Container string                   `json:"container"`
	Method    string                   `json:"method"`
	URL       string                   `json:"url"`
	Headers   map[string]string        `json:"headers,omitempty"`
	HeaderEnv map[string]CredentialRef `json:"header_env,omitempty"`
	Body      string                   `json:"body,omitempty"`
	Bearer    *CredentialRef           `json:"bearer,omitempty"`
}

func (h HTTPRequest) Validate() error {
	if err := (Command{Pod: h.Pod, Container: h.Container, Args: []string{"curl"}}).Validate(); err != nil {
		return err
	}
	u, err := url.Parse(h.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("HTTP request requires an http(s) URL without credentials")
	}
	query, queryErr := url.ParseQuery(u.RawQuery)
	if queryErr != nil {
		return fmt.Errorf("invalid HTTP query encoding")
	}
	for name := range query {
		if credentialHTTPName(name) {
			return fmt.Errorf("URL credentials require an environment-referenced container command")
		}
	}

	if h.Method == "" || strings.ContainsAny(h.Method, " \r\n\t") {
		return fmt.Errorf("HTTP method is required")
	}
	for name, value := range h.Headers {
		if credentialHTTPName(name) {
			return fmt.Errorf("authentication headers require environment references")
		}
		if strings.ContainsAny(name+value, "\r\n") {
			return fmt.Errorf("invalid HTTP header")
		}
	}

	for name, ref := range h.HeaderEnv {
		if name == "" || strings.ContainsAny(name, "\r\n:") {
			return fmt.Errorf("invalid HTTP header name")
		}
		if ref.ConfigMap != nil {
			return fmt.Errorf("HTTP credentials require env references")
		}
		if err := ref.Validate(); err != nil {
			return err
		}
	}
	if h.Bearer != nil {
		if h.Bearer.ConfigMap != nil {
			return fmt.Errorf("HTTP credentials require env references")
		}
		return h.Bearer.Validate()
	}
	return nil
}

// ExternalOperation is a serializable exact operation identity for recordings.
type ExternalOperation struct {
	Exec *Command     `json:"exec,omitempty"`
	HTTP *HTTPRequest `json:"http,omitempty"`
}

func (o ExternalOperation) Validate() error {
	if (o.Exec == nil) == (o.HTTP == nil) {
		return fmt.Errorf("external operation requires exactly one command or HTTP request")
	}
	if o.Exec != nil {
		return o.Exec.Validate()
	}
	return o.HTTP.Validate()
}
func (o ExternalOperation) Pod() sdk.ObjectRef {
	if o.Exec != nil {
		return o.Exec.Pod
	}
	if o.HTTP != nil {
		return o.HTTP.Pod
	}
	return sdk.ObjectRef{}
}

// ExternalEffect is controller-recorded transition evidence. It binds exact
// observe/ensure operations and before/after exit codes, never an expected fixed
// snapshot. Replay cannot invent this evidence from an authored program.
type ExternalEffect struct {
	Observe  ExternalOperation `json:"observe"`
	Ensure   ExternalOperation `json:"ensure"`
	Before   int32             `json:"before"`
	After    int32             `json:"after"`
	ExitCode int32             `json:"exit_code"`
	// AfterObserved is false when the controller did not run Observe again after
	// a successful Ensure, so After is the wanted code, assumed. A command can cost
	// a full application boot; the post-apply diagnosis and the alerts, not a
	// repeat of the command, decide whether the state holds.
	AfterObserved bool `json:"after_observed,omitempty"`
	// ApplyMs is how long the observe and ensure took in milliseconds, the
	// action's cost while users fail. Replay reports the recorded value.
	ApplyMs int64 `json:"apply_ms,omitempty"`
}

// EnsureExec runs Observe in a Pod and, unless it already exits with Expect,
// runs Ensure. Observe is a read-only check with three answers: Expect when the
// state holds, the needs-change code (ObservationNeedsChange) when Ensure should
// run, and any other exit when the check itself failed; then Ensure never runs
// and the action fails with that exit code, because a failed check is no
// evidence a write is needed. A successful Ensure is not observed again: the
// post-apply diagnosis and the alerts verify the state. Effects are irreversible.
type EnsureExec struct {
	Observe Command
	Ensure  Command
	Expect  int32
	Reason  string
}

func (EnsureExec) action() {}

// EnsureHTTP sends Observe and, unless it already returns Expect, sends Ensure
// and does not observe again. As for EnsureExec, only the needs-change code
// (ObservationNeedsChange) leads to Ensure. Effects are irreversible.
type EnsureHTTP struct {
	Observe HTTPRequest
	Ensure  HTTPRequest
	Expect  int32
	Reason  string
}

func (EnsureHTTP) action() {}

// RunJob creates a named Job or Pod and waits for its actual completion.
// Replay requires a recorded completion for this exact manifest.
type RunJob struct {
	Object     ApplyObject
	Completion WaitFor
}

func (RunJob) action() {}
func validateExternalAction(action Action) error {
	switch a := action.(type) {
	case EnsureExec:
		if err := a.Observe.Validate(); err != nil {
			return err
		}
		return a.Ensure.Validate()
	case EnsureHTTP:
		if err := a.Observe.Validate(); err != nil {
			return err
		}
		return a.Ensure.Validate()
	case RunJob:
		if err := a.Object.Validate(); err != nil {
			return err
		}
		if a.Object.Ref.Kind != "Job" && a.Object.Ref.Kind != "Pod" {
			return fmt.Errorf("one-off runner requires Job or Pod")
		}
		if a.Completion.Ref != a.Object.Ref {
			return fmt.Errorf("job completion must observe the created object")
		}
		return a.Completion.Validate()
	case *EnsureExec:
		if a != nil {
			return validateExternalAction(*a)
		}
	case *EnsureHTTP:
		if a != nil {
			return validateExternalAction(*a)
		}
	case *RunJob:
		if a != nil {
			return validateExternalAction(*a)
		}
	default:
		return nil
	}
	return fmt.Errorf("nil external action")
}

func credentialHTTPName(name string) bool {
	normalized := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		}
		return -1
	}, name)
	for _, credential := range []string{"authorization", "cookie", "apikey", "token", "secret", "password", "credential"} {
		if strings.Contains(normalized, credential) {
			return true
		}
	}
	return false
}

// CurlHTTPErrorExit is curl's exit code when the server answered an HTTP error
// status (curl --fail), the needs-change answer of an EnsureHTTP observation.
const CurlHTTPErrorExit int32 = 22

// ObservationNeedsChange reports whether an Ensure action's observation exit
// code says the state needs the change: it is the action's NeedsChangeCode and
// not its Expect. Expect means the state holds. Any other code means the check
// did not run as written (an uncaught script error, a missing command, an
// unreachable server): neither answer.
func ObservationNeedsChange(action Action, code int32) bool {
	needs, expect, ok := NeedsChangeCode(action)
	return ok && code != expect && code == needs
}

// NeedsChangeCode returns the one observation exit code that makes an Ensure
// action run its Ensure, and the action's Expect. An EnsureExec observation
// needs the change when it exits 1 (0 when Expect is 1); an EnsureHTTP
// observation when the server answered an HTTP error (CurlHTTPErrorExit). A
// Diagnose that reuses the action's Observe must match on this code: on any
// other code but Expect the action fails and writes nothing. ok is false for
// other actions.
func NeedsChangeCode(action Action) (needs, expect int32, ok bool) {
	switch a := action.(type) {
	case EnsureExec:
		if a.Expect == 1 {
			return 0, a.Expect, true
		}
		return 1, a.Expect, true
	case *EnsureExec:
		if a != nil {
			return NeedsChangeCode(*a)
		}
	case EnsureHTTP:
		return CurlHTTPErrorExit, a.Expect, true
	case *EnsureHTTP:
		if a != nil {
			return NeedsChangeCode(*a)
		}
	}
	return 0, 0, false
}
