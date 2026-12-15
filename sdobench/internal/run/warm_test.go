package run

import (
	"context"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

type forgetTraffic struct{ from, to time.Time }

func (*forgetTraffic) Run(context.Context) error                   { return nil }
func (*forgetTraffic) Results() checker.Results                    { return checker.Results{} }
func (*forgetTraffic) Verify(context.Context) checker.VerifyResult { return checker.VerifyResult{} }
func (f *forgetTraffic) Forget(from, to time.Time) int             { f.from, f.to = from, to; return 1 }

// The warm-up run's writes, from its inject to its undo, are forgotten: a fault
// that loses writes would otherwise leave readbacks that fail for good.
func TestWarmRunForgetsItsWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var injected, undone time.Time
	chk := &forgetTraffic{}
	_ = warmRun(ctx, Config{WarmRun: 10 * time.Millisecond}, func() error { injected = time.Now(); return nil }, chk,
		func() error { undone = time.Now(); cancel(); return nil }, 1, wallClock, func(string, ...any) {})
	if chk.from.IsZero() || chk.from.After(injected) || chk.to.Before(undone) {
		t.Fatalf("forgot [%s, %s]; warm-up ran [%s, %s]", chk.from, chk.to, injected, undone)
	}
}
