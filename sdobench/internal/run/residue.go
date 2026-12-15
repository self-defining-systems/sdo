package run

import (
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// residueClean is the clean stretch after which users count as recovered
// from the undo (the same 10 s fault admit waits for).
const residueClean = 10 * time.Second

// tailResidue counts the bad seconds in [from, to) after the first stretch of
// residueClean seconds without a bad one: users had recovered from the undo
// and went bad again. That is an effect the undo did not remove (state it
// does not cover, readbacks of what was written while the fault was live),
// not slow recovery; it is 0 when users never recovered in the span.
func tailResidue(buckets []checker.Bucket, from, to time.Time) int {
	from = from.Truncate(time.Second)
	clean, recovered, bad := 0, false, 0
	for _, b := range buckets {
		if b.Start.Before(from) || !b.Start.Before(to) {
			continue
		}
		switch {
		case recovered && b.Bad():
			bad++
		case b.Bad():
			clean = 0
		default:
			clean++
			recovered = recovered || time.Duration(clean)*time.Second >= residueClean
		}
	}
	return bad
}
