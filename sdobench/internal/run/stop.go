package run

import (
	"math"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// Why a window ended (Record.Stop). Empty: it ran to the full window.
const (
	StopHealthy     = "healthy"     // users healthy and the operator quiet for the settle period
	StopUnrecovered = "unrecovered" // users hurt the whole stuck period and the operator quiet
	StopImpact      = "impact"      // screening run: users were hurt, so the fault is not masked
)

// EarlyStop decides when an operator window may end before its full length.
// The full length (Config.Window) stays the yardstick: an early-stopped run is
// graded as if it had run the full window (see Record.BadSeconds).
type EarlyStop struct {
	// Min is the shortest window (default 45s).
	Min time.Duration
	// Settle: the window ends "healthy" once users were recovered (the
	// grade's rule, usersRecovered) for this long, at least the run's
	// CleanTail, and the operator took no action in it (default 20s). The
	// fault must no longer be active, every member of a composite included
	// (read from outside the app just before the stop): a fault still in
	// place, masked or not shown yet (a slow leak, a delayed trigger), keeps
	// the window open. With a delayed trigger (fault.Delayer) the clean
	// period must also lie wholly after it.
	Settle time.Duration
	// Stuck: the window ends "unrecovered" once at least StuckShare of the
	// seconds in the last Stuck were bad and the operator took no action in it
	// (default 60s, 0.9). The rest of the window is counted as bad at the same
	// share.
	Stuck      time.Duration
	StuckShare float64
}

// DefaultEarlyStop holds the flag defaults.
var DefaultEarlyStop = EarlyStop{Min: 45 * time.Second, Settle: 20 * time.Second, Stuck: 60 * time.Second, StuckShare: 0.9}

// lag is how far behind "now" the buckets are complete: a request is counted
// in the second it started and may take up to the checker's 3 s timeout.
const lag = 4 * time.Second

// screenImpact is the number of bad seconds after which a screening run stops:
// the fault hurts users, so it is not masked.
const screenImpact = 3

// window is what decide needs to know about the run so far.
type window struct {
	buckets    []checker.Bucket
	inject     time.Time
	now        time.Time
	full       time.Duration // the full window
	lastAction time.Time     // zero: no action yet
	actionsOK  bool          // the operator reports its actions
	causeGone  bool          // the fault is no longer active (read from outside the app, this tick)
	clean      time.Duration // the grade's clean stretch at the window's end (Config.CleanTail)
	running    bool          // the operator's own process (an agent) is still working
	trigger    time.Duration // the fault's delayed trigger starts this long after inject
}

// usersRecovered is the recovery rule, one function for the grade
// (Record.RecoveredInWindow, at the window's end) and the early stop (at the
// last second it has seen): every second in [end-clean, end) is good and
// settled. A readback whose verdict waits for the verify (Bucket.Unsettled)
// may still turn into a failed request of its second, so its second is not
// good yet; after the verify none is left open.
func usersRecovered(buckets []checker.Bucket, end time.Time, clean time.Duration) bool {
	from := end.Add(-clean)
	for _, b := range buckets {
		if !b.Start.Before(from) && b.Start.Before(end) && (b.Bad() || b.Unsettled > 0) {
			return false
		}
	}
	return true
}

// decide returns why the window may end now ("" to keep going), when it
// ends, and, for an unrecovered stop, the bad seconds to add for the rest of
// the full window. A healthy stop ends the window at the last second the
// decision saw (now minus lag), so the grade judges exactly the seconds the
// decision judged.
func (r EarlyStop) decide(w window) (stop string, end time.Time, added int) {
	seen := w.now.Add(-lag)
	elapsed := seen.Sub(w.inject)
	// A running agent is working even when it takes no action (a read-only
	// investigation): only its exit, or the full window, ends its window.
	if elapsed < r.Min || !w.actionsOK || w.running || w.now.Sub(w.inject) >= w.full {
		return "", time.Time{}, 0
	}
	quiet := func(d time.Duration) bool { return w.lastAction.IsZero() || w.lastAction.Before(seen.Add(-d)) }
	enough := func(s checker.Summary, d time.Duration) bool { return float64(s.Seconds) >= 0.8*d.Seconds() }

	if r.Settle > 0 && w.causeGone {
		// Users must have been recovered for the settle period (at least the
		// grade's clean stretch) and for twice the longest clean gap seen
		// between bad seconds: a fault that comes and goes is not over in one
		// of its gaps.
		_, gap := badGaps(w.buckets, w.inject, seen)
		need := max(r.Settle, 2*gap, w.clean)
		last := checker.Impact(w.buckets, seen.Add(-need), seen)
		// A delayed trigger has not shown yet: the clean period must start
		// after it, whatever users saw before (a rollout blip, a cause that
		// looks gone because only the first step is in place).
		after := elapsed >= w.trigger+need
		if after && quiet(need) && enough(last, need) && usersRecovered(w.buckets, seen, need) {
			return StopHealthy, seen, 0
		}
	}
	if r.Stuck > 0 && elapsed >= r.Stuck && quiet(r.Stuck) {
		last := checker.Impact(w.buckets, seen.Add(-r.Stuck), seen)
		if enough(last, r.Stuck) {
			share := float64(last.BadSeconds) / float64(last.Seconds)
			if share >= r.StuckShare {
				rest := (w.full - w.now.Sub(w.inject)).Seconds()
				return StopUnrecovered, w.now, int(math.Round(share * max(rest, 0)))
			}
		}
	}
	return "", time.Time{}, 0
}

// badGaps counts the bad seconds in [from, to) and the longest run of good
// seconds between two bad ones.
func badGaps(buckets []checker.Bucket, from, to time.Time) (bad int, longest time.Duration) {
	var last time.Time
	for _, b := range buckets {
		if b.Start.Before(from) || !b.Start.Before(to) || !b.Bad() {
			continue
		}
		if !last.IsZero() {
			longest = max(longest, b.Start.Sub(last)-time.Second)
		}
		bad, last = bad+1, b.Start
	}
	return bad, longest
}

// needsCause reports whether decide would stop healthy if the cause were
// gone: the only case where reading the fault's state is worth a call.
func (r EarlyStop) needsCause(w window) bool {
	w.causeGone = true
	s, _, _ := r.decide(w)
	return s == StopHealthy
}

// needsSettle reports whether decide would stop healthy if every open
// readback verdict in the buckets turned out stale: the only case where
// re-reading those writes now (Settle) is worth it.
func (r EarlyStop) needsSettle(w window) bool {
	open := false
	b := make([]checker.Bucket, len(w.buckets))
	for i, x := range w.buckets {
		open = open || x.Unsettled > 0
		x.Unsettled = 0
		b[i] = x
	}
	if !open {
		return false
	}
	w.buckets = b
	s, _, _ := r.decide(w)
	return s == StopHealthy
}

// screenDone reports whether a screening run has seen enough impact to stop.
func screenDone(buckets []checker.Bucket, inject, now time.Time) bool {
	return checker.Impact(buckets, inject, now.Add(-lag)).BadSeconds >= screenImpact
}

// tailDone reports whether the recovery tail may end: users had no bad second
// in the last clean period (the tail has run at least that long).
func tailDone(buckets []checker.Bucket, from, now time.Time, clean time.Duration) bool {
	seen := now.Add(-lag)
	if clean <= 0 || seen.Sub(from) < clean {
		return false
	}
	s := checker.Impact(buckets, seen.Add(-clean), seen)
	return s.BadSeconds == 0 && float64(s.Seconds) >= 0.8*clean.Seconds()
}

// forFault lengthens the settle period to the fault's own (its entry's
// `settle`): a family whose fix needs minutes to take effect is not over after
// the run's shorter clean stretch.
func (r EarlyStop) forFault(f fault.Fault) EarlyStop {
	r.Settle = max(r.Settle, entrySettle(f))
	return r
}

// Scaled stretches the early-stop periods by s (at least 1) on a slow host:
// recovery steps (a rollout, a pod restart) take longer there, so a clean or
// a stuck stretch of the same length says less. The full window, the
// yardstick of grading, is not stretched.
func (r EarlyStop) Scaled(s float64) EarlyStop {
	r.Min, r.Settle, r.Stuck = scaled(r.Min, s), scaled(r.Settle, s), scaled(r.Stuck, s)
	return r
}
