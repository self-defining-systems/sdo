package journey

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

func TestTemplates(t *testing.T) {
	get := func(n string) (string, bool) { v, ok := map[string]string{"a": "1", "tok": "T"}[n]; return v, ok }
	got, err := render("x{{a}}-{{ tok }}-{{pick only}}-{{rand_int 5 5}}", get, nil)
	if err != nil || got != "x1-T-only-5" {
		t.Fatalf("%q %v", got, err)
	}
	u, _ := render("{{uuid}}", get, nil)
	if len(u) != 36 || u[14] != '4' {
		t.Fatalf("uuid %q", u)
	}
	for i := 0; i < 50; i++ {
		f, _ := render("{{rand_float 1.5 2.5}}", get, nil)
		var x float64
		fmt.Sscan(f, &x)
		if x < 1.5 || x > 2.5 {
			t.Fatalf("float %q", f)
		}
		p, _ := render("{{pick a, b ,c}}", get, nil)
		if p != "a" && p != "b" && p != "c" {
			t.Fatalf("pick %q", p)
		}
	}
	if _, err := render("{{nope}}", get, nil); err == nil {
		t.Fatal("unknown name must fail")
	}
	if n, _ := render("{{now_unix}}", get, nil); n == "" {
		t.Fatal("now_unix")
	}
	// add: the sum of integers and of names holding integers (a date one day after another)
	if got, err := render("{{add a 1}}/{{add 10 a 2}}", get, nil); err != nil || got != "2/13" {
		t.Fatalf("add: %q %v", got, err)
	}
	for _, bad := range []string{"{{add a}}", "{{add a tok}}", "{{add a nope}}"} {
		if _, err := render(bad, get, nil); err == nil {
			t.Fatalf("%s must fail", bad)
		}
	}
	if err := checkTemplate("{{add day 1}}", map[string]bool{"day": true}); err != nil {
		t.Fatal(err)
	}
	if err := checkTemplate("{{add dya 1}}", map[string]bool{"day": true}); err == nil {
		t.Fatal("add of an unknown name must fail at load")
	}
}

// The same seed gives the same journey choices and template values; uuid stays unique.
func TestSeedRepeatsTheTraffic(t *testing.T) {
	spec, err := ParseSpec([]byte(`journeys:
  - name: a
    weight: 1
    vars: {u: "{{rand_int 1 1000}}", id: "{{uuid}}"}
    request: {method: GET, path: "/a/{{u}}"}
  - name: b
    weight: 2
    request: {method: GET, path: "/b/{{pick x,y,z}}"}
`))
	if err != nil {
		t.Fatal(err)
	}
	draw := func(seed uint64) (string, map[string]bool) {
		c, err := New(spec, Config{BaseURL: "http://127.0.0.1:1", Seed: seed})
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		ids := map[string]bool{}
		for i := 0; i < 50; i++ {
			j := c.pickJourney()
			vars, err := c.evalVars(j)
			if err != nil {
				t.Fatal(err)
			}
			b.WriteString(j.Name + vars["u"] + ";")
			ids[vars["id"]] = true
		}
		return b.String(), ids
	}
	a, idsA := draw(7)
	b, idsB := draw(7)
	c, _ := draw(8)
	if a != b {
		t.Fatal("same seed, different traffic")
	}
	if a == c {
		t.Fatal("different seeds, same traffic")
	}
	for id := range idsA {
		if id != "" && idsB[id] {
			t.Fatal("uuid repeated across runs with the same seed")
		}
	}
}

func TestCapturePath(t *testing.T) {
	body := []byte(`{"data":{"token":"abc","n":12345678901,"items":[{"id":"x"},{"id":"y"}],"ok":true}}`)
	for path, want := range map[string]string{
		"$.data.token": "abc", "$.data.n": "12345678901", "$.data.items.1.id": "y", "$.data.ok": "true",
		"$.data.items.0": `{"id":"x"}`,
	} {
		if got, err := capturePath(body, path); err != nil || got != want {
			t.Errorf("%s: %q %v", path, got, err)
		}
	}
	for _, path := range []string{"$.nope", "$.data.items.5", "$.data.token.x"} {
		if _, err := capturePath(body, path); err == nil {
			t.Errorf("%s: expected error", path)
		}
	}
	if _, err := capturePath([]byte("nope"), "$.a"); err == nil {
		t.Error("non-JSON must fail")
	}
}

