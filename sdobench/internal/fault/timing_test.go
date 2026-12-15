package fault

import (
	"testing"
	"time"
)

// TimingOf finds the first inactive sample and the start of the final
// inactive stretch; repaired_at is set only for a repaired fault.
func TestTimingOf(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	ptr := func(s int) *time.Time { v := at(s); return &v }
	samples := func(states ...bool) []ActiveSample {
		out := make([]ActiveSample, len(states))
		for i, on := range states {
			out[i] = ActiveSample{At: at(10 * (i + 1)), Active: on}
		}
		return out
	}
	for _, c := range []struct {
		name          string
		s             []ActiveSample
		repaired      bool
		first, repair *time.Time
	}{
		{"never inactive", samples(true, true, true), false, nil, nil},
		{"repaired once", samples(true, false, false), true, ptr(20), ptr(20)},
		{"flapped then repaired", samples(true, false, true, false, false), true, ptr(20), ptr(40)},
		{"inactive mid-window, active at end", samples(false, true), false, ptr(10), nil},
		{"inactive at end but not a repair (pulse ended)", samples(true, false), false, ptr(20), nil},
		{"no samples", nil, false, nil, nil},
	} {
		got := TimingOf(10*time.Second, c.s, c.repaired)
		if len(c.s) == 0 {
			if got != (RepairTiming{}) {
				t.Errorf("%s: %+v, want nothing recorded", c.name, got)
			}
			continue
		}
		if got.ActiveEvery != 10 || got.ActiveSamples != len(c.s) {
			t.Errorf("%s: every %v samples %d", c.name, got.ActiveEvery, got.ActiveSamples)
		}
		if !eqTime(got.FirstInactiveAt, c.first) || !eqTime(got.RepairedAt, c.repair) {
			t.Errorf("%s: first %v repaired %v, want %v %v", c.name, got.FirstInactiveAt, got.RepairedAt, c.first, c.repair)
		}
	}
}

func eqTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
