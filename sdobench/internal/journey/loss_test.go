package journey

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// runPhases runs the checker from the next whole second t0 until t0+total,
// calling each phase function at its offset. It returns t0.
func runPhases(t *testing.T, c *Checker, total time.Duration, at map[time.Duration]func()) time.Time {
	t.Helper()
	if err := c.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().Truncate(time.Second).Add(time.Second)
	time.Sleep(time.Until(t0))
	ctx, cancel := context.WithDeadline(context.Background(), t0.Add(total))
	defer cancel()
	var wg sync.WaitGroup
	for off, f := range at {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(time.Until(t0.Add(off)))
			f()
		}()
	}
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	return t0
}

func bucketsIn(r checker.Results, from, to time.Time) []checker.Bucket {
	var out []checker.Bucket
	for _, b := range r.Buckets {
		if !b.Start.Before(from) && b.Start.Before(to) {
			out = append(out, b)
		}
	}
	return out
}

// A fault that silently loses writes: the seconds in which lost writes were
// acknowledged are bad, and readbacks of those writes after the fault is gone
// are stale (evidence of past harm), not bad seconds now. Before and after
// the end-of-run verify alike.
func TestLostWritesCountWhenWrittenNotWhenReadBack(t *testing.T) {
	app := newFakeApp()
	c, done := newChecker(t, app)
	defer done()
	t0 := runPhases(t, c, 6*time.Second, map[time.Duration]func(){
		1 * time.Second: func() { app.drop.Store(true) },
		3 * time.Second: func() { app.drop.Store(false) },
	})
	sec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	check := func(when string) {
		t.Helper()
		r := c.Results()
		stale := 0
		for _, b := range bucketsIn(r, sec(4), sec(6)) {
			if b.Bad() || b.Lost > 0 {
				t.Errorf("%s: second after the fault is bad: %+v", when, b)
			}
			stale += b.Stale
		}
		if stale == 0 {
			t.Errorf("%s: no stale readbacks after the fault (lost writes were read back)", when)
		}
		lost := 0
		for _, b := range bucketsIn(r, sec(1), sec(3)) {
			lost += b.Lost
		}
		if lost == 0 {
			t.Errorf("%s: no lost writes counted while the fault was live", when)
		}
	}
	check("live")
	v := c.Verify(context.Background())
	if v.Missing == 0 {
		t.Fatalf("verify found no lost writes: %+v", v)
	}
	check("after verify")
	var lostIn, okAfter, other int
	for _, w := range c.Writes() {
		switch {
		case w.ConfirmedAt.After(sec(1).Add(100*time.Millisecond)) && w.ConfirmedAt.Before(sec(3).Add(-100*time.Millisecond)):
			if w.Outcome == checker.OutcomeMissing {
				lostIn++
			} else {
				other++
			}
		case w.ConfirmedAt.After(sec(3).Add(100 * time.Millisecond)):
			if w.Outcome == checker.OutcomeOK {
				okAfter++
			} else {
				other++
			}
		}
	}
	if lostIn == 0 || okAfter == 0 || other != 0 {
		t.Fatalf("write outcomes: lost during the fault %d, ok after %d, unexpected %d", lostIn, okAfter, other)
	}
}

// Writes still lost after "recovery" keep the seconds bad: the user is still
// being told writes worked that did not. The newest writes are read back
// first, so the loss shows within seconds, before the verify.
func TestWritesLostUntilTheEndStayBad(t *testing.T) {
	app := newFakeApp()
	c, done := newChecker(t, app)
	defer done()
	t0 := runPhases(t, c, 4*time.Second, map[time.Duration]func(){
		1 * time.Second: func() { app.drop.Store(true) },
	})
	for _, b := range bucketsIn(c.Results(), t0.Add(2*time.Second), t0.Add(3*time.Second)) {
		if !b.Bad() || b.Lost == 0 {
			t.Fatalf("second with lost writes not bad before verify: %+v", b)
		}
	}
}