func TestSpecValidation(t *testing.T) {
	bad := map[string]string{
		"no journeys":     "rate: 5\njourneys: []\n",
		"write no rb":     "journeys:\n  - name: a\n    write: true\n    request: {path: /x}\n",
		"rb no write":     "journeys:\n  - name: a\n    request: {path: /x}\n    readback: {request: {path: /y}}\n",
		"unknown var":     "journeys:\n  - name: a\n    request: {path: \"/x/{{nope}}\"}\n",
		"bad path":        "journeys:\n  - name: a\n    request: {path: x}\n",
		"dup":             "journeys:\n  - name: a\n    request: {path: /x}\n  - name: a\n    request: {path: /x}\n",
		"bad func":        "journeys:\n  - name: a\n    request: {path: \"/x/{{rand_int 5 1}}\"}\n",
		"bad capture":     "journeys:\n  - name: a\n    request: {path: /x}\n    capture: {id: data.id}\n",
		"login no header": "login: {request: {path: /l}}\njourneys:\n  - name: a\n    request: {path: /x}\n",
		"capture in req":  "journeys:\n  - name: a\n    request: {path: \"/x/{{id}}\"}\n    capture: {id: \"$.id\"}\n",
		"typo field":      "journeys:\n  - name: a\n    requestt: {path: /x}\n",
		"var cycle":       "journeys:\n  - name: a\n    vars: {p: \"{{q}}\", q: \"{{p}}\"}\n    request: {path: \"/x/{{p}}\"}\n",
	}
	for name, src := range bad {
		spec, err := ParseSpec([]byte(src))
		if err == nil {
			_, err = New(spec, Config{BaseURL: "http://127.0.0.1:1"})
		}
		if err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	s, err := ParseSpec([]byte("journeys:\n  - name: a\n    request: {path: /x}\n"))
	if err != nil || s.Rate != 20 || s.readbackChance != 0.3 || s.MissingStatus != 404 || s.Journeys[0].Weight != 1 || s.Journeys[0].Request.Method != "GET" {
		t.Fatalf("defaults: %+v %v", s, err)
	}
}

// fakeApp is a tiny users+records service with a token that can be revoked.
type fakeApp struct {
	mu       sync.Mutex
	records  map[string]string // id -> user
	token    string
	logins   int
	registry map[string]bool
	hits     map[string]int
	fail5xx  atomic.Bool
	drop     atomic.Bool          // acknowledge writes without storing them (silent write loss)
	forget   func(id string) bool // drop reads for ids (404)
	garble   func(id string) bool // answer with wrong body
}

func newFakeApp() *fakeApp {
	return &fakeApp{records: map[string]string{}, registry: map[string]bool{}, hits: map[string]int{}, token: "t0"}
}

func (a *fakeApp) hit(k string) { a.mu.Lock(); a.hits[k]++; a.mu.Unlock() }

func (a *fakeApp) handler() http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		a.hit("register")
		b, _ := io.ReadAll(r.Body)
		var u struct{ U string }
		_ = json.Unmarshal(b, &u)
		a.mu.Lock()
		a.registry[u.U] = true
		a.mu.Unlock()
		write(w, 201, map[string]any{"data": map[string]string{"user": u.U}})
	})
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		a.hit("login")
		a.mu.Lock()
		a.logins++
		a.token = fmt.Sprintf("t%d", a.logins)
		tok := a.token
		a.mu.Unlock()
		write(w, 200, map[string]string{"token": tok})
	})
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+a.token {
			w.WriteHeader(401)
			return false
		}
		return true
	}
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		a.hit("search")
		if a.fail5xx.Load() {
			w.WriteHeader(503)
			return
		}
		write(w, 200, map[string]string{"q": r.URL.Query().Get("q")})
	})
	mux.HandleFunc("/records", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		a.hit("create")
		if a.fail5xx.Load() {
			w.WriteHeader(503)
			return
		}
		id, user := r.URL.Query().Get("id"), r.URL.Query().Get("user")
		if !a.drop.Load() {
			a.mu.Lock()
			a.records[id] = user
			a.mu.Unlock()
		}
		write(w, 200, map[string]any{"id": id})
	})
	mux.HandleFunc("/records/", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		a.hit("read")
		id := strings.TrimPrefix(r.URL.Path, "/records/")
		if a.fail5xx.Load() {
			w.WriteHeader(503)
			return
		}
		a.mu.Lock()
		user, ok := a.records[id]
		a.mu.Unlock()
		if !ok || (a.forget != nil && a.forget(id)) {
			w.WriteHeader(404)
			return
		}
		if a.garble != nil && a.garble(id) {
			user = "someone-else"
		}
		write(w, 200, map[string]string{"id": id, "user": user})
	})
	return mux
}

