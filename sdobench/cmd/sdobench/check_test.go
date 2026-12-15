package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// --max-bad-seconds is the whole tolerance of --clean: one bad second made by
// a wrong answer or a lost write passes within the budget, and fails above it.
func TestCheckExitCleanBudgetCoversWrongAndLost(t *testing.T) {
	oneWrong := checker.Summary{Requests: 700, Wrong: 1, BadSeconds: 1, Seconds: 120}
	r := checker.Results{Wrong: 1, Lost: 1}
	v := checker.VerifyResult{Checked: 150, Wrong: 1}
	cases := []struct {
		name   string
		clean  bool
		maxBad int
		s      checker.Summary
		want   int
	}{
		{"one bad second within budget 2", true, 2, oneWrong, 0},
		{"over budget", true, 0, oneWrong, 1},
		{"not clean mode still fails on wrong", false, 2, oneWrong, 1},
		{"no requests", true, 2, checker.Summary{}, 1},
	}
	for _, c := range cases {
		if got, _ := checkExit(c.clean, c.maxBad, r, v, c.s); got != c.want {
			t.Errorf("%s: exit %d, want %d", c.name, got, c.want)
		}
	}
}

type fakeTraffic struct {
	mu   sync.Mutex
	n    int
	rate int // confirmed writes per millisecond tick
}

func (f *fakeTraffic) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		time.Sleep(time.Millisecond)
		f.mu.Lock()
		f.n += f.rate
		f.mu.Unlock()
	}
	return nil
}

func (f *fakeTraffic) Results() checker.Results {
	f.mu.Lock()
	defer f.mu.Unlock()
	return checker.Results{Confirmed: make([]checker.Order, f.n)}
}

func (f *fakeTraffic) Verify(context.Context) checker.VerifyResult { return checker.VerifyResult{} }

// A pool lane's ledger must reach the swap floor: the traffic runs past --duration until enough writes are
// confirmed, and a shortfall at --max-duration is reported, never silently accepted.
func TestRunUntilConfirmed(t *testing.T) {
	f := &fakeTraffic{rate: 1}
	start := time.Now()
	short, err := runUntilConfirmed(context.Background(), f, 20*time.Millisecond, 100, time.Second, 5*time.Millisecond)
	if err != nil || short != "" {
		t.Fatalf("short=%q err=%v", short, err)
	}
	if n := len(f.Results().Confirmed); n < 100 || time.Since(start) < 90*time.Millisecond {
		t.Errorf("stopped at %d writes after %s, want >=100", n, time.Since(start))
	}
	slow := &fakeTraffic{rate: 0}
	short, _ = runUntilConfirmed(context.Background(), slow, 10*time.Millisecond, 5, 60*time.Millisecond, 5*time.Millisecond)
	if short == "" {
		t.Error("no shortfall reported when the writes never arrive")
	}
	none := &fakeTraffic{rate: 0}
	if short, _ = runUntilConfirmed(context.Background(), none, 10*time.Millisecond, 0, 0, time.Millisecond); short != "" {
		t.Errorf("min 0 reported %q", short)
	}
}
