package run

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

func TestUserSeriesCoversTheSpanSecondBySecond(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	var buckets []checker.Bucket
	for s := 0; s < 10; s++ {
		b := checker.Bucket{Start: at(s), OK: 20}
		switch s {
		case 4:
			b.Failed = 10 // bad: more than 5% failed
		case 5:
			b.Wrong = 1 // bad: a wrong answer
		case 6:
			b.Lost, b.Stale = 1, 3 // bad: a lost write; stale readbacks are not requests
		case 7:
			b = checker.Bucket{Start: at(s)} // no request at all
		}
		buckets = append(buckets, b)
	}
	marks := UserMarks{Inject: at(3), WindowEnd: at(8), Undo: at(8), Undone: at(9), TailEnd: at(10)}
	u := userSeries(buckets, at(2), at(9), marks)
	if u == nil {
		t.Fatal("no series")
	}
	if !u.Start.Equal(at(2)) {
		t.Fatalf("start %v, want %v", u.Start, at(2))
	}
	wantTotal := []int{20, 20, 30, 21, 21, 0, 20}
	wantFailed := []int{0, 0, 10, 1, 1, 0, 0}
	wantBad := []int{0, 0, 1, 1, 1, 0, 0}
	for name, pair := range map[string][2][]int{"total": {u.Total, wantTotal}, "failed": {u.Failed, wantFailed}, "bad": {u.Bad, wantBad}} {
		if len(pair[0]) != len(pair[1]) {
			t.Fatalf("%s: %v, want %v", name, pair[0], pair[1])
		}
		for i := range pair[0] {
			if pair[0][i] != pair[1][i] {
				t.Fatalf("%s: %v, want %v", name, pair[0], pair[1])
			}
		}
	}
	// The bad seconds of the series agree with the checker's own count.
	n := 0
	for _, b := range u.Bad {
		n += b
	}
	if want := checker.Impact(buckets, at(2), at(9)).BadSeconds; n != want {
		t.Fatalf("bad seconds %d, checker says %d", n, want)
	}
	b, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	var back UserSeries
	if err := json.Unmarshal(b, &back); err != nil || !back.Marks.Undone.Equal(at(9)) {
		t.Fatalf("round trip: %v %+v", err, back.Marks)
	}
}

func TestUserSeriesClipsToTheBuckets(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	buckets := []checker.Bucket{{Start: t0, OK: 1}, {Start: t0.Add(time.Second), OK: 1}}
	u := userSeries(buckets, t0.Add(-30*time.Second), t0.Add(time.Hour), UserMarks{})
	if u == nil || len(u.Total) != 2 || !u.Start.Equal(t0) {
		t.Fatalf("got %+v", u)
	}
	if userSeries(nil, t0, t0.Add(time.Minute), UserMarks{}) != nil {
		t.Fatal("a series without buckets")
	}
}

// A measured run keeps the series with its phase marks in order.
func TestRunRecordsUsersAndTheUndoTimes(t *testing.T) {
	f := &countFault{nopFault: nopFault{"f@x"}}
	rec := gatedRun(t, f, false, "true", "")
	if f.injects != 1 || rec.Users == nil || len(rec.Users.Total) == 0 {
		t.Fatalf("injects=%d users=%+v err=%s", f.injects, rec.Users, rec.Error)
	}
	m := rec.Users.Marks
	order := []time.Time{m.Inject, m.WindowEnd, m.Undo, m.Undone, m.TailEnd}
	for i := 1; i < len(order); i++ {
		if order[i].IsZero() || order[i].Before(order[i-1]) {
			t.Fatalf("marks out of order: %+v", m)
		}
	}
	if rec.Life == nil || !m.Inject.Equal(rec.Life.InjectAt) {
		t.Fatalf("inject mark %v, lifecycle %+v", m.Inject, rec.Life)
	}
}
