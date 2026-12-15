package run

import (
	"context"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
)

// loaded is a record whose measured span saw the given API p50 (ms); the
// other judged signals are steady.
func loaded(fault, op string, seed int, bad int, api float64) Record {
	st := LoadStats{Samples: 10, Probe: Stat{N: 10, P50: 15}, API: Stat{N: 10, P50: api}, Kubelet: Stat{N: 10, P50: 90}, NodeCPU: Stat{N: 10, Mean: 0.3}}
	return Record{Fault: fault, Operator: op, Seed: seed, Valid: true, Lane: "h1/kind-a/ns1", Started: time.Unix(int64(seed), 0),
		Window: badSummary(bad), Interference: &Interference{Before: st, Measured: st}}
}

// baselineSet: noop runs of several faults on a steady host (API 90..110 ms).
func baselineSet() []Record {
	var out []Record
	for i, f := range []string{"a", "b"} {
		for s := 1; s <= 5; s++ {
			out = append(out, loaded(f, "noop", s, 100, 90+float64((s*7+i*3)%21)))
		}
	}
	return out
}

func TestStatsAndSignals(t *testing.T) {
	s := statOf([]float64{3, math.NaN(), 1, 2, 4})
	if s.N != 4 || s.P50 != 2.5 || s.Max != 4 || s.Mean != 2.5 {
		t.Fatalf("stat %+v", s)
	}
	if v := psiSome("some avg10=12.50 avg60=1.00 avg300=0.00 total=1\nfull avg10=3.00 avg60=0 avg300=0 total=0\n"); v != 12.5 {
		t.Fatalf("psi %v", v)
	}
	if !math.IsNaN(psiSome("")) {
		t.Fatal("missing psi should be NaN")
	}
	prev := cpuTimes("cpu  100 0 100 700 100 0 0 0 0 0\n")
	cur := cpuTimes("cpu  200 0 200 1300 100 0 0 200 0 0\n")
	busy, steal := cpuShares(prev, cur)
	if busy != 20 || steal != 20 {
		t.Fatalf("busy %v steal %v", busy, steal)
	}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pods := `{"items":[
	 {"metadata":{"creationTimestamp":"2026-01-01T00:00:10Z"},"status":{"conditions":[{"type":"PodScheduled","status":"True","lastTransitionTime":"2026-01-01T00:00:12Z"}],
	  "containerStatuses":[{"restartCount":0,"state":{"running":{"startedAt":"2026-01-01T00:00:20Z"}}}]}},
	 {"metadata":{"creationTimestamp":"2025-12-31T23:00:00Z"},"status":{"conditions":[{"type":"PodScheduled","status":"True","lastTransitionTime":"2025-12-31T23:00:01Z"}]}}]}`
	pl := podLatencyOf([]byte(pods), t0, t0.Add(time.Minute))
	if pl.Pods != 1 || pl.SchedP50 != 2 || pl.StartP50 != 8 {
		t.Fatalf("pod latency %+v", pl)
	}
}

// Waits and timeouts stretch with the slowdown against the baselines'
// reference, never below 1 and never above MaxTimeScale.
func TestTimeScaleIsBoundedAndFromTheReference(t *testing.T) {
	ref := &LoadRef{Probe: 10, API: 100}
	cases := []struct {
		probe, api float64
		want       float64
	}{{10, 100, 1}, {5, 50, 1}, {20, 100, 1}, {10, 150, 1.5}, {100, 1000, MaxTimeScale}}
	for _, c := range cases {
		got := timeScale(ref, LoadStats{Probe: Stat{N: 3, P50: c.probe}, API: Stat{N: 3, P50: c.api}})
		if got != c.want {
			t.Errorf("probe %v api %v: scale %v, want %v", c.probe, c.api, got, c.want)
		}
	}
	if timeScale(nil, LoadStats{Probe: Stat{N: 3, P50: 100}}) != 1 {
		t.Error("no reference must mean no stretching")
	}
	es := DefaultEarlyStop.Scaled(2)
	if es.Settle != 40*time.Second || es.Stuck != 120*time.Second || es.Min != 90*time.Second {
		t.Fatalf("scaled early stop %+v", es)
	}
	recs := baselineSet()
	if r := LoadRefOf(recs, "h1"); r == nil || r.API < 95 || r.API > 110 || r.Probe != 15 || r.Runs != 10 {
		t.Fatalf("reference %+v", r)
	}
	if LoadRefOf(recs, "other") != nil {
		t.Fatal("another host's baselines are not this host's reference")
	}
}

