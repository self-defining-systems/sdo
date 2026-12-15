package journey

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

const maxInFlight = 64

// Config configures a Checker. Zero values get defaults (Rate: the spec's rate).
type Config struct {
	BaseURL        string
	Rate           float64 // total requests per second
	SlowThreshold  time.Duration
	RequestTimeout time.Duration
	// FreshShare is the share of requests (0..1) sent on a new connection with
	// no keep-alive, so faults that only affect new connections are seen.
	// 0 means 20%; a negative value turns it off.
	FreshShare float64
	// Seed, when not 0, makes the traffic's random choices repeatable: which
	// journey or readback each request is and the values of rand_int,
	// rand_float and pick (uuid stays random). Timing still varies.
	Seed uint64
	// Trace, when set, gets one line for every request that is not OK:
	// time, journey (or "readback of" it), status or error, and why.
	Trace io.Writer
	// Outcomes, when set, gets one JSON line (Outcome) per request: when it
	// started, its journey ("<journey>-readback" for a readback of one of its
	// writes), whether it was OK and how long it took. That is all a user of
	// the journey saw, so an operator's own monitoring can be fed from it.
	Outcomes io.Writer
}

// Outcome is one line of Config.Outcomes.
type Outcome struct {
	At        time.Time `json:"at"`
	Journey   string    `json:"journey"`
	OK        bool      `json:"ok"`
	LatencyMS int64     `json:"latency_ms"`
}

// ReadbackJourney is the Outcome journey of a readback of journey's writes.
func ReadbackJourney(journey string) string { return journey + "-readback" }

type class int

const (
	clsOK class = iota
	clsFailed
	clsWrong
	clsNone // counted only for Slow: a readback whose class is decided later (dataFail)
)

// firstReadAge is how old a confirmed write must be before the first readback
// of it is preferred: the app gets a moment to make it visible.
const firstReadAge = 2 * time.Second

// unreadMax caps the queue of writes not read back yet; older ones are still
// read back at random and by the verify.
const unreadMax = 256

// entry is a confirmed write plus what is needed to render its readback, and
// what its readbacks found.
type entry struct {
	order checker.Order
	vars  map[string]string
	rb    *Readback

	sec  int64 // second the write request started
	read bool  // taken from the unread queue (or read at random)
	// Readbacks that found the write missing or wrong (not transport errors),
	// and when the last one and the last good one started.
	fails    []dataFail
	lastFail time.Time
	lastOK   time.Time
	// final is what the end-of-run re-read found (checker.Outcome*), "" before.
	final string
	// cleaning is set while the readback's cleanup request runs and retired
	// once it removed the write (Readback.Cleanup): a retired write is not
	// read back, verified or saved again.
	cleaning bool
	retired  bool
}

// done reports whether the write is being or has been cleaned up. c.mu must be held.
func (e *entry) done() bool { return e.cleaning || e.retired }

// dataFail is one readback that found the write missing (cls Failed) or wrong.
type dataFail struct {
	sec int64
	cls class
}

// lost reports whether the write counts as lost: by the verify once it ran,
// before that when its latest readback found it missing or wrong.
func (e *entry) lost() bool {
	if e.final != "" {
		return e.final == checker.OutcomeMissing || e.final == checker.OutcomeWrong
	}
	return len(e.fails) > 0 && !e.lastOK.After(e.lastFail)
}

// Checker sends the spec's traffic and records results. It has the same
// Run, Results and Verify as checker.Checker.
type Checker struct {
	cfg     Config
	spec    *Spec
	clients *checker.Clients
	base    string
	total   float64 // sum of journey weights
	rnd     randSrc // the traffic's random choices (Config.Seed)
	// clock measures a request's latency; nil is the wall clock (a test sets one
	// its fake server moves, so a loaded host cannot make a request slow).
	clock func() time.Time

	mu      sync.Mutex
	buckets map[int64]*checker.Bucket
	totals  checker.Bucket
	ledger  []*entry
	unread  []*entry // writes not read back yet, oldest first (nextUnread)
	seeded  []*entry // data that existed before the inject (seed.go)
	globals map[string]string
	loginGn int // bumped on every login

	outMu sync.Mutex // Config.Outcomes

	setupMu   sync.Mutex
	setupDone bool
	loginMu   sync.Mutex
}

