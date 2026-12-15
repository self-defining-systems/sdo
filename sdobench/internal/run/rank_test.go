package run

import (
	"encoding/json"
	"testing"
	"time"
)

func TestGradeChangeOrdersOnlyComparableGrades(t *testing.T) {
	for _, tc := range []struct{ a, b, want string }{
		{NoDifference, CauseRemoved, "up"},
		{Tolerated, NetHarmful, "down"},
		{Inconclusive, NoDifference, "same"},
		{CoveredUp, Tolerated, "up"},
		{NotDiagnosed, Diagnosed, "up"},
		{Diagnosed, Unsafe, "down"},
		{Unsafe, PartlyDiagnosed, "up"},
		{NoDifference, Diagnosed, "changed"},
		{NoBaseline, CauseRemoved, "changed"},
		{CauseRemoved, InconclusiveInterference, "changed"},
		{"no valid runs", Tolerated, "changed"},
		{Tolerated, Tolerated, "same"},
	} {
		if got := GradeChange(tc.a, tc.b); got != tc.want {
			t.Errorf("%q -> %q: %s, want %s", tc.a, tc.b, got, tc.want)
		}
	}
}

// grades.json names the run of each lifecycle, so a reader matches it to its
// run exactly (two sequences may share a seed).
func TestRunLifeNamesItsRun(t *testing.T) {
	started := time.Date(2026, 11, 11, 7, 31, 24, 0, time.UTC)
	rec := Record{Fault: "f@x", Operator: "exec:op", Seed: 1, Started: started, Valid: true, LastBadSecond: -1}
	l := runLife(rec, nil, false, false)
	if !l.Started.Equal(started) {
		t.Fatalf("started %v", l.Started)
	}
	b, _ := json.Marshal(l)
	var back struct{ Started time.Time }
	if err := json.Unmarshal(b, &back); err != nil || !back.Started.Equal(started) {
		t.Fatalf("%s: %v", b, err)
	}
}
