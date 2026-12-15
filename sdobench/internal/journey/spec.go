// Package journey is a traffic checker driven by data: a journeys file says
// what users do, and the checker sends that traffic, records what users saw
// and keeps a ledger of confirmed writes to re-read later. It returns the same
// result types as internal/checker, so the run loop and grading do not care
// which checker produced them.
package journey

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
)

// Str is a string in a pack file that may be written as a number or bool.
type Str string

// UnmarshalJSON accepts a string, number or bool.
func (s *Str) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch x := v.(type) {
	case string:
		*s = Str(x)
	case float64, bool:
		*s = Str(strings.TrimSpace(string(b)))
	default:
		return fmt.Errorf("expected a string, got %s", b)
	}
	return nil
}

// Request is one HTTP request, with templates in Path, Headers and Body.
type Request struct {
	Method  string         `json:"method"`
	Path    string         `json:"path"`
	Headers map[string]Str `json:"headers"`
	Body    any            `json:"body"` // string, or a map/list sent as JSON
}

// Expect says what a good answer looks like.
type Expect struct {
	Status       []int `json:"status"` // default: any 2xx
	BodyContains []Str `json:"body_contains"`
}

// Step is a setup step.
type Step struct {
	Name    string            `json:"name"`
	Repeat  int               `json:"repeat"`
	Request Request           `json:"request"`
	Expect  Expect            `json:"expect"`
	Capture map[string]string `json:"capture"`
	// Attempts is how many times a failing step is tried (0 means 3) and
	// WaitMS the pause between tries in milliseconds (0 means 1000): a step
	// that depends on a settings cache in the app needs a longer budget.
	Attempts int `json:"attempts"`
	WaitMS   int `json:"wait_ms"`
}

// Login gets a credential and says how to send it.
type Login struct {
	Request Request           `json:"request"`
	Expect  Expect            `json:"expect"`
	Capture map[string]string `json:"capture"`
	Header  map[string]Str    `json:"header"`
	// ReloginOn lists the statuses that mean "the credential is gone": the
	// login runs again and the request is retried once (default 401, 403).
	// An app that answers a lost session with another status (a 500) lists it.
	ReloginOn []int `json:"relogin_on"`
}

func (l *Login) relogin(code int) bool {
	if len(l.ReloginOn) == 0 {
		return code == http.StatusUnauthorized || code == http.StatusForbidden
	}
	return slices.Contains(l.ReloginOn, code)
}

// Readback re-reads one write.
type Readback struct {
	Request Request `json:"request"`
	Expect  Expect  `json:"expect"`
	// Within (a Go duration, optional) is how long the readback can see its
	// write, for a view that shows only the newest items (a timeline page):
	// later writes push an older one out of it. A write older than this is
	// not read back, and the verify skips it; whether it was lost is what
	// its readbacks found while it was in view.
	Within string `json:"within"`
	within time.Duration
	// After (a Go duration, optional) is how long the app may take to show
	// its write, for an effect made by asynchronous work (a background job):
	// a write younger than this is not read back yet.
	After string `json:"after"`
	after time.Duration
	// Cleanup (optional) removes the write once a readback has found it, for
	// a write that would otherwise pile up in the app and load it in a way no
	// user would (CI pipelines that no runner will ever pick up). The write is
	// then done: it is not read back again, not verified at the end and not
	// carried in a saved ledger. Its answer is never counted: a cleanup that
	// fails leaves the write in the ledger, to be cleaned after its next good
	// readback. A missing_status answer means it is already gone.
	Cleanup *Request `json:"cleanup"`
}

// due reports whether a write confirmed at `at` should be visible by now.
func (r *Readback) due(at, now time.Time) bool {
	return now.Sub(at) >= r.after
}

// visible reports whether a write confirmed at `at` is still in the view.
func (r *Readback) visible(at, now time.Time) bool {
	return r.within <= 0 || now.Sub(at) <= r.within
}

// Prep is a request a journey sends before its own, with the journey's vars: the earlier clicks of a
// user flow whose last click is the journey (add an item to the cart, then place the order).
type Prep struct {
	Name    string            `json:"name"`
	Request Request           `json:"request"`
	Expect  Expect            `json:"expect"`
	Capture map[string]string `json:"capture"` // later steps, the journey's request and its readback may use these
}

// Journey is one thing users do.
type Journey struct {
	Name   string         `json:"name"`
	Weight float64        `json:"weight"`
	Write  bool           `json:"write"`
	Vars   map[string]Str `json:"vars"`
	// Before are sent in order ahead of Request. One that fails (transport error, a status outside its
	// expect, a missing body_contains) ends the journey, counted as one Failed or Wrong request; the journey
	// is Slow when any of its requests is; only Request's answer is read back. A step's captures are vars
	// for the later steps, Request and the readback.
	Before   []Prep            `json:"before"`
	Request  Request           `json:"request"`
	Expect   Expect            `json:"expect"`
	Capture  map[string]string `json:"capture"`
	Readback *Readback         `json:"readback"`
}