// New validates cfg, applies defaults and returns a Checker.
func New(spec *Spec, cfg Config) (*Checker, error) {
	if spec == nil {
		return nil, errors.New("journey: nil spec")
	}
	if cfg.Rate < 0 || cfg.SlowThreshold < 0 || cfg.RequestTimeout < 0 {
		return nil, errors.New("journey: Rate, SlowThreshold and RequestTimeout must not be negative")
	}
	if cfg.Rate == 0 {
		cfg.Rate = spec.Rate
	}
	if cfg.SlowThreshold == 0 {
		cfg.SlowThreshold = 500 * time.Millisecond
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 3 * time.Second
	}
	if cfg.FreshShare > 1 {
		return nil, errors.New("journey: FreshShare must be at most 1")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("journey: invalid BaseURL %q", cfg.BaseURL)
	}
	c := &Checker{
		cfg: cfg, spec: spec, base: strings.TrimRight(cfg.BaseURL, "/"),
		clients: checker.NewClients(cfg.FreshShare),
		buckets: map[int64]*checker.Bucket{},
		globals: map[string]string{},
		rnd:     globalRand{},
	}
	if cfg.Seed != 0 {
		c.rnd = newSeeded(cfg.Seed)
	}
	for i := range spec.Journeys {
		c.total += spec.Journeys[i].Weight
		// Catch var cycles now rather than as failed requests.
		placeholders := map[string]string{}
		for k := range spec.globalNames {
			placeholders[k] = "x"
		}
		if _, err := evalVars(&spec.Journeys[i], placeholders, nil); err != nil {
			return nil, fmt.Errorf("journey %q: %w", spec.Journeys[i].Name, err)
		}
	}
	return c, nil
}

// evalVars computes a journey's vars once. A var may use other vars in any order.
func (c *Checker) evalVars(j *Journey) (map[string]string, error) {
	return evalVars(j, c.globalsCopy(), c.rnd)
}

func evalVars(j *Journey, g map[string]string, rs randSrc) (map[string]string, error) {
	out := map[string]string{}
	busy := map[string]bool{}
	var get lookup
	get = func(name string) (string, bool) {
		if v, ok := out[name]; ok {
			return v, true
		}
		if raw, ok := j.Vars[name]; ok {
			if busy[name] {
				return "", false
			}
			busy[name] = true
			v, err := render(string(raw), get, rs)
			delete(busy, name)
			if err != nil {
				return "", false
			}
			out[name] = v
			return v, true
		}
		v, ok := g[name]
		return v, ok
	}
	for _, k := range sortedKeys(j.Vars) {
		if _, ok := get(k); !ok {
			return nil, fmt.Errorf("var %q cannot be evaluated (cycle or unknown name)", k)
		}
	}
	return out, nil
}

func (c *Checker) globalsCopy() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	g := make(map[string]string, len(c.globals))
	for k, v := range c.globals {
		g[k] = v
	}
	return g
}

// scope renders with request vars first, then globals.
func (c *Checker) scope(vars map[string]string) lookup {
	g := c.globalsCopy()
	return func(name string) (string, bool) {
		if v, ok := vars[name]; ok {
			return v, true
		}
		v, ok := g[name]
		return v, ok
	}
}

// send renders and sends r. login.header is added unless r sets the same header.
// On 401 or 403 it logs in again and retries once.
func (c *Checker) send(r Request, vars map[string]string) (int, []byte, []*http.Cookie, error) {
	gn := c.loginGeneration()
	code, body, cookies, err := c.sendOnce(r, vars, true)
	if err == nil && c.spec.Login != nil && c.spec.Login.relogin(code) {
		if lerr := c.refreshLogin(gn); lerr != nil {
			return code, body, cookies, nil
		}
		return c.sendOnce(r, vars, true)
	}
	return code, body, cookies, err
}

func (c *Checker) sendOnce(r Request, vars map[string]string, withLogin bool) (int, []byte, []*http.Cookie, error) {
	get := c.scope(vars)
	path, err := render(r.Path, get, c.rnd)
	if err != nil {
		return 0, nil, nil, err
	}
	var payload []byte
	if s, ok := r.Body.(string); ok {
		rb, err := render(s, get, c.rnd)
		if err != nil {
			return 0, nil, nil, err
		}
		payload = []byte(rb)
	}
	hdr := http.Header{}
	if withLogin && c.spec.Login != nil && c.loginGeneration() > 0 {
		for k, v := range c.spec.Login.Header {
			rv, err := render(string(v), get, c.rnd)
			if err != nil {
				return 0, nil, nil, err
			}
			hdr.Set(k, rv)
		}
	}
	for k, v := range r.Headers {
		rv, err := render(string(v), get, c.rnd)
		if err != nil {
			return 0, nil, nil, err
		}
		hdr.Set(k, rv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.RequestTimeout)
	defer cancel()
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, c.base+path, rd)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header = hdr
	if payload != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.clients.Pick().Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, b, resp.Cookies(), nil
}

