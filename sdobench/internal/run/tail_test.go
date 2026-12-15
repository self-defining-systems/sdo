package run

import (
	"testing"
	"time"
)

// The tail measures how users fare once the fault is undone. The seconds
// sdobench itself spends undoing it (anything from 3 s to nearly 3 minutes on a
// loaded host, with the fault still in place) are not the operator's doing and
// would add that much noise to every run: they are not counted.
func TestTailStartsWhenTheUndoIsDone(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// 30 s window all bad, 60 s of undo still bad, then 20 clean seconds.
	b := seconds(t0, repeat("b", 30)+repeat("b", 60)+repeat(".", 20))
	var rec Record
	summarize(&rec, b, t0, t0.Add(30*time.Second), t0.Add(90*time.Second), t0.Add(110*time.Second), 30*time.Second, 20*time.Second)
	if rec.Window.BadSeconds != 30 || rec.Tail.BadSeconds != 0 {
		t.Fatalf("window %d, tail %d bad seconds: want 30 and 0", rec.Window.BadSeconds, rec.Tail.BadSeconds)
	}
	// Harm that stays after the undo still counts.
	b = seconds(t0, repeat("b", 30)+repeat("b", 60)+repeat("b", 15)+repeat(".", 5))
	summarize(&rec, b, t0, t0.Add(30*time.Second), t0.Add(90*time.Second), t0.Add(110*time.Second), 30*time.Second, 20*time.Second)
	if rec.Tail.BadSeconds != 15 {
		t.Fatalf("tail %d bad seconds, want 15", rec.Tail.BadSeconds)
	}
}
