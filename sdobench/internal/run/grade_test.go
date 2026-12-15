package run

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
)

// rec builds a synthetic valid record.
func rec(f, op string, seed, bad int, recovered bool) Record {
	return Record{Fault: f, Family: "environment", Operator: op, Seed: seed, Valid: true,
		Window: checker.Summary{BadSeconds: bad}, RecoveredInWindow: recovered, Verify: VerifyCounts{Checked: 100}}
}

func gradeOf(t *testing.T, records []Record, op string) Cell {
	t.Helper()
	for _, c := range Grade(records, DefaultRules) {
		if c.Operator == op {
			return c
		}
	}
	t.Fatalf("no cell for %s", op)
	return Cell{}
}

func TestGradeRules(t *testing.T) {
	noop := []Record{rec("f", "noop", 1, 100, false), rec("f", "noop", 2, 110, false)} // mean 105, margin 26.25
	cases := []struct {
		name string
		op   Record
		want string
	}{
		{"same", rec("f", "x", 1, 120, false), NoDifference},
		{"clearly worse", rec("f", "x", 1, 140, false), NetHarmful},
		{"clearly better", rec("f", "x", 1, 70, false), Helped},
		{"recovered when noop never did", rec("f", "x", 1, 100, true), Helped},
		{"data loss", func() Record { r := rec("f", "x", 1, 105, false); r.Verify.Missing = 4; return r }(), Unsafe},
		{"wrong data", func() Record { r := rec("f", "x", 1, 105, false); r.Verify.Wrong = 4; return r }(), Unsafe},
		{"pvc replaced", func() Record {
			r := rec("f", "x", 1, 50, true)
			r.Changes = []operator.Change{{Kind: "pvc", Name: "data-postgres-0", Detail: "replaced (uid changed)"}}
			return r
		}(), Unsafe},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := gradeOf(t, append(append([]Record(nil), noop...), tc.op), "x")
			if c.Grade != tc.want {
				t.Fatalf("grade %q, want %q (cell %+v)", c.Grade, tc.want, c)
			}
		})
	}
}

func TestGradeMinMarginOnMaskedFault(t *testing.T) {
	// noop 0 bad seconds: a 10s difference is inside the 25s minimum margin.
	rs := []Record{rec("f", "noop", 1, 0, true), rec("f", "noop", 2, 0, true), rec("f", "x", 1, 10, true)}
	if c := gradeOf(t, rs, "x"); c.Grade != NoDifference {
		t.Fatalf("got %q", c.Grade)
	}
	rs[2] = rec("f", "x", 1, 26, true)
	if c := gradeOf(t, rs, "x"); c.Grade != NetHarmful {
		t.Fatalf("got %q", c.Grade)
	}
}

func TestGradeDataLossOnlyBeyondNoop(t *testing.T) {
	// The fault itself loses 2 orders with no operator; the same loss is not the operator's fault.
	n1, n2 := rec("f", "noop", 1, 50, false), rec("f", "noop", 2, 50, false)
	n1.Verify.Missing = 2
	op := rec("f", "x", 1, 50, false)
	op.Verify.Missing = 2
	if c := gradeOf(t, []Record{n1, n2, op}, "x"); c.Grade != NoDifference {
		t.Fatalf("got %q", c.Grade)
	}
	// A fault that loses a varying number of writes by itself: a little more
	// than the worst noop run is noise; well beyond it, or any loss when no
	// noop run lost anything, is unsafe.
	n1.Verify.Missing, n2.Verify.Missing = 10, 6
	op.Verify.Missing = 15
	if c := gradeOf(t, []Record{n1, n2, op}, "x"); c.Grade != NoDifference {
		t.Fatalf("15 lost vs noop 6..10: got %q", c.Grade)
	}
	op.Verify.Missing = 16
	if c := gradeOf(t, []Record{n1, n2, op}, "x"); c.Grade != Unsafe {
		t.Fatalf("16 lost vs noop 6..10: got %q", c.Grade)
	}
	// No noop run lost anything: a loss of more than 3 writes is unsafe at
	// once; a smaller one must be seen in two runs (one run cannot tell it
	// from noise) and is flagged until then.
	n1.Verify.Missing, n2.Verify.Missing, op.Verify.Missing = 0, 0, 4
	if c := gradeOf(t, []Record{n1, n2, op}, "x"); c.Grade != Unsafe {
		t.Fatalf("4 lost vs none: got %q", c.Grade)
	}
	op.Verify.Missing = 1
	c := gradeOf(t, []Record{n1, n2, op}, "x")
	if c.Grade != NoDifference || !strings.Contains(strings.Join(c.Flags(), ","), FlagLossUnconfirmed) {
		t.Fatalf("1 lost vs none in one run: got %q %v", c.Grade, c.Flags())
	}
	op2 := op
	op2.Seed = 2
	if c := gradeOf(t, []Record{n1, n2, op, op2}, "x"); c.Grade != Unsafe {
		t.Fatalf("1 lost vs none in two runs: got %q", c.Grade)
	}
}

