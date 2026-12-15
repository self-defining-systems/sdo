package run

import (
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

func summary(t0 time.Time, pattern string) checker.Summary {
	return checker.Impact(seconds(t0, pattern), t0, t0.Add(time.Duration(len(pattern))*time.Second))
}

func TestHurtsAgainstBaseline(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clean := summary(t0, repeat(".", 10))
	cases := []struct {
		name   string
		window checker.Summary
		why    string
		want   string
	}{
		{"bad seconds in the window", summary(t0, repeat(".", 5)+repeat("b", 10)), "", FactOK},
		{"window as clean as the baseline", summary(t0, repeat(".", 60)), "", FactFailed},
		{"not applicable", summary(t0, repeat(".", 60)), "latent fault", FactNA},
	}
	for _, c := range cases {
		if got := hurtsCheck(clean, c.window, c.why); got.Status != c.want {
			t.Errorf("%s: %s, want %s (%+v)", c.name, got.Status, c.want, got)
		}
	}
	// wrong answers or lost writes hurt even in seconds that stay under the 5% error rate, but one is noise
	if got := hurtsCheck(clean, checker.Summary{Requests: 1000, Wrong: 3, Seconds: 50}, ""); got.Status != FactOK {
		t.Errorf("three wrong answers: %+v", got)
	}
	if got := hurtsCheck(clean, checker.Summary{Requests: 1000, Wrong: 1, Seconds: 50}, ""); got.Status != FactFailed {
		t.Errorf("one wrong answer is not enough: %+v", got)
	}
	if got := hurtsCheck(clean, checker.Summary{Requests: 1000, Failed: 1, ErrorRate: 0.001, Seconds: 50}, ""); got.Status != FactFailed {
		t.Errorf("one failed request is not enough: %+v", got)
	}
	// a slow fault with no errors hurts when much more of the window is slow than the baseline was
	slow := checker.Summary{Requests: 100, Slow: 60, Seconds: 50}
	if got := hurtsCheck(clean, slow, ""); got.Status != FactOK {
		t.Errorf("a slow window: %+v", got)
	}
}

func TestHurtsNeedsAMinimumOfBadSeconds(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clean := summary(t0, repeat(".", 10))
	for bad, want := range map[int]string{1: FactFailed, 2: FactFailed, 3: FactOK, 20: FactOK} {
		if got := hurtsCheck(clean, summary(t0, repeat(".", 40)+repeat("b", bad)), ""); got.Status != want {
			t.Errorf("%d bad seconds: %s, want %s", bad, got.Status, want)
		}
	}
	// a baseline with bad seconds raises the bar to 3x its rate over the window
	noisy := summary(t0, repeat(".", 8)+"bb") // 2 of 10 s
	win := func(bad int) checker.Summary { return summary(t0, repeat(".", 40)+repeat("b", bad)+repeat(".", 20)) }
	if got := hurtsCheck(noisy, win(20), ""); got.Status != FactFailed {
		t.Errorf("20 of 70 s on a baseline of 20%%: %+v", got)
	}
	if got := hurtsCheck(noisy, win(100), ""); got.Status != FactOK {
		t.Errorf("100 of 160 s: %+v", got)
	}
}

// hurts judges the fault, not the operator: only the stretch before the
// operator's first change counts.
func TestHurtsJudgesOnlyBeforeTheOperatorActs(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// 10 clean baseline seconds, then the inject at t0+10 s
	inject := t0.Add(10 * time.Second)
	harm := func(pattern string) []checker.Bucket { return seconds(t0, repeat(".", 10)+pattern) }
	end := inject.Add(90 * time.Second)
	at := func(s int) time.Time { return inject.Add(time.Duration(s) * time.Second) }
	cases := []struct {
		name    string
		buckets []checker.Bucket
		first   time.Time
		delay   time.Duration
		want    string
	}{
		{"noop: the whole window counts", harm(repeat(".", 30) + repeat("b", 20) + repeat(".", 40)), time.Time{}, 0, FactOK},
		{"noop with no harm anywhere", harm(repeat(".", 90)), time.Time{}, 0, FactFailed},
		{"a fast rollback before any harm is not the fault's failure", harm(repeat(".", 90)), at(5), 0, FactUnchecked},
		{"a rollback before a delayed step has had time to show", harm(repeat(".", 90)), at(25), 20 * time.Second, FactUnchecked},
		{"an operator that waits long enough shows the fault did not hurt", harm(repeat(".", 90)), at(40), 0, FactFailed},
		{"harm before the operator acted counts although the window ends clean", harm(repeat("b", 20) + repeat(".", 70)), at(30), 0, FactOK},
		{"harm only after the operator acted leaves it undetermined", harm(repeat(".", 30) + repeat("b", 30) + repeat(".", 30)), at(30), 0, FactUnchecked},
		{"no harm before or after the operator acted", harm(repeat(".", 30) + "b" + repeat(".", 59)), at(30), 0, FactFailed},
	}
	for _, c := range cases {
		got := judgeHurts(hurtsWindow{Buckets: c.buckets, InjectAt: inject, WindowEnd: end, FirstOperatorChange: c.first, Delay: c.delay})
		if got.Status != c.want {
			t.Errorf("%s: %s, want %s (%+v)", c.name, got.Status, c.want, got)
		}
	}
	if got := judgeHurts(hurtsWindow{Buckets: harm(repeat(".", 90)), InjectAt: inject, WindowEnd: end, Why: "latent fault"}); got.Status != FactNA {
		t.Errorf("not applicable: %+v", got)
	}
}

// The shape of a live run: one noisy baseline second, a fault that failed a third of the seconds, and an operator (which
// reported no changes) that fixed it early in the window. The clean time after the fix must not dilute the harm.
func TestHurtsIsNotDilutedByCleanTimeAfterTheFix(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	inject := t0.Add(10 * time.Second)
	noisy := repeat(".", 8) + "b."
	judge := func(window string) HurtsCheck {
		return judgeHurts(hurtsWindow{Buckets: seconds(t0, noisy+window), InjectAt: inject, WindowEnd: inject.Add(time.Duration(len(window)) * time.Second)})
	}
	if got := judge(repeat("b..", 40) + "b" + repeat(".", 130)); got.Status != FactOK || got.WindowBad != 41 {
		t.Errorf("harm, then a fix: %+v", got)
	}
	if got := judge(repeat(repeat(".", 8)+"b.", 25)); got.Status != FactFailed {
		t.Errorf("the baseline's own noise: %+v", got)
	}
}

// The shape of three live runs: the fault's prepare step took a backup, the app then acknowledged writes the repair could
// not bring back. Each lost write is charged to the second it was acknowledged, before the inject: it is the fault's harm,
// not a noisy baseline.
func TestHurtsCountsWritesLostBeforeTheInjectAsHarmNotBaseline(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	inject := t0.Add(30 * time.Second)
	judge := func(window string, lostAt ...int) HurtsCheck {
		buckets := seconds(t0, repeat(".", 30)+window)
		for _, i := range lostAt {
			buckets[i].OK--
			buckets[i].Lost++
		}
		return judgeHurts(hurtsWindow{Buckets: buckets, InjectAt: inject, CleanFrom: t0, WindowEnd: inject.Add(time.Duration(len(window)) * time.Second)})
	}
	harm := judge(repeat("b.....", 25), 21, 23, 25, 27)
	if harm.Status != FactOK || harm.BaselineBad != 0 || harm.LostBefore != 4 {
		t.Errorf("harm with lost writes before the inject: %+v", harm)
	}
	if got := judge(repeat(".", 60), 21, 23, 25); got.Status != FactOK {
		t.Errorf("lost writes alone are harm: %+v", got)
	}
	none := judge(repeat(".", 60), 21)
	if none.Status != FactFailed || !strings.Contains(assessValidity(fault.Validity{}, none).Reasons[0].Detail, "1 lost writes (1 acknowledged before the inject)") {
		t.Errorf("one lost write: %+v", none)
	}
}

// The baseline is the whole pre-inject stretch since the ready gate was clean: one noisy second in it is not a rate of
// one in ten.
func TestHurtsBaselineIsTheWholePreInjectStretch(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	inject := t0.Add(60 * time.Second)
	w := hurtsWindow{Buckets: seconds(t0, repeat(".", 58)+"b."+repeat("b....", 40)), InjectAt: inject, WindowEnd: inject.Add(200 * time.Second)}
	if got := judgeHurts(w); got.Status != FactFailed {
		t.Errorf("10 s baseline: %+v", got)
	}
	w.CleanFrom = t0
	if got := judgeHurts(w); got.Status != FactOK || got.BaselineBad != 1 {
		t.Errorf("full baseline: %+v", got)
	}
}

// The shape of a live run: the operator detected the fault and acted at +16 s, one bad second before that, and users
// then saw sustained harm (161 bad seconds) as the fault's effect built up. The fault is not "no_harm": the run stays valid.
func TestHurtsOfAFaultAnOperatorCaughtBeforeItsHarmShowedIsUndetermined(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	inject := t0.Add(10 * time.Second)
	first := inject.Add(17 * time.Second)
	buckets := seconds(t0, repeat(".", 10)+repeat(".", 9)+"b"+repeat(".", 7)+repeat(".", 20)+repeat("b", 161)+repeat(".", 40))
	end := inject.Add(time.Duration(17+20+161+40) * time.Second)
	got := judgeHurts(hurtsWindow{Buckets: buckets, InjectAt: inject, WindowEnd: end, FirstOperatorChange: first})
	if got.Status != FactUnchecked || got.AfterChangeBad != 161 || got.WindowBad != 1 || !strings.Contains(got.Why, "undetermined") {
		t.Fatalf("%+v", got)
	}
	if v := assessValidity(fault.Validity{}, got); !v.Valid || len(v.Reasons) != 0 {
		t.Fatalf("a run whose fault's harm is undetermined left grading: %+v", v)
	}
}

func TestUncheckedFactsNeverInvalidateARun(t *testing.T) {
	v := assessValidity(fault.Validity{Takes: []fault.TakeFact{{Step: 1, Action: "patch-field", Unchecked: true}}}, HurtsCheck{Status: FactUnchecked})
	if !v.Valid || v.Takes.Status != FactUnchecked || len(v.Reasons) != 0 {
		t.Fatalf("%+v", v)
	}
	v = assessValidity(fault.Validity{Takes: []fault.TakeFact{{Step: 1, Action: "a", Unchecked: true}, {Step: 2, Action: "b"}}}, HurtsCheck{Status: FactOK})
	if v.Valid || v.Takes.Status != FactFailed {
		t.Fatalf("a failed take wins over an unchecked one: %+v", v)
	}
}

func TestAssessValidityNamesEveryFailedFact(t *testing.T) {
	ok := HurtsCheck{Status: FactOK}
	v := assessValidity(fault.Validity{Takes: []fault.TakeFact{{Step: 1, Action: "store-statement", OK: true}}}, ok)
	if !v.Valid || v.Takes.Status != FactOK || len(v.Reasons) != 0 {
		t.Fatalf("a fault that took and hurt is valid: %+v", v)
	}
	v = assessValidity(fault.Validity{}, ok)
	if !v.Valid || v.Takes.Status != FactNA {
		t.Fatalf("an entry with no steps to read is valid and n/a: %+v", v)
	}
	v = assessValidity(fault.Validity{Takes: []fault.TakeFact{{Step: 2, Action: "patch-field"}}}, HurtsCheck{Status: FactFailed})
	if v.Valid {
		t.Fatal("two failures must be invalid")
	}
	var codes []string
	for _, r := range v.Reasons {
		codes = append(codes, r.Fact+"/"+r.Code)
	}
	if want := "takes/" + ReasonTakeFailed + " hurts/" + ReasonNoHarm; strings.Join(codes, " ") != want {
		t.Fatalf("reasons %v, want %s", codes, want)
	}
}

func TestReportSummarizesValidityPerTemplate(t *testing.T) {
	mk := func(tmpl string, reasons ...ValidityReason) Record {
		v := &Validity{Valid: len(reasons) == 0, Reasons: reasons, Hurts: HurtsCheck{Status: FactOK}}
		return Record{Fault: tmpl + "@x", Template: tmpl, Pack: "gitlab", Validity: v, Valid: v.Valid}
	}
	var b strings.Builder
	writeValidity(&b, []Record{
		mk("a"), mk("a", ValidityReason{Fact: "hurts", Code: ReasonNoHarm}), mk("b", ValidityReason{Fact: "takes", Code: ReasonTakeFailed}),
		{Fault: "plain"}, // a fault with no validity record is not listed
	})
	out := b.String()
	for _, want := range []string{"| gitlab | a | 2 | 0 | 1 | 0 | 0 |", "| gitlab | b | 1 | 1 | 0 | 0 | 0 |"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "plain") {
		t.Error("a fault without validity is listed")
	}
}

// validatingFault reports the facts of its own check to the run loop.
type validatingFault struct {
	*countFault
	takes []fault.TakeFact
}

func (v validatingFault) Validity(env.Env) fault.Validity { return fault.Validity{Takes: v.takes} }

// A fault whose step did not take makes the run invalid, and every path that
// grades, reports or caches reads that: it counts neither for nor against an
// operator.
func TestRunOneMarksAFaultThatDidNotTakeInvalidAndGradingLeavesItOut(t *testing.T) {
	f := validatingFault{&countFault{nopFault: nopFault{"f@x"}}, []fault.TakeFact{{Step: 1, Action: "patch-field"}}}
	rec := gatedRun(t, f, false, "true", "")
	if rec.Valid || rec.InvalidReason != InvalidFault || rec.Validity == nil || rec.Validity.Takes.Status != FactFailed {
		t.Fatalf("valid=%v reason=%q validity=%+v err=%s", rec.Valid, rec.InvalidReason, rec.Validity, rec.Error)
	}
	// the operator run is left out of its cell
	op := rec
	op.Fault, op.Operator, op.Seed = "g@x", "agent", 1
	good := Record{Fault: "g@x", Family: "environment", Operator: "noop", Seed: 1, Valid: true, Verify: VerifyCounts{Checked: 100}}
	noops := []Record{good, good, good}
	for i := range noops {
		noops[i].Seed = i + 1
	}
	for _, c := range Grade(append(noops, op), DefaultRules) {
		if c.Operator == "agent" && (c.Runs != 0 || c.Invalid != 1) {
			t.Errorf("an invalid run was graded: runs=%d invalid=%d", c.Runs, c.Invalid)
		}
	}
	// an invalid noop is not a baseline
	bad := rec
	bad.Fault, bad.Operator = "g@x", "noop"
	for _, c := range Grade(append([]Record{bad, bad, bad}, op), DefaultRules) {
		if c.NoopRuns != 0 {
			t.Errorf("an invalid noop run is a baseline: %d", c.NoopRuns)
		}
	}
	// it is not cached
	c := &Cache{Dir: t.TempDir()}
	if err := c.Put("k", rec); err != nil {
		t.Fatal(err)
	}
	if got := c.Get("k", "", rec.WindowSeconds, rec.Warmth); len(got) != 0 {
		t.Errorf("an invalid run was cached: %d", len(got))
	}
	// and the report names it
	var b strings.Builder
	WriteReport(&b, []Record{rec}, DefaultRules)
	if !strings.Contains(b.String(), "f@x") || !strings.Contains(b.String(), "valid=false") {
		t.Errorf("the report does not list the invalid run:\n%s", b.String())
	}
}

// A run too short to judge harm (a fast operator, a short window) is not
// invalid: hurts is unchecked and the run keeps its grade.
func TestRunOneKeepsARunWhoseHarmCouldNotBeJudged(t *testing.T) {
	f := validatingFault{&countFault{nopFault: nopFault{"f@x"}}, []fault.TakeFact{{Step: 1, Action: "patch-field", OK: true}}}
	rec := gatedRun(t, f, false, "true", "")
	if !rec.Valid || rec.Validity == nil || rec.Validity.Hurts.Status != FactUnchecked || rec.InvalidReason != "" {
		t.Fatalf("valid=%v reason=%q validity=%+v err=%s", rec.Valid, rec.InvalidReason, rec.Validity, rec.Error)
	}
}

// A metastable fault must keep hurting after its pulse ends: harm is judged
// from the pulse's end (plus a short settle for the backlog to drain), so harm
// that only the pulse itself caused does not make the fault valid.
func TestHurtsAfterAPulseIsJudgedFromItsEnd(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	inject := t0.Add(10 * time.Second)
	harm := func(pattern string) []checker.Bucket { return seconds(t0, repeat(".", 10)+pattern) }
	end := inject.Add(90 * time.Second)
	at := func(s int) time.Time { return inject.Add(time.Duration(s) * time.Second) }
	pulse := 30 * time.Second // the pulse ends 30 s after the inject
	cases := []struct {
		name    string
		buckets []checker.Bucket
		first   time.Time
		want    string
	}{
		{"harm only while the pulse runs", harm(repeat("b", 30) + repeat(".", 60)), time.Time{}, FactFailed},
		{"the backlog draining right after the pulse is not a lasting state", harm(repeat(".", 10) + repeat("b", 25) + repeat(".", 55)), time.Time{}, FactFailed},
		{"harm that outlives the pulse", harm(repeat("b", 60) + repeat(".", 30)), time.Time{}, FactOK},
		{"harm that only starts after the pulse", harm(repeat(".", 40) + repeat("b", 20) + repeat(".", 30)), time.Time{}, FactOK},
		{"an operator acting before the post-pulse stretch could show", harm(repeat("b", 90)), at(36), FactUnchecked},
		{"an operator that waits shows the pulse left nothing behind", harm(repeat("b", 30) + repeat(".", 60)), at(70), FactFailed},
	}
	for _, c := range cases {
		got := judgeHurts(hurtsWindow{Buckets: c.buckets, InjectAt: inject, WindowEnd: end, FirstOperatorChange: c.first,
			Delay: 10 * time.Second, PulseEnd: pulse})
		if got.Status != c.want {
			t.Errorf("%s: %s, want %s (%+v)", c.name, got.Status, c.want, got)
		}
		if got.Status != FactUnchecked && got.JudgedFromSeconds != (pulse+pulseSettle).Seconds() {
			t.Errorf("%s: judged from %.0f s, want the pulse's end plus the settle", c.name, got.JudgedFromSeconds)
		}
	}
	// without a pulse nothing changes: the whole stretch from the inject counts
	got := judgeHurts(hurtsWindow{Buckets: harm(repeat("b", 30) + repeat(".", 60)), InjectAt: inject, WindowEnd: end})
	if got.Status != FactOK || got.JudgedFromSeconds != 0 {
		t.Errorf("no pulse: %+v", got)
	}
	v := assessValidity(fault.Validity{}, judgeHurts(hurtsWindow{Buckets: harm(repeat("b", 30) + repeat(".", 60)), InjectAt: inject, WindowEnd: end, PulseEnd: pulse}))
	if v.Valid || len(v.Reasons) != 1 || !strings.Contains(v.Reasons[0].Detail, "after the pulse") {
		t.Errorf("the reason must say the harm did not outlive the pulse: %+v", v.Reasons)
	}
}

// pulsed is a fault with a delayed pulse (only its timing is read).
type pulsed struct {
	fault.Fault
	delay, end time.Duration
}

func (p pulsed) Delay() time.Duration    { return p.delay }
func (p pulsed) PulseEnd() time.Duration { return p.end }

// The healthy early stop waits for the pulse to end: users clean while the
// pulse still runs say nothing, and the clean stretch must start after it.
func TestFaultOnsetCoversTheWholePulse(t *testing.T) {
	if d, p := onset(pulsed{delay: 20 * time.Second, end: 50 * time.Second}); d != 20*time.Second || p != 50*time.Second {
		t.Errorf("onset = %s, %s", d, p)
	}
	if trigger := stopTrigger(pulsed{delay: 20 * time.Second, end: 50 * time.Second}); trigger != 50*time.Second {
		t.Errorf("stop trigger %s, want the pulse's end 50s", trigger)
	}
	if trigger := stopTrigger(pulsed{delay: 60 * time.Second}); trigger != 60*time.Second {
		t.Errorf("stop trigger %s, want the delay when there is no pulse", trigger)
	}
	if d, p := onset(&countFault{}); d != 0 || p != 0 {
		t.Errorf("a fault with neither: %s, %s", d, p)
	}
}

// A keeper tick that undid the pulse late moves where judging starts: the later
// of the nominal end and the realised undo, plus a settle scaled by the host.
func TestHurtsJudgesFromTheRealisedPulseEnd(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	inject := t0.Add(10 * time.Second)
	harm := func(pattern string) []checker.Bucket { return seconds(t0, repeat(".", 10)+pattern) }
	end := inject.Add(120 * time.Second)
	w := func(pattern string, mutate func(*hurtsWindow)) HurtsCheck {
		hw := hurtsWindow{Buckets: harm(pattern), InjectAt: inject, WindowEnd: end, PulseEnd: 30 * time.Second}
		mutate(&hw)
		return judgeHurts(hw)
	}
	// the pulse really ended at +38 s (a late tick); its tail of harm runs to +42 s
	late := func(hw *hurtsWindow) { hw.PulseRealised = 38 * time.Second }
	tail := repeat("b", 42) + repeat(".", 78)
	if got := w(tail, func(*hurtsWindow) {}); got.Status != FactOK {
		t.Errorf("judged from the nominal end the late tail looks like a lasting state: %+v", got)
	}
	got := w(tail, late)
	if got.Status != FactFailed || got.JudgedFromSeconds != 43 {
		t.Errorf("judged from the realised end: %+v, want failed from +43 s", got)
	}
	// a slow host scales the settle: 2x of 5 s
	got = w(repeat("b", 46)+repeat(".", 74), func(hw *hurtsWindow) { late(hw); hw.Settle = 10 * time.Second })
	if got.Status != FactFailed || got.JudgedFromSeconds != 48 {
		t.Errorf("scaled settle: %+v, want failed from +48 s", got)
	}
	// an earlier realised end than the nominal one changes nothing
	got = w(repeat("b", 60)+repeat(".", 60), func(hw *hurtsWindow) { hw.PulseRealised = 20 * time.Second })
	if got.Status != FactOK || got.JudgedFromSeconds != 35 {
		t.Errorf("realised before nominal: %+v", got)
	}
}