// Spec is a parsed journeys file.
type Spec struct {
	Rate           float64     `json:"rate"`
	ReadbackShare  *float64    `json:"readback_share"`
	MissingStatus  int         `json:"missing_status"`
	Setup          []Step      `json:"setup"`
	Login          *Login      `json:"login"`
	Journeys       []Journey   `json:"journeys"`
	SeedChecks     []SeedCheck `json:"seed_checks"`
	globalNames    map[string]bool
	readbackChance float64
}

// ReadbackChance is the share of the checker's requests that are readbacks of
// earlier writes (readback_share, 0.3 when unset).
func (s *Spec) ReadbackChance() float64 { return s.readbackChance }

// LoadSpec reads and validates a journeys file.
func LoadSpec(path string) (*Spec, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := ParseSpec(data)
	if err != nil {
		return nil, fmt.Errorf("journeys %s: %w", path, err)
	}
	return s, nil
}

// ParseSpec parses and validates journeys data (JSON or the YAML subset).
func ParseSpec(data []byte) (*Spec, error) {
	var s Spec
	if err := apppack.Decode(data, &s); err != nil {
		return nil, err
	}
	if err := s.validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

func (s *Spec) validate() error {
	if s.Rate < 0 {
		return fmt.Errorf("rate must not be negative")
	}
	if s.Rate == 0 {
		s.Rate = 20
	}
	s.readbackChance = 0.3
	if s.ReadbackShare != nil {
		if *s.ReadbackShare < 0 || *s.ReadbackShare > 1 {
			return fmt.Errorf("readback_share must be between 0 and 1")
		}
		s.readbackChance = *s.ReadbackShare
	}
	if s.MissingStatus == 0 {
		s.MissingStatus = http.StatusNotFound
	}
	if s.MissingStatus < 100 || s.MissingStatus > 599 {
		return fmt.Errorf("missing_status %d is not an HTTP status", s.MissingStatus)
	}
	if len(s.Journeys) == 0 {
		return fmt.Errorf("at least one journey is required")
	}

	// Names that setup and login put in the global scope.
	s.globalNames = map[string]bool{}
	for i := range s.Setup {
		st := &s.Setup[i]
		if st.Name == "" {
			return fmt.Errorf("setup step %d has no name", i+1)
		}
		if st.Repeat < 0 {
			return fmt.Errorf("setup %q: repeat must not be negative", st.Name)
		}
		if st.Attempts < 0 || st.WaitMS < 0 {
			return fmt.Errorf("setup %q: attempts and wait_ms must not be negative", st.Name)
		}
		for k := range st.Capture {
			s.globalNames[k] = true
		}
	}
	if s.Login != nil {
		for k := range s.Login.Capture {
			s.globalNames[k] = true
		}
	}
	for i := range s.Setup {
		st := &s.Setup[i]
		known := copyNames(s.globalNames)
		known["i"] = true
		if err := checkRequest("setup "+st.Name, &st.Request, &st.Expect, st.Capture, known); err != nil {
			return err
		}
	}
	if s.Login != nil {
		if err := checkRequest("login", &s.Login.Request, &s.Login.Expect, s.Login.Capture, copyNames(s.globalNames)); err != nil {
			return err
		}
		if len(s.Login.Header) == 0 {
			return fmt.Errorf("login: header is required (how to send the credential)")
		}
		for k, v := range s.Login.Header {
			if err := checkTemplate(string(v), s.globalNames); err != nil {
				return fmt.Errorf("login header %s: %w", k, err)
			}
		}
	}
	seen := map[string]bool{}
	for i := range s.Journeys {
		j := &s.Journeys[i]
		if j.Name == "" {
			return fmt.Errorf("journey %d has no name", i+1)
		}
		if seen[j.Name] {
			return fmt.Errorf("duplicate journey %q", j.Name)
		}
		seen[j.Name] = true
		if j.Weight < 0 {
			return fmt.Errorf("journey %q: weight must not be negative", j.Name)
		}
		if j.Weight == 0 {
			j.Weight = 1
		}
		known := copyNames(s.globalNames)
		for k := range j.Vars {
			known[k] = true
		}
		for k := range j.Capture {
			known[k] = true
		}
		for _, k := range sortedKeys(j.Vars) {
			if err := checkTemplate(string(j.Vars[k]), withoutCaptures(known, j.Capture, j.Vars)); err != nil {
				return fmt.Errorf("journey %q var %s: %w", j.Name, k, err)
			}
		}
		// The request itself may only use vars and globals; captures come from its answer.
		reqKnown := withoutCaptures(known, j.Capture, j.Vars)
		stepKnown := copyNames(reqKnown)
		for i := range j.Before {
			p := &j.Before[i]
			if p.Name == "" {
				return fmt.Errorf("journey %q: before step %d has no name", j.Name, i+1)
			}
			if err := checkRequest("journey "+j.Name+" before "+p.Name, &p.Request, &p.Expect, p.Capture, stepKnown); err != nil {
				return err
			}
			for k := range p.Capture {
				stepKnown[k] = true
				reqKnown[k] = true
				known[k] = true
			}
		}
		if err := checkRequest("journey "+j.Name, &j.Request, &j.Expect, j.Capture, reqKnown); err != nil {
			return err
		}
		if j.Write && j.Readback == nil {
			return fmt.Errorf("journey %q: a write needs a readback", j.Name)
		}
		if !j.Write && j.Readback != nil {
			return fmt.Errorf("journey %q: readback is only for writes (set write: true)", j.Name)
		}
		if j.Readback != nil {
			if err := checkRequest("journey "+j.Name+" readback", &j.Readback.Request, &j.Readback.Expect, nil, known); err != nil {
				return err
			}
			if cl := j.Readback.Cleanup; cl != nil {
				if err := checkRequest("journey "+j.Name+" readback cleanup", cl, &Expect{}, nil, known); err != nil {
					return err
				}
			}
			if w := j.Readback.Within; w != "" {
				d, err := time.ParseDuration(w)
				if err != nil || d <= 0 {
					return fmt.Errorf("journey %q: readback within %q is not a positive duration", j.Name, w)
				}
				j.Readback.within = d
			}
			if a := j.Readback.After; a != "" {
				d, err := time.ParseDuration(a)
				if err != nil || d <= 0 {
					return fmt.Errorf("journey %q: readback after %q is not a positive duration", j.Name, a)
				}
				if j.Readback.within > 0 && d >= j.Readback.within {
					return fmt.Errorf("journey %q: readback after %q is not shorter than within %q", j.Name, a, j.Readback.Within)
				}
				j.Readback.after = d
			}
		}
	}
	return s.validateSeedChecks()
}

// withoutCaptures returns known minus names that are only produced by capture
// (a var of the same name stays known).
func withoutCaptures(known map[string]bool, capture map[string]string, vars map[string]Str) map[string]bool {
	out := copyNames(known)
	for k := range capture {
		if _, isVar := vars[k]; !isVar {
			delete(out, k)
		}
	}
	return out
}

func copyNames(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func checkRequest(what string, r *Request, ex *Expect, capture map[string]string, known map[string]bool) error {
	r.Method = strings.ToUpper(r.Method)
	if r.Method == "" {
		r.Method = http.MethodGet
	}
	if !strings.HasPrefix(r.Path, "/") {
		return fmt.Errorf("%s: request.path %q must start with /", what, r.Path)
	}
	if err := checkTemplate(r.Path, known); err != nil {
		return fmt.Errorf("%s path: %w", what, err)
	}
	for k, v := range r.Headers {
		if err := checkTemplate(string(v), known); err != nil {
			return fmt.Errorf("%s header %s: %w", what, k, err)
		}
	}
	if r.Body != nil {
		if _, isStr := r.Body.(string); !isStr {
			b, err := json.Marshal(r.Body)
			if err != nil {
				return fmt.Errorf("%s body: %w", what, err)
			}
			r.Body = string(b)
		}
		if err := checkTemplate(r.Body.(string), known); err != nil {
			return fmt.Errorf("%s body: %w", what, err)
		}
	}
	for _, c := range ex.Status {
		if c < 100 || c > 599 {
			return fmt.Errorf("%s: expect.status %d is not an HTTP status", what, c)
		}
		if c >= 500 && len(ex.BodyContains) == 0 {
			// without the text that goes with it any 5xx would pass, a panic or a deadline error included
			return fmt.Errorf("%s: expect.status lists %d, which needs body_contains with the text the app answers it with", what, c)
		}
	}
	for _, b := range ex.BodyContains {
		if err := checkTemplate(string(b), known); err != nil {
			return fmt.Errorf("%s body_contains: %w", what, err)
		}
	}
	for name, path := range capture {
		if cn, ok := strings.CutPrefix(path, "cookie:"); ok && name != "" && cn != "" {
			continue
		}
		if name == "" || !strings.HasPrefix(path, "$") || (len(path) > 1 && path[1] != '.') {
			return fmt.Errorf("%s: capture %q path %q must be $, $.a.b or cookie:NAME", what, name, path)
		}
	}
	return nil
}

func (e Expect) statusOK(code int) bool {
	if len(e.Status) == 0 {
		return code >= 200 && code <= 299
	}
	for _, c := range e.Status {
		if c == code {
			return true
		}
	}
	return false
}