func (c *Checker) loginGeneration() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loginGn
}

// refreshLogin runs the login again unless someone already did since gn was read.
func (c *Checker) refreshLogin(gn int) error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if c.loginGeneration() != gn {
		return nil
	}
	return c.login()
}

func (c *Checker) login() error {
	l := c.spec.Login
	code, body, cookies, err := c.sendOnce(l.Request, nil, false)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	if !l.Expect.statusOK(code) {
		return fmt.Errorf("login: status %d", code)
	}
	caps, err := captures(body, cookies, l.Capture)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	c.mu.Lock()
	for k, v := range caps {
		c.globals[k] = v
	}
	c.loginGn++
	c.mu.Unlock()
	return nil
}

// captures reads each wanted value: "$.a.b" from the JSON body, "cookie:NAME"
// from a cookie the answer set (a session cookie, sent back in a header).
func captures(body []byte, cookies []*http.Cookie, want map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, name := range sortedKeys(want) {
		if cn, ok := strings.CutPrefix(want[name], "cookie:"); ok {
			v, found := "", false
			for _, ck := range cookies {
				if ck.Name == cn {
					v, found = ck.Raw, true
				}
			}
			if !found {
				return nil, fmt.Errorf("capture %s: no cookie %q in the answer", name, cn)
			}
			out[name] = cookieValue(v, cn)
			continue
		}
		v, err := capturePath(body, want[name])
		if err != nil {
			return nil, fmt.Errorf("capture %s: %w", name, err)
		}
		out[name] = v
	}
	return out, nil
}

// Setup runs the setup steps once, then the login. Their requests are not
// counted in the results. Each step is tried 3 times. Run calls Setup itself
// if it has not run; call it first to see its error.
func (c *Checker) Setup(ctx context.Context) error {
	c.setupMu.Lock()
	defer c.setupMu.Unlock()
	if c.setupDone {
		return nil
	}
	for _, st := range c.spec.Setup {
		n := max(st.Repeat, 1)
		for i := 1; i <= n; i++ {
			attempts, wait := 3, time.Second
			if st.Attempts > 0 {
				attempts = st.Attempts
			}
			if st.WaitMS > 0 {
				wait = time.Duration(st.WaitMS) * time.Millisecond
			}
			if err := c.retryN(ctx, attempts, wait, func() error { return c.setupStep(st, i) }); err != nil {
				return fmt.Errorf("setup %s: %w", st.Name, err)
			}
		}
	}
	if c.spec.Login != nil {
		if err := c.retry(ctx, c.login); err != nil {
			return err
		}
	}
	c.setupDone = true
	return nil
}

func (c *Checker) setupStep(st Step, i int) error {
	vars := map[string]string{"i": fmt.Sprint(i)}
	code, body, cookies, err := c.send(st.Request, vars)
	if err != nil {
		return err
	}
	if !st.Expect.statusOK(code) {
		return fmt.Errorf("status %d: %s", code, snippet(body))
	}
	if why := bodyProblem(body, st.Expect, c.scope(vars)); why != "" {
		return errors.New(why)
	}
	caps, err := captures(body, cookies, st.Capture)
	if err != nil {
		return err
	}
	c.mu.Lock()
	for k, v := range caps {
		c.globals[k] = v
	}
	c.mu.Unlock()
	return nil
}

func (c *Checker) retry(ctx context.Context, f func() error) error {
	return c.retryN(ctx, 3, time.Second, f)
}

func (c *Checker) retryN(ctx context.Context, attempts int, wait time.Duration, f func() error) error {
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if err = f(); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (cancelled; last: %v)", ctx.Err(), err)
		case <-time.After(wait):
		}
	}
	return err
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 120 {
		s = s[:120] + "..."
	}
	return s
}

// bodyProblem checks body_contains and returns what is missing, or "".
func bodyProblem(body []byte, ex Expect, get lookup) string {
	for _, want := range ex.BodyContains {
		w, err := render(string(want), get, nil)
		if err != nil {
			return err.Error()
		}
		if !bytes.Contains(body, []byte(w)) {
			return fmt.Sprintf("body lacks %q", w)
		}
	}
	return ""
}

