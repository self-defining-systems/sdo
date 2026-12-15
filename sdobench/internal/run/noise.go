package run

import (
	"fmt"
	"math"
)

// Inconclusive is the grade of an operator whose result lies inside the noise
// band of a fault that varies so much by itself that even an operator with no
// bad second at all could not be told apart from noop.
const Inconclusive = "inconclusive (noisy fault)"

// Noise is how much a fault's own impact varies: the bad seconds of its valid
// noop runs (window + tail). It sets the noise band of the grading margin.
type Noise struct {
	Runs     int
	Min, Max float64
}

// NoiseOf measures the spread of the noop runs.
func NoiseOf(noop []Record) Noise {
	n := Noise{Runs: len(noop)}
	for i, r := range noop {
		b := float64(r.BadSeconds())
		if i == 0 || b < n.Min {
			n.Min = b
		}
		if i == 0 || b > n.Max {
			n.Max = b
		}
	}
	return n
}

// Spread is the range of the noop runs: max - min bad seconds. The range is
// used rather than a standard deviation because a fault's outcome is often
// two-valued (it bites in one run and not in the next: 0 or 127 bad seconds),
// and five runs are too few to estimate anything finer.
func (n Noise) Spread() float64 { return n.Max - n.Min }

// Measured reports whether there are enough noop runs to trust the spread.
func (n Noise) Measured(r Rules) bool { return r.NoiseRuns > 0 && n.Runs >= r.NoiseRuns }

// Text is the spread for the report: "0..127 (5 runs)", or "not measured (2 runs)".
func (n Noise) Text(r Rules) string {
	if !n.Measured(r) {
		return fmt.Sprintf("not measured (%d runs)", n.Runs)
	}
	return fmt.Sprintf("%.0f..%.0f (%d runs)", n.Min, n.Max, n.Runs)
}

// margin is the band around the noop mean inside which an operator is not
// graded better or worse: max(MinMargin, MarginFrac × noop mean, NoiseFactor ×
// noop spread), the last only when the spread is measured.
func (r Rules) margin(noopMean float64, n Noise) float64 {
	m := max(r.MinMargin, r.MarginFrac*noopMean)
	if n.Measured(r) {
		m = max(m, r.NoiseFactor*n.Spread())
	}
	return m
}

// lossMargin is how many more lost writes than the worst noop run still
// count as noise: lossBand of the noop maximum, widened (like the bad-seconds
// margin) to NoiseFactor × the spread of the noop runs' losses when that
// spread is measured.
func (r Rules) lossMargin(noop []Record, loss func(Record) int) int {
	hi, lo := 0, 0
	for i, n := range noop {
		l := loss(n)
		if i == 0 || l > hi {
			hi = l
		}
		if i == 0 || l < lo {
			lo = l
		}
	}
	b := lossBand(hi)
	if r.NoiseRuns > 0 && len(noop) >= r.NoiseRuns {
		b = max(b, int(math.Ceil(r.NoiseFactor*float64(hi-lo))))
	}
	return b
}

// noisy reports whether the fault varies so much by itself that an operator
// that removed every bad second would still fall inside the band: the noise
// part of the margin is wider than the fixed part and at least the noop mean.
func (r Rules) noisy(noopMean float64, n Noise) bool {
	if !n.Measured(r) {
		return false
	}
	noise := r.NoiseFactor * n.Spread()
	return noise > max(r.MinMargin, r.MarginFrac*noopMean) && noise >= noopMean
}

// differs reports whether a grade claims the operator changed the outcome.
func differs(grade string) bool {
	switch grade {
	case NoDifference, Inconclusive, InconclusiveInterference, NoBaseline, "no valid runs":
		return false
	}
	return true
}

// WithNoopRuns adds noop jobs so that every fault in jobs has at least n
// measured noop runs (seeds continue after the highest one listed). The noop
// runs are the fault's baseline; with the baseline cache they are run once per
// fault and app version and shared by every later suite, so the spread the
// grading margin needs costs nothing after the first suite.
func WithNoopRuns(jobs []Job, n int) []Job {
	type tally struct {
		first   Job
		count   int
		maxSeed int
	}
	var order []string
	by := map[string]*tally{}
	for _, j := range jobs {
		if j.Screen {
			continue
		}
		t := by[j.Fault]
		if t == nil {
			t = &tally{first: j}
			by[j.Fault] = t
			order = append(order, j.Fault)
		}
		if j.Operator == "noop" {
			t.count++
			t.maxSeed = max(t.maxSeed, j.Seed)
		}
	}
	out := jobs
	for _, f := range order {
		t := by[f]
		for seed := t.maxSeed + 1; t.count < n; seed++ {
			j := t.first
			j.Operator, j.Seed = "noop", seed
			out = append(out, j)
			t.count++
		}
	}
	return out
}