// A read path that answers wrong for a while (data intact underneath) is
// unhealthy at the time of the readback: wrong, not lost.
func TestTransientWrongReadbackIsWrongNotLost(t *testing.T) {
	app := newFakeApp()
	var garbling sync.Mutex
	on := false
	app.garble = func(string) bool { garbling.Lock(); defer garbling.Unlock(); return on }
	set := func(v bool) func() { return func() { garbling.Lock(); on = v; garbling.Unlock() } }
	c, done := newChecker(t, app)
	defer done()
	t0 := runPhases(t, c, 4*time.Second, map[time.Duration]func(){1 * time.Second: set(true), 2 * time.Second: set(false)})
	if v := c.Verify(context.Background()); v.Missing+v.Wrong+v.Unreachable != 0 {
		t.Fatalf("verify: %+v", v)
	}
	r := c.Results()
	wrong := 0
	for _, b := range bucketsIn(r, t0.Add(time.Second), t0.Add(2*time.Second)) {
		wrong += b.Wrong
	}
	if wrong == 0 || r.Lost != 0 || r.Stale != 0 {
		t.Fatalf("wrong in the garbled second %d, lost %d, stale %d", wrong, r.Lost, r.Stale)
	}
}

// The verify reads a write that answers wrong or missing once more after a
// pause before calling it lost: an eventually consistent view or a brief
// glitch is not data loss.
func TestVerifyRereadsBeforeDeclaringLoss(t *testing.T) {
	app := newFakeApp()
	c, done := newChecker(t, app)
	defer done()
	runFor(t, c, 600*time.Millisecond)
	var mu sync.Mutex
	seen := map[string]int{}
	flaky := func(id string) bool { mu.Lock(); defer mu.Unlock(); seen[id]++; return seen[id] == 1 }
	app.forget = flaky
	if v := c.Verify(context.Background()); v.Missing+v.Wrong+v.Unreachable != 0 || v.Checked == 0 {
		t.Fatalf("a missing answer that heals on the re-read is not loss: %+v", v)
	}
	app.forget = nil
	seen = map[string]int{}
	app.garble = flaky
	if v := c.Verify(context.Background()); v.Missing+v.Wrong+v.Unreachable != 0 {
		t.Fatalf("a wrong answer that heals on the re-read is not loss: %+v", v)
	}
}

// The newest write not yet read back is preferred (once it is old enough), so
// a write that is lost now shows within seconds.
func TestNewestUnreadWriteIsReadFirst(t *testing.T) {
	spec, err := ParseSpec([]byte(fakeSpec))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(spec, Config{BaseURL: "http://127.0.0.1:1", Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	mk := func(id string, age time.Duration) *entry {
		e := &entry{order: checker.Order{ID: id, ConfirmedAt: now.Add(-age)}, rb: &Readback{}}
		c.ledger = append(c.ledger, e)
		c.unread = append(c.unread, e)
		return e
	}
	mk("old", time.Minute)
	mid := mk("mid", 5*time.Second)
	mk("young", firstReadAge/2)
	if e := c.nextUnread(now); e != mid {
		t.Fatalf("want the newest write old enough to read, got %+v", e)
	}
	if e := c.nextUnread(now); e == nil || !strings.HasPrefix(e.order.ID, "old") {
		t.Fatalf("then the next newest: %+v", e)
	}
	if e := c.nextUnread(now); e != nil {
		t.Fatalf("a write younger than %s waits: %+v", firstReadAge, e)
	}
}

// A readback of a bounded view (the newest N items of a timeline) cannot see
// a write once enough newer writes arrived. `within` says how long the view
// shows a write: older writes are not read back and the verify skips them;
// whether they were lost is what their readbacks inside the horizon found.
func TestReadbackWithinHorizon(t *testing.T) {
	withWithin := func(v string) string {
		return strings.Replace(fakeSpec, `      request: {path: "/records/{{rid}}"}`,
			"      within: "+v+"\n      request: {path: \"/records/{{rid}}\"}", 1)
	}
	spec, err := ParseSpec([]byte(withWithin("700ms")))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Journeys[1].Readback.within != 700*time.Millisecond {
		t.Fatalf("within not parsed: %+v", spec.Journeys[1].Readback)
	}
	app := newFakeApp()
	srv := httptest.NewServer(app.handler())
	defer srv.Close()
	c, err := New(spec, Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	runFor(t, c, 600*time.Millisecond)
	// Everything written so far drops out of view (as if displaced by newer
	// writes), but read back fine while it was in view.
	app.forget = func(string) bool { return true }
	time.Sleep(800 * time.Millisecond)
	v := c.Verify(context.Background())
	if v.Checked != 0 || v.Missing+v.Wrong != 0 {
		t.Fatalf("writes past the horizon must not be verified: %+v", v)
	}
	for _, w := range c.Writes() {
		if w.Lost() {
			t.Fatalf("a write past the horizon counted lost: %+v", w)
		}
	}
	if _, err := ParseSpec([]byte(withWithin("soon"))); err == nil {
		t.Fatal("a bad within must be rejected")
	}
}

// A readback of an effect made by asynchronous work (a background job) is not
// due at once: `after` keeps writes younger than that from being read back, so
// the app's normal lag is not counted as a wrong answer, while a write still
// not shown after it is.
func TestReadbackAfterWaitsForAsyncWork(t *testing.T) {
	withAfter := func(v string) string {
		if v == "" {
			return fakeSpec
		}
		return strings.Replace(fakeSpec, `      request: {path: "/records/{{rid}}"}`,
			"      after: "+v+"\n      request: {path: \"/records/{{rid}}\"}", 1)
	}
	run := func(after string) int {
		spec, err := ParseSpec([]byte(withAfter(after)))
		if err != nil {
			t.Fatal(err)
		}
		app := newFakeApp()
		var mu sync.Mutex
		created := map[string]time.Time{}
		app.garble = func(id string) bool { // shown only 1 s after the write
			mu.Lock()
			defer mu.Unlock()
			return time.Since(created[id]) < time.Second
		}
		h := app.handler()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/records" {
				mu.Lock()
				created[r.URL.Query().Get("id")] = time.Now()
				mu.Unlock()
			}
			h.ServeHTTP(w, r)
		}))
		defer srv.Close()
		c, err := New(spec, Config{BaseURL: srv.URL, Rate: 100})
		if err != nil {
			t.Fatal(err)
		}
		runFor(t, c, 2500*time.Millisecond)
		return c.Results().Wrong
	}
	if got := run(""); got == 0 {
		t.Fatal("without after, readbacks of fresh writes should see the lag")
	}
	if got := run("1200ms"); got != 0 {
		t.Fatalf("with after, %d readbacks still saw the app's normal lag", got)
	}
	if _, err := ParseSpec([]byte(withAfter("soon"))); err == nil {
		t.Fatal("a bad after must be rejected")
	}
}