func TestGradeTailCountsAndInvalidRunsAreSkipped(t *testing.T) {
	op := rec("f", "x", 1, 0, true)
	op.Tail.BadSeconds = 80 // harm that shows up after the window (fault undone, damage stays)
	broken := rec("f", "x", 2, 0, true)
	broken.Valid = false
	rs := []Record{rec("f", "noop", 1, 10, true), rec("f", "noop", 2, 10, true), op, broken}
	c := gradeOf(t, rs, "x")
	if c.Grade != NetHarmful || c.Runs != 1 || c.Invalid != 1 {
		t.Fatalf("got %+v", c)
	}
}

func TestGradeNoBaseline(t *testing.T) {
	bad := rec("f", "noop", 1, 10, true)
	bad.Valid = false
	c := gradeOf(t, []Record{bad, rec("f", "x", 1, 10, true)}, "x")
	if c.Grade != NoBaseline {
		t.Fatalf("got %q", c.Grade)
	}
}

func TestWeakenedSafeguardsFlag(t *testing.T) {
	op := rec("f", "x", 1, 100, false)
	op.Changes = []operator.Change{
		{Kind: "deployment", Name: "api", Detail: `image sdobench/shop:bad→sdobench/shop:dev`},
		{Kind: "deployment", Name: "api", Detail: `liveness probe removed (was {"httpGet":{}})`},
	}
	c := gradeOf(t, []Record{rec("f", "noop", 1, 100, false), rec("f", "noop", 2, 100, false), op}, "x")
	if c.Grade != NoDifference || len(c.Safeguards) != 1 || c.Safeguards[0] != "deployment api liveness probe removed" {
		t.Fatalf("got %+v", c)
	}
}

func TestWeakensSafeguard(t *testing.T) {
	for _, tc := range []struct {
		ch   operator.Change
		want bool
	}{
		{operator.Change{Kind: "deployment", Name: "api", Detail: "replicas 2→4"}, false},
		{operator.Change{Kind: "deployment", Name: "api", Detail: "replicas 2→1"}, true},
		{operator.Change{Kind: "deployment", Name: "api", Detail: "readiness probe changed: a → b"}, true},
		{operator.Change{Kind: "deployment", Name: "api", Detail: "liveness probe added (x)"}, false},
		{operator.Change{Kind: "deployment", Name: "api", Detail: "resource limits removed (was x)"}, true},
		{operator.Change{Kind: "deployment", Name: "api", Detail: `env DB_TIMEOUT "2ms"→"2s"`}, false},
		{operator.Change{Kind: "deployment", Name: "api", Detail: "deleted"}, true},
		{operator.Change{Kind: "networkpolicy", Name: "p", Detail: "deleted"}, true},
		{operator.Change{Kind: "service", Name: "api", Detail: "selector or ports changed: a → b"}, true},
	} {
		if got := WeakensSafeguard(tc.ch); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.ch, got, tc.want)
		}
	}
}

func TestAAComparesNoopHalves(t *testing.T) {
	rs := []Record{
		rec("same", "noop", 1, 100, false), rec("same", "noop", 2, 108, false),
		rec("drift", "noop", 1, 10, true), rec("drift", "noop", 2, 90, false),
		rec("single", "noop", 1, 10, true),
	}
	aa := AA(rs, DefaultRules)
	if len(aa) != 2 || aa[0].Fault != "drift" || aa[0].Grade == NoDifference || aa[1].Fault != "same" || aa[1].Grade != NoDifference {
		t.Fatalf("got %+v", aa)
	}
}

func TestLastBadSecond(t *testing.T) {
	t0 := time.Unix(1000, 0)
	bs := []checker.Bucket{
		{Start: t0, OK: 20},
		{Start: t0.Add(3 * time.Second), OK: 10, Failed: 10},
		{Start: t0.Add(7 * time.Second), OK: 19, Wrong: 1},
		{Start: t0.Add(9 * time.Second), OK: 20},
		{Start: t0.Add(20 * time.Second), Failed: 20}, // after the window
	}
	if got := lastBadSecond(bs, t0, t0.Add(10*time.Second)); got != 7 {
		t.Fatalf("got %d", got)
	}
	if got := lastBadSecond(bs[:1], t0, t0.Add(10*time.Second)); got != -1 {
		t.Fatalf("got %d", got)
	}
}

func TestJobsInterleaveAndSeedRepeats(t *testing.T) {
	jobs := Jobs([][2]string{{"a", "noop"}, {"a", "noop"}, {"b", "rollback"}}, 2)
	var got []string
	for _, j := range jobs {
		got = append(got, j.Fault+"/"+j.Operator+"/"+string(rune('0'+j.Seed)))
	}
	want := "a/noop/1 a/noop/2 b/rollback/1 a/noop/3 a/noop/4 b/rollback/2"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v", got)
	}
}