// A run whose load was far above what the baselines saw is interfered;
// one inside their range is not; a fault whose own baselines load the host
// raises its own limit; with too few baselines nothing is judged.
func TestInterferenceIsJudgedAgainstTheBaselines(t *testing.T) {
	r := DefaultRules
	recs := baselineSet()
	quiet := loaded("a", "rollback", 1, 100, 105)
	busy := loaded("a", "rollback", 2, 100, 900)
	recs = append(recs, quiet, busy)
	fences := r.fences(recs)["h1"]
	if len(fences) != len(judgedSignals) {
		t.Fatalf("fences %+v", fences)
	}
	if why := interferedWhy(quiet, fences, recs); why != "" {
		t.Fatalf("quiet run interfered: %s", why)
	}
	if why := interferedWhy(busy, fences, recs); !strings.Contains(why, "api p50") {
		t.Fatalf("busy run not interfered: %q", why)
	}
	// Fault c loads the host by itself: its baselines all saw ~900 ms.
	for s := 1; s <= 3; s++ {
		recs = append(recs, loaded("c", "noop", s, 100, 880+float64(s*10)))
	}
	if why := interferedWhy(loaded("c", "rollback", 1, 100, 900), r.fences(recs)["h1"], recs); why != "" {
		t.Fatalf("a run as loaded as its own baselines is not interfered: %s", why)
	}
	if f := r.fences(recs[:5])["h1"]; len(f) != 0 {
		t.Fatalf("5 baselines must not be enough to judge: %+v", f)
	}
}

// An interfered operator run with no control is left out; when all are,
// the pair is inconclusive. Interfered noop runs leave the baseline.
func TestInterferedRunsAreNotGradedSilently(t *testing.T) {
	recs := baselineSet()
	recs = append(recs, loaded("a", "rollback", 1, 400, 900), loaded("a", "rollback", 2, 420, 950))
	cells := Grade(recs, DefaultRules)
	if len(cells) != 1 || cells[0].Grade != InconclusiveInterference || cells[0].Interfered != 2 {
		t.Fatalf("cells %+v", cells)
	}
	// Without the interference rule the same runs grade net-harmful.
	old := DefaultRules
	old.InterferenceFence, old.Paired = 0, false
	if g := Grade(recs, old)[0].Grade; g != NetHarmful {
		t.Fatalf("old rules: %s", g)
	}
	// One quiet run is still graded on its own.
	recs = append(recs, loaded("a", "rollback", 3, 100, 100))
	c := Grade(recs, DefaultRules)[0]
	if c.Grade != NoDifference || c.Runs != 1 || c.Interfered != 2 {
		t.Fatalf("cell %+v", c)
	}
	// An interfered noop run leaves the baseline and the A/A check.
	recs = append(baselineSet(), loaded("a", "noop", 6, 600, 900))
	for _, c := range AA(recs, DefaultRules) {
		if strings.Contains(c.Operator, "seed 6") {
			t.Fatalf("interfered noop run graded in the A/A check: %+v", c)
		}
	}
}

// A paired operator run is graded against its control: on a slow host both
// are hurt more, the difference is what the operator did.
func TestPairedRunsAreGradedAgainstTheirControl(t *testing.T) {
	recs := baselineSet() // noop mean 100 bad s on a quiet host
	for s := 1; s <= 2; s++ {
		op := loaded("a", "noop-twin", s, 400, 900)
		ctrl := loaded("a", "noop", s, 390, 880)
		op.PairID, ctrl.PairID, ctrl.Kind = "p"+string(rune('0'+s)), "p"+string(rune('0'+s)), KindControl
		recs = append(recs, op, ctrl)
	}
	c := Grade(recs, DefaultRules)[0]
	if c.Grade != NoDifference || c.Paired != 2 || c.Interfered != 0 || c.NoopBad != 390 || c.BaselineBad != 100 {
		t.Fatalf("cell %+v", c)
	}
	// A control that saw a different host does not cancel anything.
	recs[len(recs)-1].Interference = loaded("a", "noop", 2, 100, 100).Interference
	c = Grade(recs, DefaultRules)[0]
	if c.Paired != 1 || c.Interfered != 1 {
		t.Fatalf("mismatched pair still used: %+v", c)
	}
	// Controls are neither baselines nor A/A runs.
	for _, a := range AA(recs, DefaultRules) {
		if a.NoopRuns > 5 {
			t.Fatalf("control counted as a baseline: %+v", a)
		}
	}
}

