package run

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// stepClock is a simulated waitClock: sleeping moves its time forward.
type stepClock struct{ t time.Time }

func (c *stepClock) clock() waitClock {
	return waitClock{
		now: func() time.Time { return c.t },
		sleep: func(ctx context.Context, d time.Duration) bool {
			if ctx.Err() != nil {
				return false
			}
			c.t = c.t.Add(d)
			return true
		},
	}
}

// lateHarm is traffic on an app whose users go bad a fixed lag after each
// inject and stay bad until the same lag after the undo (a cached lookup
// that expires late, on a slow lane). Like the checker, it reports a second
// only a few seconds after it ended (its slowest requests time out).
type lateHarm struct {
	clk   *stepClock
	start time.Time
	lag   time.Duration
	bad   [][2]time.Time // inject, undo (zero: still injected)
}

const reportDelay = 3 * time.Second

func (*lateHarm) Run(context.Context) error                   { return nil }
func (*lateHarm) Verify(context.Context) checker.VerifyResult { return checker.VerifyResult{} }

func (h *lateHarm) Results() checker.Results {
	var r checker.Results
	for t := h.start; t.Add(time.Second+reportDelay).Compare(h.clk.t) <= 0; t = t.Add(time.Second) {
		b := checker.Bucket{Start: t, OK: 100}
		for _, s := range h.bad {
			if !t.Before(s[0].Add(h.lag)) && (s[1].IsZero() || t.Before(s[1].Add(h.lag))) {
				b.OK, b.Failed = 80, 20
			}
		}
		r.Buckets = append(r.Buckets, b)
	}
	return r
}

// measuredNoop runs the steps between a fresh deploy and the measured inject
// (the warm-up run, then `between`, then the baseline check), injects the
// fault, lets a noop operator change nothing for the window and grades the
// hurts fact. warmedAt is how long after the warm-up's undo warmRun returned.
func measuredNoop(t *testing.T, lag, between time.Duration) (h HurtsCheck, warmedAt time.Duration) {
	t.Helper()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := &stepClock{t: start.Add(time.Minute)}
	app := &lateHarm{clk: clk, start: start, lag: lag}
	ctx, quiet := context.Background(), func(string, ...any) {}
	cfg := Config{Fault: "late-fault", WarmRun: 30 * time.Second}
	inject := func() error { app.bad = append(app.bad, [2]time.Time{clk.t}); return nil }
	undo := func() error { app.bad[len(app.bad)-1][1] = clk.t; return nil }
	if err := warmRun(ctx, cfg, inject, app, undo, 1, clk.clock(), quiet); err != nil {
		t.Fatal(err)
	}
	warmedAt = clk.t.Sub(app.bad[0][1])
	clk.t = clk.t.Add(between)
	if err := awaitCleanBaseline(ctx, app, clk.clock(), 2*time.Minute, quiet); err != nil {
		t.Fatal(err)
	}
	injectAt := clk.t
	_ = inject()
	clk.t = clk.t.Add(120 * time.Second)
	return judgeHurts(hurtsWindow{Buckets: app.Results().Buckets, InjectAt: injectAt, WindowEnd: clk.t}), warmedAt
}

// The baseline the hurts fact compares against measures the healthy app,
// never what the harness's own steps left behind. A fault whose harm lands
// 41 s after its inject, warmed for 30 s, hurts users after the undo; an
// inject right after a 10 s clean stretch read those bad seconds as the
// app's noise (3 of 10), demanded 108 bad seconds of 120 and graded the
// fault's 106 as no harm.
func TestWarmUpResidueStaysOutOfTheBaseline(t *testing.T) {
	for _, c := range []struct {
		name         string
		lag, between time.Duration
	}{
		{"harm after the undo", 41 * time.Second, 0},
		// Harm later than the warm-up's clean stretch lands before the
		// inject: the baseline check waits it out.
		{"harm after the clean stretch", 70 * time.Second, 10 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _ := measuredNoop(t, c.lag, c.between)
			if h.BaselineBad != 0 || h.Status != FactOK {
				t.Fatalf("the baseline had %d bad seconds from the warm-up run; %d of the window's seconds were bad, graded %s",
					h.BaselineBad, h.WindowBad, h.Status)
			}
		})
	}
}

// The warm-up run itself outlasts harm that shows after its undo: it is done
// only once users were clean for as long as it ran after that harm.
func TestWarmRunWaitsOutHarmAfterTheUndo(t *testing.T) {
	const lag = 41 * time.Second // harm from 11 s to 41 s after the undo
	_, warmedAt := measuredNoop(t, lag, 0)
	if min := lag + 30*time.Second + reportDelay; warmedAt < min {
		t.Fatalf("warmRun returned %s after the undo; the harm ended %s after it and needs 30 s clean (seen %s late)", warmedAt, lag, reportDelay)
	}
}

// An app that never shows a clean baseline is not injected: the run is not
// ready, never a fault that did no harm.
func TestNoCleanBaselineIsNotReady(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := &stepClock{t: start.Add(time.Minute)}
	app := &lateHarm{clk: clk, start: start, bad: [][2]time.Time{{start}}}
	err := awaitCleanBaseline(context.Background(), app, clk.clock(), 2*time.Minute, func(string, ...any) {})
	if err == nil || !strings.Contains(err.Error(), "never clean") || clk.t.Sub(start) < 3*time.Minute {
		t.Fatalf("awaitCleanBaseline = %v after %s", err, clk.t.Sub(start))
	}
}
