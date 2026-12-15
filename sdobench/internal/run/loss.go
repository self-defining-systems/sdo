package run

import (
	"math"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// DataLoss is what a run did to the data users wrote: writes the app
// acknowledged that the end-of-run re-read found missing or changed. It is
// counted once, apart from bad seconds: a readback of a write lost earlier is
// evidence of past harm, not of the app's health when the readback ran, so
// bad seconds count a lost write in the second it was acknowledged
// (checker.Bucket.Lost) and never again.
type DataLoss struct {
	// Measured is false for records from before MeasureVersion 7: the counts
	// then come from the verify totals and the timing fields are unknown.
	Measured bool `json:"measured"`
	// Writes acknowledged from inject to the end of the tail (the durability
	// probe left out), and how many of them were lost.
	Writes int `json:"writes"`
	Lost   int `json:"lost"`
	// Before: writes acknowledged before inject (pre-existing data) that were lost.
	Before int `json:"before"`
	// Probe: lost writes acknowledged from the start of the durability probe
	// to the undo of the fault. sdobench restarted and re-applied the app then
	// (which puts a per-artifact fault back), so they are reported but not
	// compared with noop runs (which have no probe).
	Probe int `json:"probe,omitempty"`
	// Added: after an "unrecovered" early stop, the writes the run would have
	// lost in the rest of the full window at its loss rate in the stuck period.
	Added int `json:"added,omitempty"`
	// AfterAction: lost writes acknowledged after the operator's last action
	// (for a run without actions, after inject), in the window and the tail.
	AfterAction int `json:"after_last_action"`
	// InTail: lost writes acknowledged after the fault was undone.
	InTail int `json:"in_tail"`
	// LastLost: seconds from inject to the last lost write acknowledged in the
	// window or the tail; -1 when none was lost.
	LastLost float64 `json:"last_lost"`
	// AtWindowEnd: writes were still being lost in the last CleanTail of the
	// window (or the window ended "unrecovered" while losing them).
	AtWindowEnd bool `json:"lost_at_window_end"`
}

// Total is the data loss compared with noop runs: lost writes of the window
// and the tail, the counted rest of an unrecovered window, and lost
// pre-existing writes.
func (d DataLoss) Total() int { return d.Lost + d.Added + d.Before }

// LossOf returns the run's data loss. Old records (no DataLoss) are estimated
// from the verify totals: every missing or wrong write counts, and after an
// "unrecovered" stop the rest of the window is added at the window's rate.
func LossOf(r Record) DataLoss {
	if r.Loss.Measured {
		return r.Loss
	}
	d := DataLoss{Lost: r.Verify.Missing + r.Verify.Wrong, Writes: r.Verify.Checked, LastLost: -1}
	if r.Stop == StopUnrecovered && r.WindowSeconds > 0 && r.FullWindow > r.WindowSeconds {
		d.Added = int(math.Round(float64(d.Lost) * (r.FullWindow - r.WindowSeconds) / r.WindowSeconds))
		d.AtWindowEnd = d.Lost > 0
	}
	return d
}

// lossSpan are the times measureLoss needs from the run.
type lossSpan struct {
	inject, windowEnd, fullEnd time.Time
	probeFrom, probeTo         time.Time     // zero when no durability probe ran
	undo                       time.Time     // when the fault was undone (tail start)
	lastAction                 time.Time     // zero: no action
	clean, stuck               time.Duration // the clean tail and the early stop's stuck period
	unrecovered                bool
}

// measureLoss computes DataLoss from the writes and their verify outcomes.
func measureLoss(writes []checker.Write, s lossSpan) DataLoss {
	d := DataLoss{Measured: true, LastLost: -1}
	inProbe := func(t time.Time) bool {
		return !s.probeFrom.IsZero() && !t.Before(s.probeFrom) && t.Before(s.probeTo)
	}
	after := s.inject
	if !s.lastAction.IsZero() {
		after = s.lastAction
	}
	stuckFrom := s.windowEnd.Add(-s.stuck)
	var stuckLost int
	for _, w := range writes {
		at := w.ConfirmedAt
		switch {
		case at.Before(s.inject):
			if w.Lost() {
				d.Before++
			}
			continue
		case inProbe(at):
			if w.Lost() {
				d.Probe++
			}
			continue
		}
		d.Writes++
		if !w.Lost() {
			continue
		}
		d.Lost++
		d.LastLost = max(d.LastLost, at.Sub(s.inject).Seconds())
		if at.After(after) {
			d.AfterAction++
		}
		if !s.undo.IsZero() && !at.Before(s.undo) {
			d.InTail++
		}
		if at.Before(s.windowEnd) && !at.Before(s.windowEnd.Add(-s.clean)) {
			d.AtWindowEnd = true
		}
		if at.Before(s.windowEnd) && !at.Before(stuckFrom) {
			stuckLost++
		}
	}
	if s.unrecovered && s.stuck > 0 && s.fullEnd.After(s.windowEnd) {
		stuck := s.windowEnd.Sub(stuckFrom).Seconds()
		rest := s.fullEnd.Sub(s.windowEnd).Seconds()
		d.Added = int(math.Round(float64(stuckLost) / stuck * rest))
		d.AtWindowEnd = d.AtWindowEnd || stuckLost > 0
	}
	return d
}
