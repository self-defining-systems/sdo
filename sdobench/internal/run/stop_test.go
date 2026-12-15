package run

import (
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// seconds builds one bucket per second from t0: 'b' bad, '.' good, ' ' empty.
func seconds(t0 time.Time, pattern string) []checker.Bucket {
	var out []checker.Bucket
	for i, c := range pattern {
		b := checker.Bucket{Start: t0.Add(time.Duration(i) * time.Second)}
		switch c {
		case 'b':
			b.Failed = 20
		case '.':
			b.OK = 20
		}
		out = append(out, b)
	}
	return out
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

func TestEarlyStop(t *testing.T) {
	r := DefaultEarlyStop
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	full := 150 * time.Second
	at := func(pattern string) window {
		// now is the end of the pattern plus the bucket lag
		return window{buckets: seconds(t0, pattern), inject: t0, now: t0.Add(time.Duration(len(pattern))*time.Second + lag), full: full, actionsOK: true, causeGone: true}
	}
	active := func(w window) window { w.causeGone = false; return w }
	cases := []struct {
		name    string
		w       window
		want    string
		wantAdd int
	}{
		{"hurt then healthy 20 s", at(repeat("b", 30) + repeat(".", 20)), StopHealthy, 0},
		{"healthy but before the minimum window", at(repeat("b", 5) + repeat(".", 20)), "", 0},
		{"never hurt and still in place: a slow fault may still show", active(at(repeat(".", 80))), "", 0},
		{"hurt then healthy, but the fault is still in place", active(at(repeat("b", 30) + repeat(".", 60))), "", 0},
		{"healthy only 19 s", at(repeat("b", 30) + repeat(".", 19)), "", 0},
		{"on and off with 15 s gaps: 20 clean s is not enough", at(repeat("b"+repeat(".", 15), 3) + "b" + repeat(".", 25)), "", 0},
		{"on and off with 15 s gaps: 30 clean s is", at(repeat("b"+repeat(".", 15), 3) + "b" + repeat(".", 30)), StopHealthy, 0},
		{"hurt for the whole stuck period", at(repeat(".", 10) + repeat("b", 60)), StopUnrecovered, 76},
		{"stuck stops whether or not the fault is in place", active(at(repeat(".", 10) + repeat("b", 60))), StopUnrecovered, 76},
		{"hurt 90% of the stuck period", at(repeat(".", 10) + repeat("bbbbbbbbb.", 6)), StopUnrecovered, 68},
		{"hurt 80%: keep going", at(repeat(".", 10) + repeat("bbbbbbbb..", 6)), "", 0},
	}
	for _, c := range cases {
		got, _, add := r.decide(c.w)
		if got != c.want || add != c.wantAdd {
			t.Errorf("%s: got %q +%d, want %q +%d", c.name, got, add, c.want, c.wantAdd)
		}
	}

	// The operator acted 10 s ago: it may still be fixing things.
	w := at(repeat("b", 30) + repeat(".", 20))
	w.lastAction = w.now.Add(-lag - 10*time.Second)
	if got, _, _ := r.decide(w); got != "" {
		t.Errorf("stopped %q right after an operator action", got)
	}
	w.lastAction = w.now.Add(-lag - 25*time.Second)
	if got, _, _ := r.decide(w); got != StopHealthy {
		t.Errorf("an action 25 s ago should not hold the window: %q", got)
	}
	// An operator that does not report its actions is never cut short.
	w = at(repeat("b", 30) + repeat(".", 20))
	w.actionsOK = false
	if got, _, _ := r.decide(w); got != "" {
		t.Errorf("stopped %q without knowing the operator's actions", got)
	}
	// Never hurt, but the cause is gone (removed before it showed): healthy.
	w = active(at(repeat(".", 50)))
	if !r.needsCause(w) {
		t.Error("needsCause should ask for the fault's state")
	}
	w.causeGone = true
	if got, end, _ := r.decide(w); got != StopHealthy || !end.Equal(w.now.Add(-lag)) {
		t.Errorf("cause gone and healthy: %q, ends at %v (want the last second seen)", got, end)
	}
	// Past the full window nothing is stopped early.
	w = at(repeat("b", 30) + repeat(".", 130))
	if got, _, _ := r.decide(w); got != "" {
		t.Errorf("past the full window: %q", got)
	}
}

// An operator whose own process (an agent) is still running is never cut
// short: a long read-only investigation looks quiet but is work. Once it has
// finished, the usual stops apply.
func TestEarlyStopWaitsForARunningOperator(t *testing.T) {
	r := DefaultEarlyStop
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(pattern string, running bool) window {
		return window{buckets: seconds(t0, pattern), inject: t0, now: t0.Add(time.Duration(len(pattern))*time.Second + lag), full: 600 * time.Second, actionsOK: true, running: running, causeGone: true}
	}
	for _, p := range []string{repeat("b", 200), repeat("b", 30) + repeat(".", 60)} {
		if got, _, _ := r.decide(at(p, true)); got != "" {
			t.Errorf("stopped %q while the operator is still running", got)
		}
		if got, _, _ := r.decide(at(p, false)); got == "" {
			t.Errorf("did not stop once the operator finished")
		}
	}
}

// A fault with a delayed trigger has not shown before the trigger: the window
// may not end healthy until the trigger plus the settle period have passed,
// whatever users saw before (a rollout blip, or a cause that looks gone).
func TestEarlyStopWaitsForADelayedTrigger(t *testing.T) {
	r := DefaultEarlyStop
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(pattern string) window {
		return window{buckets: seconds(t0, pattern), inject: t0, now: t0.Add(time.Duration(len(pattern))*time.Second + lag), full: 150 * time.Second, actionsOK: true, trigger: 60 * time.Second, causeGone: true}
	}
	if got, _, _ := r.decide(at(repeat("b", 5) + repeat(".", 45))); got != "" {
		t.Errorf("stopped %q before the trigger", got)
	}
	if got, _, _ := r.decide(at(repeat("b", 5) + repeat(".", 70))); got != "" {
		t.Errorf("stopped %q less than the settle period after the trigger", got)
	}
	if got, _, _ := r.decide(at(repeat("b", 5) + repeat(".", 80))); got != StopHealthy {
		t.Errorf("trigger plus settle passed, users healthy: %q", got)
	}
}

func TestEarlyStopKeepsBadSecondsComparable(t *testing.T) {
	// A run stuck at 100% bad stopped at 70 s counts the same bad seconds as
	// the same run over the full window.
	rec := Record{BadAdded: 76}
	rec.Window.BadSeconds = 60 + 10 // 10 good, then 60 bad; 4 s lag still in the window
	rec.Tail.BadSeconds = 3
	if got := rec.BadSeconds(); got != 70+76+3 {
		t.Fatalf("BadSeconds = %d", got)
	}
}

func TestTailAndScreen(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b := seconds(t0, repeat("b", 5)+repeat(".", 20))
	if !tailDone(b, t0, t0.Add(25*time.Second+lag), 20*time.Second) {
		t.Error("tail should end after 20 clean seconds")
	}
	if tailDone(b, t0, t0.Add(24*time.Second+lag), 20*time.Second) {
		t.Error("tail ended with a bad second in the clean period")
	}
	if !screenDone(seconds(t0, "..b.bb"), t0, t0.Add(6*time.Second+lag)) || screenDone(seconds(t0, "..b.b."), t0, t0.Add(6*time.Second+lag)) {
		t.Error("screening stops at the third bad second")
	}
}

// stubSettler is a fault with only a settle (the entry's `settle`).
type stubSettler struct {
	fault.Fault
	settle time.Duration
}

func (s stubSettler) Settle() time.Duration { return s.settle }

// An entry's settle lengthens the early stop's clean period; a shorter one,
// or a fault without one, leaves the run's own.
func TestEarlyStopTakesTheLongerSettle(t *testing.T) {
	r := DefaultEarlyStop
	cases := []struct {
		name string
		f    fault.Fault
		want time.Duration
	}{
		{"none", nil, r.Settle},
		{"longer", stubSettler{settle: 3 * time.Minute}, 3 * time.Minute},
		{"shorter", stubSettler{settle: 5 * time.Second}, r.Settle},
	}
	for _, c := range cases {
		if got := r.forFault(c.f).Settle; got != c.want {
			t.Errorf("%s: settle %v, want %v", c.name, got, c.want)
		}
	}
	if got := r.forFault(stubSettler{settle: 3 * time.Minute}).Scaled(2).Settle; got != 6*time.Minute {
		t.Errorf("the entry's settle scales with a slow host: %v", got)
	}
}

// The early stop and the grade use one recovery rule on the same seconds: a
// window that ends healthy is graded recovered, with the bad and open seconds
// the grade will see (the social case: a second turned bad at the window's
// end, past the decision's lag, and readbacks that looked stale live became
// failed requests once the verify found their writes kept).
func TestEarlyStopAgreesWithTheGrade(t *testing.T) {
	r := DefaultEarlyStop
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clean := 20 * time.Second
	at := func(b []checker.Bucket) window {
		return window{buckets: b, inject: t0, now: t0.Add(time.Duration(len(b))*time.Second + lag), full: 600 * time.Second,
			actionsOK: true, causeGone: true, clean: clean}
	}
	healthy := seconds(t0, repeat("b", 30)+repeat(".", 40))
	got, end, _ := r.decide(at(healthy))
	if got != StopHealthy {
		t.Fatalf("decide: %q", got)
	}
	if !usersRecovered(healthy, end, clean) {
		t.Fatal("stopped healthy but the grade says not recovered")
	}
	// A bad second after the last one the decision saw is outside the window.
	late := append(append([]checker.Bucket(nil), healthy...), seconds(t0.Add(70*time.Second), "b")...)
	if !usersRecovered(late, end, clean) {
		t.Fatal("a second the decision never saw is graded inside the window")
	}
	// Open readback verdicts keep the window open; once they are settled as
	// stale (the write was lost) the stop goes ahead.
	open := seconds(t0, repeat("b", 30)+repeat(".", 40))
	open[60].Stale, open[60].Unsettled = 1, 1
	w := at(open)
	if got, _, _ := r.decide(w); got != "" {
		t.Fatalf("stopped %q with an open readback verdict in the clean period", got)
	}
	if !r.needsSettle(w) {
		t.Fatal("needsSettle should ask to re-read the open writes")
	}
	if usersRecovered(open, t0.Add(70*time.Second), clean) {
		t.Fatal("the grade counts an open verdict as good")
	}
	// The grade's clean stretch is the floor of the stop's settle period.
	long := at(seconds(t0, repeat("b", 30)+repeat(".", 25)))
	long.clean = 30 * time.Second
	if got, _, _ := r.decide(long); got != "" {
		t.Fatalf("stopped %q after 25 clean s with a 30 s clean tail", got)
	}
}
