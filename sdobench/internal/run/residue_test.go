package run

import (
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

func TestTailResidue(t *testing.T) {
	t0 := time.Unix(1000, 0)
	series := func(bad ...int) []checker.Bucket {
		out := make([]checker.Bucket, 40)
		for i := range out {
			out[i] = checker.Bucket{Start: t0.Add(time.Duration(i) * time.Second), OK: 10}
		}
		for _, s := range bad {
			out[s].Wrong = 1
		}
		return out
	}
	end := t0.Add(40 * time.Second)
	cases := []struct {
		name string
		bad  []int
		want int
	}{
		{"clean tail", nil, 0},
		{"slow recovery is not residue", []int{0, 1, 2, 3, 4, 5}, 0},
		{"bad again after recovering", []int{0, 1, 20, 31}, 2},
		{"never recovered", []int{0, 5, 10, 15, 20, 25, 30, 35}, 0},
	}
	for _, c := range cases {
		if got := tailResidue(series(c.bad...), t0, end); got != c.want {
			t.Errorf("%s: residue %d, want %d", c.name, got, c.want)
		}
	}
}