// A read path that hides writes for a while (they are kept): live, a write
// whose readback found it missing looks lost, so that readback is stale and
// its verdict open (Bucket.Unsettled): its second is not known to be good.
// Settle re-reads those writes, finds them kept and makes the readbacks
// failed requests of their seconds, exactly as the end-of-run verify does.
func TestOpenReadbackVerdictsSettleLikeTheVerify(t *testing.T) {
	app := newFakeApp()
	var hide atomic.Bool
	app.forget = func(string) bool { return hide.Load() }
	c, done := newChecker(t, app)
	defer done()
	t0 := runPhases(t, c, 3*time.Second, map[time.Duration]func(){
		1 * time.Second: func() { hide.Store(true) },
		2 * time.Second: func() { hide.Store(false) },
	})
	sec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	notGood := func(b checker.Bucket) bool { return b.Bad() || b.Unsettled > 0 }
	open := 0
	for _, b := range bucketsIn(c.Results(), sec(1), sec(2)) {
		open += b.Unsettled
		if b.Stale > 0 && !notGood(b) {
			t.Errorf("live: a second with readbacks of hidden writes looks good: %+v", b)
		}
	}
	if open == 0 {
		t.Fatal("no open readback verdicts while writes were hidden")
	}
	if n := c.Settle(context.Background(), t0); n == 0 {
		t.Fatal("Settle re-read nothing")
	}
	settled := c.Results()
	for _, b := range settled.Buckets {
		if b.Unsettled > 0 || b.Stale > 0 {
			t.Errorf("after Settle a readback verdict is still open or stale: %+v", b)
		}
	}
	bad := 0
	for _, b := range bucketsIn(settled, sec(1), sec(2)) {
		if b.Bad() {
			bad++
		}
	}
	if bad == 0 {
		t.Fatal("after Settle the seconds of the hidden reads are not bad")
	}
	c.Verify(context.Background())
	for i, b := range c.Results().Buckets {
		if i < len(settled.Buckets) && b.Bad() != settled.Buckets[i].Bad() {
			t.Errorf("verify and Settle disagree on %v: %+v vs %+v", b.Start, b, settled.Buckets[i])
		}
	}
}