const fakeSpec = `
rate: 200
readback_share: 0.5
setup:
  - name: register
    repeat: 3
    request: {method: POST, path: /register, body: '{"U":"user_{{i}}"}'}
    expect: {status: [200, 201]}
login:
  request: {method: POST, path: /login}
  capture: {token: "$.token"}
  header: {Authorization: "Bearer {{token}}"}
journeys:
  - name: search
    weight: 2
    request: {path: "/search?q={{pick a,b}}"}
    expect: {status: [200], body_contains: ['"q"']}
  - name: create
    write: true
    vars: {user: "user_{{rand_int 1 3}}", id: "{{uuid}}"}
    request: {method: POST, path: "/records?id={{id}}&user={{user}}"}
    expect: {status: [200]}
    capture: {rid: "$.id"}
    readback:
      request: {path: "/records/{{rid}}"}
      expect: {status: [200], body_contains: ['"user":"{{user}}"']}
`

func runFor(t *testing.T, c *Checker, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func newChecker(t *testing.T, app *fakeApp) (*Checker, func()) {
	t.Helper()
	srv := httptest.NewServer(app.handler())
	spec, err := ParseSpec([]byte(fakeSpec))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(spec, Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c, srv.Close
}

func TestCheckerHealthyRun(t *testing.T) {
	app := newFakeApp()
	c, done := newChecker(t, app)
	defer done()
	runFor(t, c, 1500*time.Millisecond)
	r := c.Results()
	if r.Failed != 0 || r.Wrong != 0 || r.OK < 100 {
		t.Fatalf("results: %+v", r)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.hits["register"] != 3 || app.hits["login"] != 1 {
		t.Fatalf("setup hits: %v", app.hits)
	}
	if app.hits["search"] == 0 || app.hits["create"] == 0 || app.hits["read"] == 0 {
		t.Fatalf("mix: %v", app.hits)
	}
	if len(r.Confirmed) != app.hits["create"] {
		t.Fatalf("confirmed %d, creates %d", len(r.Confirmed), app.hits["create"])
	}
	if len(r.Buckets) == 0 || r.Confirmed[0].Item != "create" || !strings.HasPrefix(r.Confirmed[0].ID, "/records/") {
		t.Fatalf("shape: %+v", r.Confirmed[0])
	}
	sum := 0
	for _, b := range r.Buckets {
		sum += b.Total()
	}
	if sum != r.OK+r.Failed+r.Wrong {
		t.Fatalf("buckets %d vs totals %d", sum, r.OK+r.Failed+r.Wrong)
	}
}

func TestCheckerLoginRefresh(t *testing.T) {
	app := newFakeApp()
	c, done := newChecker(t, app)
	defer done()
	if err := c.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Revoke the token behind the checker's back: the next request gets 401, logs in and retries.
	app.mu.Lock()
	app.token = "revoked"
	app.mu.Unlock()
	runFor(t, c, 800*time.Millisecond)
	r := c.Results()
	if r.Failed != 0 || r.Wrong != 0 || r.OK == 0 {
		t.Fatalf("results after revoke: %+v", r)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.logins < 2 || app.logins > 5 {
		t.Fatalf("expected a few re-logins (single flight), got %d", app.logins)
	}
}

func TestCheckerFailuresAndSlow(t *testing.T) {
	app := newFakeApp()
	c, done := newChecker(t, app)
	defer done()
	if err := c.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	app.fail5xx.Store(true)
	runFor(t, c, 600*time.Millisecond)
	r := c.Results()
	if r.OK != 0 || r.Failed < 50 || r.Wrong != 0 || len(r.Confirmed) != 0 {
		t.Fatalf("5xx must be Failed and not confirmed: %+v", r)
	}
	bad := false
	for _, b := range r.Buckets {
		bad = bad || b.Bad()
	}
	if !bad {
		t.Fatal("expected a bad second")
	}
}

func TestVerifyMissingWrongOK(t *testing.T) {
	app := newFakeApp()
	c, done := newChecker(t, app)
	defer done()
	runFor(t, c, 1200*time.Millisecond)
	conf := c.Results().Confirmed
	if len(conf) < 10 {
		t.Fatalf("only %d confirmed", len(conf))
	}
	if v := c.Verify(context.Background()); v.Checked != len(conf) || v.Missing+v.Wrong+v.Unreachable != 0 {
		t.Fatalf("clean verify: %+v", v)
	}
	lost, garbled := strings.TrimPrefix(conf[0].ID, "/records/"), strings.TrimPrefix(conf[1].ID, "/records/")
	app.forget = func(id string) bool { return id == lost }
	app.garble = func(id string) bool { return id == garbled }
	v := c.Verify(context.Background())
	if v.Missing != 1 || v.Wrong != 1 || v.Unreachable != 0 || len(v.Details) != 2 {
		t.Fatalf("verify: %+v", v)
	}
	app.forget, app.garble = nil, nil
	app.fail5xx.Store(true)
	v = c.Verify(context.Background())
	if v.Unreachable != len(conf) || v.Missing != 0 {
		t.Fatalf("5xx verify: %+v", v)
	}
}

func TestWrongBodyIs2xxButMismatch(t *testing.T) {
	app := newFakeApp()
	app.garble = func(string) bool { return true }
	c, done := newChecker(t, app)
	defer done()
	// Every readback of these writes is wrong: as far as the checker can
	// tell they are lost, counted when written; the readbacks are stale. Run
	// until a readback has happened (an event; the bound only ends a hung test)
	// rather than for a stretch of time a loaded host may not get one into.
	var r checker.Results
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); {
		runFor(t, c, 200*time.Millisecond)
		if r = c.Results(); r.Lost > 0 && r.Stale > 0 {
			break
		}
	}
	if r.Lost == 0 || r.Stale == 0 || r.Failed != 0 {
		t.Fatalf("garbled readbacks must make their writes Lost: %+v", r.Buckets)
	}
}

func TestSetupFailureStopsRun(t *testing.T) {
	spec, err := ParseSpec([]byte(strings.ReplaceAll(fakeSpec, "/register", "/nothing")))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newFakeApp().handler())
	defer srv.Close()
	c, _ := New(spec, Config{BaseURL: srv.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := c.Run(ctx); err == nil {
		t.Fatal("expected setup error")
	}
}

// Writes confirmed during a warm-up run of a fault that loses writes are
// forgotten after its undo: otherwise readbacks of them keep every later
// second bad (users never look healthy again) and the measured run inherits
// the warm-up's losses.
func TestForgetDropsLostWarmupWrites(t *testing.T) {
	app := newFakeApp()
	c, done := newChecker(t, app)
	defer done()
	from := time.Now()
	runFor(t, c, 600*time.Millisecond)
	to := time.Now()
	lost := map[string]bool{}
	for _, o := range c.Results().Confirmed {
		lost[strings.TrimPrefix(o.ID, "/records/")] = true
	}
	if len(lost) == 0 {
		t.Fatal("no writes confirmed")
	}
	app.forget = func(id string) bool { return lost[id] }
	if n := c.Forget(from, to); n != len(lost) {
		t.Fatalf("forgot %d of %d", n, len(lost))
	}
	before := c.Results()
	runFor(t, c, 600*time.Millisecond)
	r := c.Results()
	if r.Failed != before.Failed || r.Wrong != before.Wrong {
		t.Fatalf("readbacks of forgotten writes: %+v", r)
	}
	if v := c.Verify(context.Background()); v.Missing+v.Wrong+v.Unreachable != 0 || v.Checked == 0 {
		t.Fatalf("verify after forget: %+v", v)
	}
}

// Trace names every request that is not OK, with its journey and why, and
// stays silent about OK ones.
func TestTraceNamesBadRequests(t *testing.T) {
	app := newFakeApp()
	app.garble = func(string) bool { return true }
	srv := httptest.NewServer(app.handler())
	defer srv.Close()
	spec, err := ParseSpec([]byte(fakeSpec))
	if err != nil {
		t.Fatal(err)
	}
	var buf syncBuffer
	c, err := New(spec, Config{BaseURL: srv.URL, Trace: &buf})
	if err != nil {
		t.Fatal(err)
	}
	runFor(t, c, 800*time.Millisecond)
	out := buf.String()
	if !strings.Contains(out, "readback of create: 200 (wrong: body lacks") {
		t.Fatalf("no trace of the wrong readbacks:\n%s", out)
	}
	if strings.Contains(out, "search:") {
		t.Fatalf("OK requests were traced:\n%s", out)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// A setup step that depends on a slow app-side cache gets a longer try budget
// than the default three tries.
func TestSetupStepAttemptsOutlastCacheLag(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hook" && calls.Add(1) < 6 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	spec, err := ParseSpec([]byte(`
rate: 10
setup:
  - name: hook
    attempts: 8
    wait_ms: 5
    request: {method: POST, path: /hook}
    expect: {status: [201]}
journeys:
  - name: ping
    request: {path: /ping}
    expect: {status: [201]}
`))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := New(spec, Config{BaseURL: srv.URL})
	if err := c.Setup(context.Background()); err != nil {
		t.Fatalf("setup should outlast 5 failures: %v", err)
	}
	if _, err := ParseSpec([]byte("rate: 1\nsetup:\n  - {name: x, attempts: -1, request: {path: /}}\njourneys: []\n")); err == nil {
		t.Fatal("negative attempts accepted")
	}
}

// A journey's before steps run first with the journey's vars: an order on a cart that the same flow filled
// never meets an empty cart, and a failing step ends the flow as one failed request without the order.
func TestBeforeStepsRunAheadOfTheJourneyRequest(t *testing.T) {
	var mu sync.Mutex
	carts := map[string]int{}
	var orders, addFails atomic.Int32
	failAdds := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		u := strings.TrimPrefix(r.URL.Path[strings.LastIndex(r.URL.Path, "/"):], "/")
		switch {
		case strings.HasPrefix(r.URL.Path, "/cart/"):
			if failAdds.Load() {
				addFails.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			carts[u]++
			fmt.Fprint(w, `{"items":1}`)
		case strings.HasPrefix(r.URL.Path, "/order/"):
			orders.Add(1)
			if carts[u] == 0 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			delete(carts, u)
			fmt.Fprintf(w, `{"orderId":"o-%s"}`, u)
		}
	}))
	defer srv.Close()
	spec, err := ParseSpec([]byte(`
rate: 50
journeys:
  - name: order
    vars: {u: "{{uuid}}"}
    before:
      - name: add
        request: {method: POST, path: "/cart/{{u}}"}
        expect: {status: [200], body_contains: ['"items":1']}
    request: {method: POST, path: "/order/{{u}}"}
    expect: {status: [200], body_contains: ["o-{{u}}"]}
`))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(spec, Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	runFor(t, c, 600*time.Millisecond)
	r0 := c.Results()
	if r0.Failed != 0 || r0.Wrong != 0 || r0.OK < 5 {
		t.Fatalf("healthy flow: %+v", r0)
	}
	// One request per flow: the prerequisite adds no record of its own.
	if flows := int(orders.Load()); r0.OK+r0.Failed+r0.Wrong != flows {
		t.Fatalf("%d requests recorded for %d flows", r0.OK+r0.Failed+r0.Wrong, flows)
	}
	failAdds.Store(true)
	before := orders.Load()
	runFor(t, c, 400*time.Millisecond)
	r := c.Results()
	if r.Failed == 0 || orders.Load() != before {
		t.Fatalf("a failing before step must fail the flow and skip the order: %+v orders %d->%d", r, before, orders.Load())
	}
	if _, err := ParseSpec([]byte("journeys:\n  - name: a\n    before:\n      - {name: x, request: {path: /{{nope}}}}\n    request: {path: /}\n")); err == nil {
		t.Fatal("unknown template name in a before step accepted")
	}
	if _, err := ParseSpec([]byte("journeys:\n  - name: a\n    before:\n      - {request: {path: /x}}\n    request: {path: /}\n")); err == nil {
		t.Fatal("unnamed before step accepted")
	}
}

// A prerequisite that answers 200 with the wrong body ends the flow as one Wrong request, a slow prerequisite
// makes the flow Slow, and a prerequisite's capture is a var of the journey's request.
func TestBeforeStepsWrongSlowAndCapture(t *testing.T) {
	// Requests are timed by a clock only the slow prerequisite moves, so how
	// fast a loaded host answers decides nothing.
	var (
		clockMu sync.Mutex
		offset  time.Duration
	)
	now := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return time.Unix(1_700_000_000, 0).Add(offset)
	}
	var orders atomic.Int32
	var mode atomic.Int32 // 0 healthy, 1 wrong body, 2 slow
	var badToken atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/cart":
			switch mode.Load() {
			case 1:
				fmt.Fprint(w, `{"nothing":true}`)
				return
			case 2: // the answer took 80 ms
				clockMu.Lock()
				offset += 80 * time.Millisecond
				clockMu.Unlock()
			}
			fmt.Fprint(w, `{"token":"tok-1"}`)
		case strings.HasPrefix(r.URL.Path, "/order/"):
			orders.Add(1)
			if r.URL.Path != "/order/tok-1" {
				badToken.Add(1)
			}
			fmt.Fprint(w, `{"orderId":"o"}`)
		}
	}))
	defer srv.Close()
	spec, err := ParseSpec([]byte(`
rate: 50
journeys:
  - name: order
    before:
      - name: add
        request: {method: POST, path: /cart}
        expect: {status: [200], body_contains: ['"token"']}
        capture: {tok: "$.token"}
    request: {method: POST, path: "/order/{{tok}}"}
    expect: {status: [200], body_contains: ["orderId"]}
`))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(spec, Config{BaseURL: srv.URL, SlowThreshold: 30 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	c.clock = now
	runFor(t, c, 400*time.Millisecond)
	if r := c.Results(); r.Failed != 0 || r.Wrong != 0 || r.Slow != 0 || r.OK == 0 || badToken.Load() != 0 {
		t.Fatalf("healthy flow with a captured var: %+v bad tokens %d", r, badToken.Load())
	}
	mode.Store(2)
	runFor(t, c, 400*time.Millisecond)
	if r := c.Results(); r.Slow == 0 {
		t.Fatalf("a slow prerequisite must make the flow slow: %+v", r)
	}
	before := orders.Load()
	mode.Store(1)
	w0 := c.Results().Wrong
	runFor(t, c, 400*time.Millisecond)
	if r := c.Results(); r.Wrong == w0 || orders.Load() != before {
		t.Fatalf("a wrong prerequisite body must count as Wrong and skip the order: %+v orders %d->%d", r, before, orders.Load())
	}
	if _, err := ParseSpec([]byte("journeys:\n  - name: a\n    before:\n      - {name: x, request: {path: /x}, capture: {t: \"$.t\"}}\n    request: {path: \"/{{t}}\"}\n")); err != nil {
		t.Fatalf("a before capture is known to the request: %v", err)
	}
}

// Outcomes gets every request as one line with only what its user saw: the
// journey (a readback under "<journey>-readback"), start, OK and latency.
func TestOutcomesListEveryRequestByJourney(t *testing.T) {
	app := newFakeApp()
	app.garble = func(string) bool { return true }
	srv := httptest.NewServer(app.handler())
	defer srv.Close()
	spec, err := ParseSpec([]byte(fakeSpec))
	if err != nil {
		t.Fatal(err)
	}
	var buf syncBuffer
	c, err := New(spec, Config{BaseURL: srv.URL, Outcomes: &buf})
	if err != nil {
		t.Fatal(err)
	}
	runFor(t, c, 800*time.Millisecond)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	ok, readbacks := 0, 0
	for _, line := range lines {
		var raw map[string]any
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		if len(raw) != 4 {
			t.Fatalf("line %q has fields beyond journey, at, ok and latency_ms", line)
		}
		var o Outcome
		if err := json.Unmarshal([]byte(line), &o); err != nil || o.Journey == "" || o.At.IsZero() {
			t.Fatalf("bad outcome %q", line)
		}
		if o.Journey == ReadbackJourney("create") {
			readbacks++
			if o.OK {
				t.Fatalf("a garbled readback is OK: %q", line)
			}
		}
		if o.OK {
			ok++
		}
	}
	r := c.Results()
	if readbacks == 0 || ok == 0 || len(lines) < r.OK+r.Failed {
		t.Fatalf("lines %d (ok %d, readbacks %d) for results %+v", len(lines), ok, readbacks, r)
	}
}
