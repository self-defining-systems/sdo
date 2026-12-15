package run

import (
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// usersLead is how much of the time before the inject the series keeps.
const usersLead = 30 * time.Second

// UserSeries is what users saw in each second of a run, from usersLead before
// the inject to the end of the tail: the checker's per-second buckets,
// recorded for display (the run timeline); no measure reads it. Index i is the
// second starting at Start + i s.
type UserSeries struct {
	Start  time.Time `json:"start"`
	Total  []int     `json:"total"`  // requests started in the second (stale readbacks left out)
	Failed []int     `json:"failed"` // failed, wrong or lost among them
	Bad    []int     `json:"bad"`    // 1 for a bad second (checker.Bucket.Bad)
	Marks  UserMarks `json:"marks"`
}

// UserMarks are the run's phase boundaries on the same clock.
type UserMarks struct {
	Inject    time.Time `json:"inject"`
	WindowEnd time.Time `json:"window_end"`
	Undo      time.Time `json:"undo"`   // the undo started
	Undone    time.Time `json:"undone"` // the undo finished: the tail starts
	TailEnd   time.Time `json:"tail_end"`
}

// userSeries cuts the buckets with from <= Start < to into a series; nil when
// none falls in the span.
func userSeries(buckets []checker.Bucket, from, to time.Time, marks UserMarks) *UserSeries {
	var u *UserSeries
	for _, b := range buckets {
		if b.Start.Before(from) || !b.Start.Before(to) {
			continue
		}
		if u == nil {
			u = &UserSeries{Start: b.Start, Marks: marks}
		}
		bad := 0
		if b.Bad() {
			bad = 1
		}
		u.Total = append(u.Total, b.Total())
		u.Failed = append(u.Failed, b.Failed+b.Wrong+b.Lost)
		u.Bad = append(u.Bad, bad)
	}
	return u
}
