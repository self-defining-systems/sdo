package journey

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// An app that answers a business error with HTTP 500 and sells rooms: a cell has 200 rooms, a booking takes n of
// them and fails with "no room left" when they are not there. The pack books all 200 rooms and reads back by asking
// for one more, which must fail; a lost booking lets the readback succeed (and take a room), and it keeps succeeding
// on every later readback, so a lost write stays visible.
const business500Spec = `
rate: 100
readback_share: 0.5
journeys:
  - name: book
    write: true
    vars: {id: "{{uuid}}"}
    request: {path: "/book?id={{id}}&n=200"}
    expect: {status: [200], body_contains: ["booked"]}
    readback:
      request: {path: "/book?id={{id}}&n=1"}
      expect: {status: [500], body_contains: ["no room left"]}
`

type roomApp struct {
	mu    sync.Mutex
	used  map[string]int
	infra atomic.Bool // the app is failing: a 500 with another text
	drop  atomic.Bool // acknowledge a booking without keeping it
}

func (a *roomApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a.infra.Load() {
		http.Error(w, "context deadline exceeded", http.StatusInternalServerError)
		return
	}
	id := r.URL.Query().Get("id")
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.used[id]+n > 200 {
		http.Error(w, "no room left", http.StatusInternalServerError)
		return
	}
	if !(a.drop.Load() && n == 200) {
		a.used[id] += n
	}
	_, _ = w.Write([]byte("booked"))
}

func newRoomChecker(t *testing.T, app *roomApp, trace *strings.Builder) (*Checker, func()) {
	t.Helper()
	srv := httptest.NewServer(app)
	spec, err := ParseSpec([]byte(business500Spec))
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{BaseURL: srv.URL}
	if trace != nil {
		cfg.Trace = trace
	}
	c, err := New(spec, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c, srv.Close
}

func runRooms(t *testing.T, c *Checker, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestListed5xxIsAnAnswerOnlyWithItsBody(t *testing.T) {
	app := &roomApp{used: map[string]int{}}
	c, done := newRoomChecker(t, app, nil)
	defer done()
	runRooms(t, c, time.Second)
	r := c.Results()
	if r.Failed != 0 || r.Wrong != 0 || r.Lost != 0 || len(r.Confirmed) < 10 {
		t.Fatalf("a healthy app answering the listed 500 must be clean: %+v", r)
	}
	n := len(r.Confirmed)
	if v := c.Verify(context.Background()); v.Checked != n || v.Missing+v.Wrong+v.Unreachable != 0 {
		t.Fatalf("clean verify: %+v", v)
	}
	app.infra.Store(true)
	if v := c.Verify(context.Background()); v.Unreachable != n || v.Wrong != 0 {
		t.Fatalf("a 500 with another text is a failing app, not an answer: %+v", v)
	}
}

// A 500 whose text is not the listed one is a failed request on the live path too, never a wrong answer or a lost write.
func TestListed5xxWithAnotherBodyIsFailedLive(t *testing.T) {
	app := &roomApp{used: map[string]int{}}
	c, done := newRoomChecker(t, app, nil)
	defer done()
	runRooms(t, c, 600*time.Millisecond)
	app.infra.Store(true)
	before := c.Results()
	runRooms(t, c, 600*time.Millisecond)
	r := c.Results()
	if r.Failed <= before.Failed || r.Wrong != before.Wrong || r.Lost != 0 {
		t.Fatalf("deadline 500s must be Failed, not Wrong or Lost: before %+v after %+v", before.Buckets, r.Buckets)
	}
}

// A lost booking stays lost: the first readback books a room, and the next readbacks and the final verify still see it.
func TestLostBookingStaysLostAcrossReadbacks(t *testing.T) {
	app := &roomApp{used: map[string]int{}}
	app.drop.Store(true)
	c, done := newRoomChecker(t, app, nil)
	defer done()
	runRooms(t, c, time.Second)
	r := c.Results()
	if r.Lost == 0 || len(r.Confirmed) == 0 {
		t.Fatalf("every booking was dropped, so they must count as Lost: %+v", r)
	}
	n := len(r.Confirmed)
	for i := 1; i <= 2; i++ {
		if v := c.Verify(context.Background()); v.Wrong != n {
			t.Fatalf("verify %d: a lost booking must stay Wrong (%d of %d): %+v", i, v.Wrong, n, v)
		}
	}
}

func TestParseSpecRefusesAListed5xxWithoutItsBody(t *testing.T) {
	for _, bad := range []string{
		"expect: {status: [500]}",
		"expect: {status: [200, 503]}",
	} {
		spec := "journeys:\n  - name: a\n    request: {path: /a}\n    " + bad + "\n"
		if _, err := ParseSpec([]byte(spec)); err == nil || !strings.Contains(err.Error(), "body_contains") {
			t.Fatalf("%s: want an error naming body_contains, got %v", bad, err)
		}
	}
	ok := "journeys:\n  - name: a\n    request: {path: /a}\n    expect: {status: [500], body_contains: [no room]}\n"
	if _, err := ParseSpec([]byte(ok)); err != nil {
		t.Fatal(err)
	}
}