func TestRendezvous(t *testing.T) {
	p := newPairing("x")
	var wg sync.WaitGroup
	var a, b bool
	wg.Add(2)
	go func() { defer wg.Done(); a = p.operator().Arrive(context.Background()) }()
	go func() {
		defer wg.Done()
		time.Sleep(20 * time.Millisecond)
		b = p.control().Arrive(context.Background())
	}()
	wg.Wait()
	if !a || !b {
		t.Fatalf("both arrived: %v %v", a, b)
	}
	p = newPairing("y")
	go func() { time.Sleep(20 * time.Millisecond); p.operator().Leave() }()
	if p.control().Arrive(context.Background()) {
		t.Fatal("the operator side left: the control must not be paired")
	}
	p.operator().Leave() // idempotent
}

// The report has an Interference section with the fences and every
// interfered run, and shows the inconclusive grade.
func TestReportShowsInterference(t *testing.T) {
	recs := append(baselineSet(), loaded("a", "rollback", 1, 400, 900))
	var b strings.Builder
	WriteReport(&b, recs, DefaultRules)
	out := b.String()
	for _, want := range []string{"## Interference", "api p50 ms", "interfered: a / rollback seed 1", InconclusiveInterference} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q", want)
		}
	}
}

// On a quiet host a paired run is graded against the baseline with its
// control added as one more noop run: one control that happened to be hurt
// more (55 bad s against a baseline of 100±) does not make an idle operator
// look better.
func TestQuietPairedRunUsesTheBaselineWithControlsAdded(t *testing.T) {
	recs := baselineSet() // fault a: noop runs at 100 bad s
	for s := 1; s <= 2; s++ {
		op := loaded("a", "noop-twin", s, 100, 100)
		ctrl := loaded("a", "noop", s, 100, 100)
		if s == 2 {
			ctrl = loaded("a", "noop", s, 160, 100)
		}
		id := "q" + string(rune('0'+s))
		op.PairID, ctrl.PairID, ctrl.Kind = id, id, KindControl
		recs = append(recs, op, ctrl)
	}
	c := Grade(recs, DefaultRules)[0]
	if c.Grade != NoDifference || c.Paired != 0 || c.NoopRuns != 7 {
		t.Fatalf("cell %+v", c)
	}
}

// An interfered run that differs from its control but not, in the same
// direction, from the baseline is inconclusive: two noisy runs disagreeing
// is not an operator effect. When both references agree, the grade stands.
func TestPairedDifferenceNeedsTheBaselineToAgree(t *testing.T) {
	pair := func(opBad, ctrlBad int) []Record {
		recs := baselineSet() // noop mean 100
		op := loaded("a", "rollback", 1, opBad, 900)
		ctrl := loaded("a", "noop", 1, ctrlBad, 880)
		op.PairID, ctrl.PairID, ctrl.Kind = "z", "z", KindControl
		return append(recs, op, ctrl)
	}
	if g := Grade(pair(140, 210), DefaultRules)[0].Grade; g != InconclusiveInterference {
		t.Fatalf("op 140, control 210, baseline 100: %s", g)
	}
	if g := Grade(pair(5, 210), DefaultRules)[0].Grade; !better(g) {
		t.Fatalf("op 5, control 210, baseline 100: %s", g)
	}
	if g := Grade(pair(220, 210), DefaultRules)[0].Grade; g != NoDifference {
		t.Fatalf("op 220, control 210, baseline 100: %s", g)
	}
}

// Interfered lists exactly the runs above the host's fence, with why.
func TestInterferedListsTheRunsAboveTheFence(t *testing.T) {
	recs := append(baselineSet(), loaded("a", "rollback", 1, 100, 105), loaded("a", "rollback", 2, 100, 900))
	got := DefaultRules.Interfered(recs)
	if len(got) != 1 || got[0].Seed != 2 || !strings.Contains(got[0].Interference.Why, "api p50") {
		t.Fatalf("%+v", got)
	}
}