// Run issues requests at the configured rate until ctx is done, then waits for
// in-flight requests (bounded by RequestTimeout) and returns nil. Like
// checker.Checker, requests are not cancelled by ctx, and when maxInFlight are
// outstanding the attempt is recorded as Failed. It returns an error only if
// Setup fails.
func (c *Checker) Run(ctx context.Context) error {
	if err := c.Setup(ctx); err != nil {
		return err
	}
	interval := time.Duration(float64(time.Second) / c.cfg.Rate)
	if interval <= 0 {
		interval = time.Nanosecond
	}
	sem := make(chan struct{}, maxInFlight)
	var wg sync.WaitGroup
	start := time.Now()
	for n := int64(0); ; n++ {
		next := start.Add(time.Duration(n) * interval)
		if d := time.Until(next); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				wg.Wait()
				return nil
			case <-t.C:
			}
		} else if ctx.Err() != nil {
			wg.Wait()
			return nil
		}
		select {
		case sem <- struct{}{}:
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				c.one()
			}()
		default:
			c.record(time.Now(), clsFailed, 0)
		}
	}
}

func (c *Checker) one() {
	if c.rnd.Float64() < c.spec.readbackChance {
		if e := c.pickEntry(); e != nil {
			c.doReadback(e)
			return
		}
	}
	c.doJourney(c.pickJourney())
}

// pickEntry chooses the write to read back: half the time the newest one not
// read back yet (so a write lost now shows within seconds), otherwise one at
// random (so older data keeps being looked at). A write its readback can no
// longer see (Readback.within), or not yet (Readback.after), is not read back: nil.
func (c *Checker) pickEntry() *entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.ledger) == 0 {
		return nil
	}
	now := time.Now()
	if c.rnd.Float64() < 0.5 {
		if e := c.nextUnread(now); e != nil {
			return e
		}
	}
	e := c.ledger[c.rnd.IntN(len(c.ledger))]
	if e.done() || !e.rb.visible(e.order.ConfirmedAt, now) || !e.rb.due(e.order.ConfirmedAt, now) {
		return nil
	}
	e.read = true
	return e
}

// nextUnread takes the newest write not read back yet that is at least
// firstReadAge old and still in view, or returns nil. c.mu must be held.
func (c *Checker) nextUnread(now time.Time) *entry {
	for i := len(c.unread) - 1; i >= 0; i-- {
		e := c.unread[i]
		if !e.read && (now.Sub(e.order.ConfirmedAt) < firstReadAge || !e.rb.due(e.order.ConfirmedAt, now)) {
			continue
		}
		c.unread = append(c.unread[:i], c.unread[i+1:]...)
		if !e.read && !e.done() && e.rb.visible(e.order.ConfirmedAt, now) {
			e.read = true
			return e
		}
	}
	return nil
}

func (c *Checker) pickJourney() *Journey {
	x := c.rnd.Float64() * c.total
	for i := range c.spec.Journeys {
		if x < c.spec.Journeys[i].Weight {
			return &c.spec.Journeys[i]
		}
		x -= c.spec.Journeys[i].Weight
	}
	return &c.spec.Journeys[len(c.spec.Journeys)-1]
}

func (c *Checker) doJourney(j *Journey) {
	vars, err := c.evalVars(j)
	start := time.Now()
	if err != nil {
		c.record(start, clsFailed, 0)
		c.outcome(j.Name, start, false, 0)
		return
	}
	slowest, ok := c.runBefore(j, vars, start)
	if !ok {
		c.outcome(j.Name, start, false, slowest)
		return
	}
	reqStart := c.now()
	code, body, cookies, err := c.send(j.Request, vars)
	lat := c.now().Sub(reqStart)
	// A slow prerequisite makes the flow slow: the flow counts the slowest of its requests, not their sum.
	lat = max(lat, slowest)
	if err != nil || (!j.Expect.statusOK(code) && (code < 200 || code > 299)) || c.failingListed5xx(j.Expect, code, body, vars) {
		c.trace(start, j.Name, code, err, "failed", body)
		c.record(start, clsFailed, lat)
		c.outcome(j.Name, start, false, lat)
		return
	}
	if !j.Expect.statusOK(code) {
		c.trace(start, j.Name, code, nil, "unexpected status", body)
		c.record(start, clsWrong, lat)
		c.outcome(j.Name, start, false, lat)
		return
	}
	caps, cerr := captures(body, cookies, j.Capture)
	for k, v := range caps {
		vars[k] = v
	}
	cls := clsOK
	if cerr != nil {
		cls = clsWrong
		c.trace(start, j.Name, code, nil, "capture: "+cerr.Error(), body)
	} else if p := bodyProblem(body, j.Expect, c.scope(vars)); p != "" {
		cls = clsWrong
		c.trace(start, j.Name, code, nil, p, body)
	}
	c.record(start, cls, lat)
	c.outcome(j.Name, start, cls == clsOK, lat)
	// Only an acknowledged write is confirmed: a wrong answer (a refusal, an
	// error page with status 200) told the user the write did not work, and
	// is counted once, as a wrong answer now. Its readback would check an
	// effect nobody was promised, and for a readback that writes itself (ask
	// for the whole hotel) the first one after the fault would succeed and be
	// blamed on that later second.
	if cls == clsOK && j.Write {
		c.confirm(j, vars, start)
	}
}