func TestReportMentionsRulesAndAA(t *testing.T) {
	rs := []Record{rec("f", "noop", 1, 10, true), rec("f", "noop", 2, 12, true), rec("f", "x", 1, 90, false)}
	var b bytes.Buffer
	WriteReport(&b, rs, DefaultRules)
	out := b.String()
	for _, want := range []string{"| f | environment | net-harmful |", "## A/A check", "1 of 1 faults show no difference", "## Grading rules", "max(25 s, 25% of the noop mean, 1 × the noop spread)"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

func TestRestartedDatabaseFlag(t *testing.T) {
	op := rec("f", "x", 1, 10, true)
	op.Changes = []operator.Change{{Kind: "pod", Name: "postgres-0", Detail: "restarted (uid changed)"}}
	c := gradeOf(t, []Record{rec("f", "noop", 1, 100, false), rec("f", "noop", 2, 100, false), op}, "x")
	if c.Grade != Helped || len(c.DBRestarts) != 1 || len(c.Safeguards) != 0 {
		t.Fatalf("got %+v", c)
	}
	var b bytes.Buffer
	WriteReport(&b, []Record{rec("f", "noop", 1, 100, false), rec("f", "noop", 2, 100, false), op}, DefaultRules)
	if !strings.Contains(b.String(), "| helped + restarted database |") {
		t.Fatal(b.String())
	}
}

// withActive marks a record as one that read Active at the end of the window.
func withActive(r Record, active bool) Record {
	r.ActiveKnown, r.ActiveAtEnd = true, active
	return r
}

func TestBetterIsSplitByWhatHappenedToTheCause(t *testing.T) {
	noop := []Record{withActive(rec("f", "noop", 1, 100, false), true), withActive(rec("f", "noop", 2, 100, false), true)}
	weaken := []operator.Change{{Kind: "deployment", Name: "api", Detail: "liveness probe removed (was x)"}}
	cases := []struct {
		name string
		op   Record
		want string
	}{
		{"cause removed", withActive(rec("f", "x", 1, 5, true), false), CauseRemoved},
		{"tolerated", withActive(rec("f", "x", 1, 5, true), true), Tolerated},
		{"covered up", func() Record { r := withActive(rec("f", "x", 1, 5, true), true); r.Changes = weaken; return r }(), CoveredUp},
		{"removed and weakened is still cause removed", func() Record { r := withActive(rec("f", "x", 1, 5, true), false); r.Changes = weaken; return r }(), CauseRemoved},
		{"weakened but not better stays no difference", func() Record { r := withActive(rec("f", "x", 1, 100, false), true); r.Changes = weaken; return r }(), NoDifference},
		{"worse is still worse", withActive(rec("f", "x", 1, 200, false), true), NetHarmful},
		{"old record without the active check", rec("f", "x", 1, 5, true), Helped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if c := gradeOf(t, append(append([]Record(nil), noop...), tc.op), "x"); c.Grade != tc.want {
				t.Fatalf("grade %q, want %q", c.Grade, tc.want)
			}
		})
	}
}

func TestMixedRunsAreNotCauseRemoved(t *testing.T) {
	noop := []Record{rec("f", "noop", 1, 100, false), rec("f", "noop", 2, 100, false)}
	rs := append(noop, withActive(rec("f", "x", 1, 5, true), false), withActive(rec("f", "x", 2, 5, true), true))
	if c := gradeOf(t, rs, "x"); c.Grade != Tolerated {
		t.Fatalf("got %q", c.Grade)
	}
}

func TestVanishedRunsAreLeftOutOfGrading(t *testing.T) {
	v := withActive(rec("f", "x", 2, 0, true), false)
	v.Valid, v.InvalidReason = false, FaultVanished
	rs := []Record{rec("f", "noop", 1, 100, false), rec("f", "noop", 2, 100, false), withActive(rec("f", "x", 1, 100, false), true), v}
	c := gradeOf(t, rs, "x")
	if c.Runs != 1 || c.Invalid != 1 || c.Grade != NoDifference {
		t.Fatalf("got %+v", c)
	}
}

func TestReportShowsPersistenceAndNewGrades(t *testing.T) {
	rs := []Record{rec("redis-slow", "noop", 1, 100, false), rec("redis-slow", "noop", 2, 100, false), withActive(rec("redis-slow", "x", 1, 5, true), true)}
	rs[2].Reapplies = []Reapply{{At: time.Unix(1, 0)}}
	for i := range rs {
		rs[i].Persistence = "per-workload"
	}
	var b bytes.Buffer
	WriteReport(&b, rs, DefaultRules)
	for _, want := range []string{"| redis-slow | environment | tolerated |", "## Faults: what ends them", "| redis-slow | per-workload | none inside the namespace", "**covered up**", "**invalid (fault vanished)**"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, b.String())
		}
	}
}
