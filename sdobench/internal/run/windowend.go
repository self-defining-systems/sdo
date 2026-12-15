package run

import (
	"context"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// StopOperator is Record.Stop when an operator-signalled window ended: the operator was busy after the inject
// (it saw the fault) and then idle, with users healthy, for the confirmation period.
const StopOperator = "operator"

// WindowEnd ends the window once the operator has finished its work on the fault, instead of at the full window.
// Cmd is the ready command (exit 0 = idle); the window ends when the operator was busy at some poll after the inject
// and has been idle at every poll for Confirm, and users had no bad second for that long. The full window stays the
// cap and the yardstick: the run is graded as if the rest of it was clean, as for a healthy early stop.
type WindowEnd struct {
	Cmd     string
	Confirm time.Duration
	// Poll is the time between runs of Cmd (default 10s).
	Poll time.Duration
}

// windowEndState tracks the polls of a WindowEnd.
type windowEndState struct {
	sawBusy   bool
	idleSince time.Time // zero: busy at the last poll
}

// observe records one poll (busy: Cmd failed) taken at now.
func (s *windowEndState) observe(busy bool, now time.Time) {
	if busy {
		s.sawBusy, s.idleSince = true, time.Time{}
		return
	}
	if s.idleSince.IsZero() {
		s.idleSince = now
	}
}

// notBefore is how long after inject the run is still changing on its own: the
// fault's last delayed trigger (a staggered member's arrival) and churn. No
// early end of a window, however decided, counts a clean stretch before it.
func notBefore(f fault.Fault, ch *churnRun, inject time.Time, full time.Duration) time.Duration {
	return max(stopTrigger(f), ch.settled(inject, full))
}

// done reports whether the window may end at now: the operator was busy after the inject, has been idle for confirm,
// and users were healthy (requests, no bad second) for that long. settled is the time after inject before which the run
// may still change on its own (notBefore).
func (s *windowEndState) done(buckets []checker.Bucket, inject, now time.Time, confirm, settled time.Duration) bool {
	if !s.sawBusy || s.idleSince.IsZero() || now.Sub(s.idleSince) < confirm || now.Sub(inject) < settled+confirm {
		return false
	}
	seen := now.Add(-lag)
	last := checker.Impact(buckets, seen.Add(-confirm), seen)
	return float64(last.Seconds) >= 0.8*confirm.Seconds() && last.Requests > 0 && last.BadSeconds == 0
}

// watchOperatorDone polls cfg.WindowEnd.Cmd until the window may end ("" when ctx ends first).
func watchOperatorDone(ctx context.Context, cfg Config, f fault.Fault, chk traffic, injectAt time.Time, ch *churnRun) (string, time.Time) {
	we := cfg.WindowEnd
	poll := we.Poll
	if poll <= 0 {
		poll = 10 * time.Second
	}
	var st windowEndState
	for sleep(ctx, poll) {
		now := time.Now()
		st.observe(runReadyCmd(ctx, cfg.Env, we.Cmd) != "", now)
		if fault.AllStarted(f, cfg.Env) && st.done(chk.Results().Buckets, injectAt, now, we.Confirm, notBefore(f, ch, injectAt, cfg.Window)) {
			return StopOperator, now
		}
	}
	return "", time.Time{}
}