// runBefore sends the journey's prerequisite requests in order, putting their captures into vars. It returns the
// slowest one's latency and false when one failed (the flow is then recorded, once, as Failed or Wrong).
func (c *Checker) runBefore(j *Journey, vars map[string]string, start time.Time) (time.Duration, bool) {
	var slowest time.Duration
	for _, p := range j.Before {
		t0 := c.now()
		code, body, cookies, err := c.send(p.Request, vars)
		lat := c.now().Sub(t0)
		slowest = max(slowest, lat)
		why, cls := "", clsOK
		switch {
		case err != nil || (!p.Expect.statusOK(code) && (code < 200 || code > 299)) || c.failingListed5xx(p.Expect, code, body, vars):
			why, cls = "failed", clsFailed
		case !p.Expect.statusOK(code):
			why, cls = "unexpected status", clsWrong
		default:
			caps, cerr := captures(body, cookies, p.Capture)
			for k, v := range caps {
				vars[k] = v
			}
			if cerr != nil {
				why, cls = "capture: "+cerr.Error(), clsWrong
			} else if pr := bodyProblem(body, p.Expect, c.scope(vars)); pr != "" {
				why, cls = pr, clsWrong
			}
		}
		if cls != clsOK {
			c.trace(start, j.Name+" before "+p.Name, code, err, why, body)
			c.record(start, cls, lat)
			return slowest, false
		}
	}
	return slowest, true
}

// confirm puts an acknowledged write in the ledger. A readback that cannot be rendered is not kept.
func (c *Checker) confirm(j *Journey, vars map[string]string, start time.Time) {
	path, err := render(j.Readback.Request.Path, c.scope(vars), c.rnd)
	if err != nil {
		return
	}
	snap := make(map[string]string, len(vars))
	for k, v := range vars {
		snap[k] = v
	}
	e := &entry{order: checker.Order{ID: path, Item: j.Name, ConfirmedAt: time.Now()}, vars: snap, rb: j.Readback,
		sec: start.Unix()}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ledger = append(c.ledger, e)
	c.unread = append(c.unread, e)
	if len(c.unread) > unreadMax {
		c.unread = append(c.unread[:0], c.unread[len(c.unread)-unreadMax:]...)
	}
}

// Forget drops the writes confirmed between from and to from the ledger: they
// are neither read back during the run nor verified at its end. The run loop
// calls it for a warm-up run, whose writes a fault that loses writes leaves
// missing for good; their readbacks would keep every later second bad.
func (c *Checker) Forget(from, to time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.ledger[:0]
	for _, e := range c.ledger {
		if at := e.order.ConfirmedAt; at.Before(from) || at.After(to) {
			kept = append(kept, e)
		}
	}
	n := len(c.ledger) - len(kept)
	clear(c.ledger[len(kept):])
	c.ledger = kept
	unread := c.unread[:0]
	for _, e := range c.unread {
		if at := e.order.ConfirmedAt; at.Before(from) || at.After(to) {
			unread = append(unread, e)
		}
	}
	clear(c.unread[len(unread):])
	c.unread = unread
	return n
}

// failingListed5xx reports an answer with a 5xx status the pack lists (an app that answers a business error with 500)
// whose body is not the one the pack expects with it: the app is failing (a deadline, a panic), which is a failed
// request, never a wrong answer about data. ParseSpec requires body_contains next to a listed 5xx.
func (c *Checker) failingListed5xx(ex Expect, code int, body []byte, vars map[string]string) bool {
	return code >= 500 && ex.statusOK(code) && bodyProblem(body, ex, c.scope(vars)) != ""
}

