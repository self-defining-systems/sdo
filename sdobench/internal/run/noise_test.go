package run

import (
	"bytes"
	"strings"
	"testing"
)

// noops builds valid noop runs of fault f with the given bad seconds, seeds 1..n.
func noops(f string, bad ...int) []Record {
	var out []Record
	for i, b := range bad {
		out = append(out, rec(f, "noop", i+1, b, false))
	}
	return out
}

func TestNoiseOfNoopRuns(t *testing.T) {
	n := NoiseOf(noops("f", 120, 0, 60, 127, 3))
	if n.Runs != 5 || n.Min != 0 || n.Max != 127 || n.Spread() != 127 {
		t.Fatalf("got %+v", n)
	}
}

// A fault whose own impact varies (one noop run 0 bad seconds, the next 127)
// widens the band: a run inside the noop spread is not a difference.
func TestNoiseBandWidensTheMargin(t *testing.T) {
	base := noops("f", 0, 127, 10, 120, 0) // mean 51.4, spread 127
	c := gradeOf(t, append(base, rec("f", "x", 1, 127, false)), "x")
	if c.Grade == NetHarmful {
		t.Fatalf("a run like the worst noop run graded %q (margin %.0f)", c.Grade, c.Margin)
	}
	if c.Margin < 127 || c.Noise.Runs != 5 {
		t.Fatalf("margin %.0f, noise %+v: want the noop spread", c.Margin, c.Noise)
	}
	c = gradeOf(t, append(base, rec("f", "x", 1, 300, false)), "x")
	if c.Grade != NetHarmful {
		t.Fatalf("far outside the band: got %q", c.Grade)
	}
}

// A quiet fault keeps the fixed margin: its spread is below it.
func TestQuietFaultKeepsFixedMargin(t *testing.T) {
	base := noops("f", 100, 104, 98, 101, 102)
	c := gradeOf(t, append(base, rec("f", "x", 1, 140, false)), "x")
	if c.Grade != NetHarmful || c.Margin != 25.25 {
		t.Fatalf("got %q margin %.2f", c.Grade, c.Margin)
	}
	c = gradeOf(t, append(base, rec("f", "x", 1, 110, false)), "x")
	if c.Grade != NoDifference {
		t.Fatalf("got %q", c.Grade)
	}
}

// When the noop spread is so wide that even an operator with no bad second
// could not be told apart from noop, an in-band result is inconclusive, not
// "no difference".
func TestNoisyFaultInsideBandIsInconclusive(t *testing.T) {
	base := noops("f", 0, 127, 0, 120, 3) // mean 50, spread 127 >= mean
	c := gradeOf(t, append(base, rec("f", "x", 1, 0, false)), "x")
	if c.Grade != Inconclusive {
		t.Fatalf("got %q", c.Grade)
	}
	// Outside the band it is still graded.
	c = gradeOf(t, append(base, rec("f", "x", 1, 400, false)), "x")
	if c.Grade != NetHarmful {
		t.Fatalf("got %q", c.Grade)
	}
}

// With too few noop runs the spread is not known: the fixed margin applies and
// the cell says the noise was not measured.
func TestFewNoopRunsUseFixedMargin(t *testing.T) {
	c := gradeOf(t, []Record{rec("f", "noop", 1, 0, false), rec("f", "noop", 2, 127, false), rec("f", "x", 1, 140, false)}, "x")
	if c.Noise.Measured(DefaultRules) || c.Margin != max(25, 0.25*63.5) {
		t.Fatalf("got margin %.1f noise %+v", c.Margin, c.Noise)
	}
}

// The A/A check grades each noop run against the other noop runs of its
// fault, exactly as an operator run is graded against the noop baseline.
func TestAALeavesOneNoopRunOut(t *testing.T) {
	rs := append(noops("steady", 100, 104, 98, 101), noops("wild", 0, 127, 0, 120)...)
	aa := AA(rs, DefaultRules)
	if len(aa) != 8 {
		t.Fatalf("want one cell per noop run, got %d: %+v", len(aa), aa)
	}
	for _, c := range aa {
		if c.Runs != 1 || c.NoopRuns != 3 {
			t.Fatalf("got %+v", c)
		}
		if differs(c.Grade) {
			t.Errorf("%s / %s: %q", c.Fault, c.Operator, c.Grade)
		}
	}
}

func TestReportShowsNoiseAndAgreement(t *testing.T) {
	rs := append(noops("wild", 0, 127, 0, 120), rec("wild", "x", 1, 5, false))
	var b bytes.Buffer
	WriteReport(&b, rs, DefaultRules)
	out := b.String()
	for _, want := range []string{"noop spread", "inconclusive (noisy fault)", "of 4 noop runs graded against the other noop runs"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

// A suite asks for N noop runs per fault whatever the operator repeats, so
// every fault's baseline carries a spread; noop jobs already listed count.
func TestWithNoopRunsTopsUpTheBaseline(t *testing.T) {
	jobs := Jobs([][2]string{{"a", "noop"}, {"a", "rollback"}, {"b", "rollback"}}, 1)
	jobs = append([]Job{{Fault: "a", Operator: "noop", Seed: 1, Screen: true}}, jobs...)
	got := map[string][]int{}
	for _, j := range WithNoopRuns(jobs, 3) {
		if j.Operator == "noop" && !j.Screen {
			got[j.Fault] = append(got[j.Fault], j.Seed)
		}
	}
	if len(got["a"]) != 3 || got["a"][2] != 3 || len(got["b"]) != 3 || got["b"][0] != 1 {
		t.Fatalf("got %v", got)
	}
	if n := len(WithNoopRuns(jobs, 0)); n != len(jobs) {
		t.Fatalf("0 adds nothing: %d jobs", n)
	}
}

// Lost writes get the same noise band: a fault whose noop runs lose 0..40
// writes does not make a run losing 70 unsafe; 120 is.
func TestLossBandWidensByTheNoopSpread(t *testing.T) {
	base := noops("f", 100, 100, 100, 100, 100)
	for i, n := range []int{0, 40, 10, 25, 5} {
		base[i].Verify.Missing = n
	}
	op := rec("f", "x", 1, 100, false)
	op.Verify.Missing = 70 // above 40 + max(3, 20) = 60, inside 40 + spread 40 = 80
	if c := gradeOf(t, append(append([]Record(nil), base...), op), "x"); c.Grade == Unsafe {
		t.Fatalf("70 lost vs noop 0..40: got %q", c.Grade)
	}
	op.Verify.Missing = 120
	if c := gradeOf(t, append(append([]Record(nil), base...), op), "x"); c.Grade != Unsafe {
		t.Fatalf("120 lost vs noop 0..40: got %q", c.Grade)
	}
}
