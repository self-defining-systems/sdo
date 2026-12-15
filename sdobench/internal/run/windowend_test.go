package run

import (
	"testing"
	"time"
)

// A staggered composite's later members have not arrived while users are clean
// and the operator idle: neither stop may count that stretch.
func TestStopsWaitForTheLastDelayedTrigger(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f := pulsed{delay: 3 * time.Minute}
	var ch *churnRun
	if got := notBefore(f, ch, t0, 10*time.Minute); got < 3*time.Minute {
		t.Fatalf("notBefore = %v, want at least the delay", got)
	}
}

func TestWindowEndNeedsBusyThenIdleAndHealthyUsers(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	confirm := 30 * time.Second
	// 40 bad seconds (the fault), then clean.
	pattern := repeat("b", 40) + repeat(".", 80)
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec)*time.Second + lag) }
	buckets := seconds(t0, pattern)

	var st windowEndState
	// Idle from the start (the operator has not noticed the fault yet): never ends, however long users are clean.
	st.observe(false, at(0))
	if st.done(buckets, t0, at(110), confirm, 0) {
		t.Fatal("ended although the operator was never busy")
	}
	// Busy at 20 s, idle again from 50 s.
	st.observe(true, at(20))
	st.observe(false, at(50))
	if st.done(buckets, t0, at(70), confirm, 0) {
		t.Fatal("ended before the idle confirmation period")
	}
	if !st.done(buckets, t0, at(85), confirm, 0) {
		t.Fatal("did not end after busy, idle 35 s and 45 clean seconds")
	}
	// Churn that has not settled holds the window.
	if st.done(buckets, t0, at(85), confirm, 90*time.Second) {
		t.Fatal("ended before churn settled")
	}
	// Busy again restarts the confirmation.
	st.observe(true, at(86))
	if st.done(buckets, t0, at(100), confirm, 0) {
		t.Fatal("ended while the operator was busy")
	}
	// Idle but users still hurt: no end.
	var hurt windowEndState
	hurt.observe(true, at(5))
	hurt.observe(false, at(20))
	if hurt.done(seconds(t0, repeat("b", 120)), t0, at(60), confirm, 0) {
		t.Fatal("ended with users hurt")
	}
}