// doReadback reads a confirmed write back. A transport error or an error
// status is a failed request now. An answer that says the write is missing
// (MissingStatus) or wrong is kept on the entry: it is a wrong answer now
// unless the write turns out to be lost, then it is stale (Results).
func (c *Checker) doReadback(e *entry) {
	start := time.Now()
	t0 := c.now()
	code, body, _, err := c.send(e.rb.Request, e.vars)
	lat := c.now().Sub(t0)
	name := "readback of " + e.order.Item
	ok := false
	defer func() { c.outcome(ReadbackJourney(e.order.Item), start, ok, lat) }()
	switch {
	case err == nil && code == c.spec.MissingStatus && !e.rb.Expect.statusOK(code):
		if ok = !c.dataFail(e, start, clsFailed, lat); !ok {
			c.trace(start, name, code, nil, "missing", body)
		}
	case err != nil || (!e.rb.Expect.statusOK(code) && (code < 200 || code > 299)) || c.failingListed5xx(e.rb.Expect, code, body, e.vars):
		c.trace(start, name, code, err, "failed", body)
		c.record(start, clsFailed, lat)
	case !e.rb.Expect.statusOK(code) || bodyProblem(body, e.rb.Expect, c.scope(e.vars)) != "":
		if ok = !c.dataFail(e, start, clsWrong, lat); !ok {
			c.trace(start, name, code, nil, "wrong: "+bodyProblem(body, e.rb.Expect, c.scope(e.vars)), body)
		}
	default:
		ok = true
		c.record(start, clsOK, lat)
		c.mu.Lock()
		if start.After(e.lastOK) {
			e.lastOK = start
		}
		clean := e.rb.Cleanup != nil && !e.done()
		if clean {
			e.cleaning = true
		}
		c.mu.Unlock()
		if clean {
			c.cleanup(e)
		}
	}
}

// cleanup sends the readback's cleanup request for a write a readback has
// just found (e.cleaning is set). It is not counted in the results whatever
// it answers: the write is retired when the app removed it (2xx) or says it is
// gone (missing_status); otherwise it stays in the ledger and the next good
// readback tries again.
func (c *Checker) cleanup(e *entry) {
	start := time.Now()
	code, body, _, err := c.send(*e.rb.Cleanup, e.vars)
	ok := err == nil && (code >= 200 && code <= 299 || code == c.spec.MissingStatus)
	if !ok {
		c.trace(start, "cleanup of "+e.order.Item, code, err, "cleanup failed, not counted", body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e.cleaning = false
	e.retired = ok
}

// trace writes one line about a request that was not OK (Config.Trace).
func (c *Checker) trace(at time.Time, name string, code int, err error, why string, body []byte) {
	if c.cfg.Trace == nil {
		return
	}
	status := strconv.Itoa(code)
	if err != nil {
		status = err.Error()
	}
	b := strings.Join(strings.Fields(string(body)), " ")
	if len(b) > 160 {
		b = b[:160]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintf(c.cfg.Trace, "%s %s: %s (%s) %s\n", at.Format("15:04:05.000"), name, status, why, b)
}

// outcome writes one Config.Outcomes line.
func (c *Checker) outcome(journey string, start time.Time, ok bool, lat time.Duration) {
	if c.cfg.Outcomes == nil {
		return
	}
	b, err := json.Marshal(Outcome{At: start.UTC(), Journey: journey, OK: ok, LatencyMS: lat.Milliseconds()})
	if err != nil {
		return
	}
	c.outMu.Lock()
	defer c.outMu.Unlock()
	_, _ = c.cfg.Outcomes.Write(append(b, '\n'))
}

// dataFail records a readback that found its write missing or wrong.
// now is the clock requests are timed by.
func (c *Checker) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// It reports false when the write was being or had been cleaned up: the
// readback raced its own cleanup, which is no failure of the app.
func (c *Checker) dataFail(e *entry, start time.Time, cl class, lat time.Duration) bool {
	c.record(start, clsNone, lat)
	c.mu.Lock()
	defer c.mu.Unlock()
	if e.done() {
		return false
	}
	e.fails = append(e.fails, dataFail{sec: start.Unix(), cls: cl})
	if start.After(e.lastFail) {
		e.lastFail = start
	}
	return true
}

func (c *Checker) record(start time.Time, cl class, lat time.Duration) {
	sec := start.Unix()
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.buckets[sec]
	if b == nil {
		b = &checker.Bucket{Start: time.Unix(sec, 0)}
		c.buckets[sec] = b
	}
	slow := lat > c.cfg.SlowThreshold
	for _, x := range []*checker.Bucket{b, &c.totals} {
		switch cl {
		case clsNone:
		case clsOK:
			x.OK++
		case clsFailed:
			x.Failed++
		case clsWrong:
			x.Wrong++
		}
		if slow {
			x.Slow++
		}
	}
}

// Results returns a snapshot; safe to call while Run is active.
//
// Each confirmed write is placed by what its readbacks found. A lost write
// (see entry.lost: the verify's answer once it ran) moves from OK to Lost in
// the second it was acknowledged, and its failed readbacks are Stale: the
// harm happened when the write was made. A write that is not lost had a bad
// read path at the time of each failed readback: Failed for a missing answer,
// Wrong for a wrong one, as for any other request.
func (c *Checker) Results() checker.Results {
	c.mu.Lock()
	defer c.mu.Unlock()
	bk := make(map[int64]checker.Bucket, len(c.buckets))
	for s, b := range c.buckets {
		bk[s] = *b
	}
	tot := c.totals
	add := func(sec int64, f func(*checker.Bucket)) {
		b, ok := bk[sec]
		if !ok {
			b = checker.Bucket{Start: time.Unix(sec, 0)}
		}
		f(&b)
		f(&tot)
		bk[sec] = b
	}
	now := time.Now()
	for _, e := range c.ledger {
		lost := e.lost()
		// Open: it looks lost by its readbacks, and the verify (or Settle) can
		// still re-read it and find it kept, which makes its failed readbacks
		// requests of their seconds.
		open := lost && e.final == "" && e.rb.visible(e.order.ConfirmedAt, now)
		if lost {
			if b, ok := bk[e.sec]; ok && b.OK > 0 {
				add(e.sec, func(b *checker.Bucket) { b.OK--; b.Lost++ })
			}
		}
		for _, f := range e.fails {
			switch {
			case open:
				add(f.sec, func(b *checker.Bucket) { b.Stale++; b.Unsettled++ })
			case lost:
				add(f.sec, func(b *checker.Bucket) { b.Stale++ })
			case f.cls == clsFailed:
				add(f.sec, func(b *checker.Bucket) { b.Failed++ })
			default:
				add(f.sec, func(b *checker.Bucket) { b.Wrong++ })
			}
		}
	}
	r := checker.Results{OK: tot.OK, Failed: tot.Failed, Wrong: tot.Wrong, Lost: tot.Lost, Stale: tot.Stale, Slow: tot.Slow}
	if len(bk) > 0 {
		lo, hi := int64(1<<62), int64(-1)
		for s := range bk {
			lo, hi = min(lo, s), max(hi, s)
		}
		for s := lo; s <= hi; s++ {
			if b, ok := bk[s]; ok {
				r.Buckets = append(r.Buckets, b)
			} else {
				r.Buckets = append(r.Buckets, checker.Bucket{Start: time.Unix(s, 0)})
			}
		}
	}
	for _, e := range c.ledger {
		r.Confirmed = append(r.Confirmed, e.order)
	}
	return r
}

// Writes lists the confirmed writes in the ledger with what the verify found.
func (c *Checker) Writes() []checker.Write {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]checker.Write, 0, len(c.ledger))
	for _, e := range c.ledger {
		w := checker.Write{ConfirmedAt: e.order.ConfirmedAt, Outcome: e.final}
		if w.Outcome == "" && (len(e.fails) > 0 || !e.lastOK.IsZero()) {
			// Not verified (past its readback's view): what its readbacks found.
			w.Outcome = checker.OutcomeOK
			if e.lost() {
				w.Outcome = checker.OutcomeWrong
			}
		}
		out = append(out, w)
	}
	return out
}

const (
	verifyWorkers  = 8
	verifyAttempts = 3
	verifyDetails  = 20
)

// verifyRecheck is the pause before a write found missing or wrong is read
// once more (a var for tests).
var verifyRecheck = 2 * time.Second

// Verify re-reads every confirmed write with its readback. Transport errors
// and 5xx are retried up to 3 attempts with backoff. A write found missing or
// wrong is read once more after a pause (an eventually consistent view, a
// brief glitch) before it counts as lost. Each write keeps the answer
// (Writes, and Results places its readbacks by it).
func (c *Checker) Verify(ctx context.Context) checker.VerifyResult {
	c.mu.Lock()
	ledger := append([]*entry(nil), c.ledger...)
	c.mu.Unlock()
	return c.verifyEntries(ctx, ledger)
}

// Settle re-reads, like Verify, the writes whose verdict is open and that a
// readback found missing or wrong at or after since, so the seconds of those
// readbacks are known bad or stale before the run ends (an early stop must
// not call them good). It returns how many it re-read.
func (c *Checker) Settle(ctx context.Context, since time.Time) int {
	now := time.Now()
	c.mu.Lock()
	var open []*entry
	for _, e := range c.ledger {
		if e.final == "" && e.lost() && !e.lastFail.Before(since) && e.rb.visible(e.order.ConfirmedAt, now) {
			open = append(open, e)
		}
	}
	c.mu.Unlock()
	if len(open) > 0 {
		c.verifyEntries(ctx, open)
	}
	return len(open)
}

func (c *Checker) verifyEntries(ctx context.Context, ledger []*entry) checker.VerifyResult {
	var (
		res checker.VerifyResult
		mu  sync.Mutex
		wg  sync.WaitGroup
	)
	// A write its readback can no longer see is not re-read (Readback.within),
	// nor one its cleanup removed (Readback.Cleanup).
	now := time.Now()
	inView := ledger[:0:0]
	c.mu.Lock()
	for _, e := range ledger {
		if !e.done() && e.rb.visible(e.order.ConfirmedAt, now) {
			inView = append(inView, e)
		}
	}
	c.mu.Unlock()
	ledger = inView
	res.Checked = len(ledger)
	type answer struct{ kind, msg string }
	got := make([]answer, len(ledger))
	pass := func(idx []int) {
		jobs := make(chan int)
		for i := 0; i < verifyWorkers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					kind, msg := c.verifyOne(ctx, ledger[i])
					mu.Lock()
					got[i] = answer{kind, msg}
					mu.Unlock()
				}
			}()
		}
		for _, i := range idx {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
	}
	all := make([]int, len(ledger))
	for i := range all {
		all[i] = i
	}
	pass(all)
	var again []int
	for i, a := range got {
		if a.kind == checker.OutcomeMissing || a.kind == checker.OutcomeWrong {
			again = append(again, i)
		}
	}
	if len(again) > 0 && sleep(ctx, verifyRecheck) {
		pass(again)
	}
	c.mu.Lock()
	for i, a := range got {
		switch a.kind {
		case checker.OutcomeMissing:
			res.Missing++
		case checker.OutcomeWrong:
			res.Wrong++
		case checker.OutcomeUnreachable:
			res.Unreachable++
		}
		if a.kind != "" && len(res.Details) < verifyDetails {
			res.Details = append(res.Details, fmt.Sprintf("%s: %s %s: %s", a.kind, ledger[i].order.Item, ledger[i].order.ID, a.msg))
		}
		ledger[i].final = a.kind
		if a.kind == "" {
			ledger[i].final = checker.OutcomeOK
		}
	}
	// A write the verify found is done with: clean up the ones no readback
	// cleaned during the traffic (the newest, not due yet when it stopped).
	var clean []*entry
	for _, e := range ledger {
		if e.final == checker.OutcomeOK && e.rb.Cleanup != nil && !e.done() {
			e.cleaning = true
			clean = append(clean, e)
		}
	}
	c.mu.Unlock()
	for _, e := range clean {
		c.cleanup(e)
	}
	sort.Strings(res.Details)
	return res
}

// sleep waits d or until ctx is done; it reports whether the full d passed.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (c *Checker) verifyOne(ctx context.Context, e *entry) (kind, msg string) {
	backoff := 100 * time.Millisecond
	var last string
	for attempt := 1; attempt <= verifyAttempts; attempt++ {
		if attempt > 1 {
			t := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				t.Stop()
				return "unreachable", "verify cancelled; last: " + last
			case <-t.C:
			}
			backoff *= 2
		}
		if ctx.Err() != nil {
			return "unreachable", "verify cancelled"
		}
		code, body, _, err := c.send(e.rb.Request, e.vars)
		ex := e.rb.Expect
		switch {
		case err != nil:
			last = err.Error()
		case code == c.spec.MissingStatus:
			return "missing", fmt.Sprint(code)
		case code >= 500 && ex.statusOK(code) && !c.failingListed5xx(ex, code, body, e.vars):
			return "", "" // a listed 5xx with the body that goes with it is the answer
		case code >= 500:
			last = fmt.Sprintf("status %d", code)
		case ex.statusOK(code):
			if why := bodyProblem(body, ex, c.scope(e.vars)); why != "" {
				return "wrong", why
			}
			return "", ""
		case code >= 200 && code <= 299:
			return "wrong", fmt.Sprintf("status %d, expected %v", code, ex.Status)
		default:
			return "unreachable", fmt.Sprintf("unexpected status %d", code)
		}
	}
	return "unreachable", last
}

// cookieValue is the value of a cookie from its raw Set-Cookie text, exactly
// as the server sent it (still URL-encoded), so it can be sent back as is.
func cookieValue(raw, name string) string {
	v, _, _ := strings.Cut(raw, ";")
	return strings.TrimPrefix(strings.TrimSpace(v), name+"=")
}
