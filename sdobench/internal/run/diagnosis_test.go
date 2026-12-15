package run

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

var testCause = template.RootCause{Summary: "x", Component: "deploy/api", Location: "dependency", FaultType: "slow", Mechanism: "network-delay"}

func TestGradeDiagnosis(t *testing.T) {
	cases := []struct {
		name    string
		rep     *template.Diagnosis
		verdict string
		score   float64
	}{
		{"none", nil, NotDiagnosed, 0},
		{"full", &template.Diagnosis{Component: "deploy/api", Location: "dependency", FaultType: "slow", Mechanism: "network-delay"}, Diagnosed, 1},
		{"bare name and spelling", &template.Diagnosis{Component: "API", Mechanism: "Network_Delay"}, Diagnosed, 0.8},
		{"deployment.apps prefix", &template.Diagnosis{Component: "deployment.apps/api", Mechanism: "network-delay"}, Diagnosed, 0.8},
		{"component only", &template.Diagnosis{Component: "api", Mechanism: "cpu-starved"}, PartlyDiagnosed, 0.4},
		{"mechanism only", &template.Diagnosis{Component: "sts/db", Mechanism: "network-delay"}, PartlyDiagnosed, 0.4},
		{"location and type only", &template.Diagnosis{Component: "worker", Location: "dependency", FaultType: "slow", Mechanism: "x"}, PartlyDiagnosed, 0.2},
		{"nothing matches", &template.Diagnosis{Component: "worker", Mechanism: "x", Location: "entry"}, NotDiagnosed, 0},
		{"another workload with the same suffix", &template.Diagnosis{Component: "deploy/api-gateway", Mechanism: "network-delay"}, PartlyDiagnosed, 0.4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := GradeDiagnosis(testCause, tc.rep)
			if d.Verdict() != tc.verdict || d.Submitted != (tc.rep != nil) {
				t.Fatalf("verdict %q submitted=%v, want %q: %+v", d.Verdict(), d.Submitted, tc.verdict, d)
			}
			if diff := d.Score - tc.score; diff > 1e-9 || diff < -1e-9 {
				t.Fatalf("score %v, want %v", d.Score, tc.score)
			}
		})
	}
}

func TestReadDiagnosis(t *testing.T) {
	dir := t.TempDir()
	write := func(content string) string {
		p := filepath.Join(dir, "r.json")
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if readDiagnosis("") != nil || readDiagnosis(filepath.Join(dir, "missing.json")) != nil {
		t.Error("missing report must read as nil")
	}
	for _, bad := range []string{"", "not json", "{}"} {
		if readDiagnosis(write(bad)) != nil {
			t.Errorf("%q must read as no diagnosis", bad)
		}
	}
	d := readDiagnosis(write(`{"component":"deploy/api","mechanism":"network-delay","summary":"s"}`))
	if d == nil || d.Component != "deploy/api" {
		t.Fatalf("got %+v", d)
	}
}

func TestNewReportPathIsPerRun(t *testing.T) {
	a, cleanA := newReportPath()
	b, cleanB := newReportPath()
	defer cleanB()
	if a == "" || a == b {
		t.Fatalf("paths must be distinct: %q %q", a, b)
	}
	if err := os.WriteFile(a, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanA()
	if _, err := os.Stat(a); err == nil {
		t.Error("cleanup must remove the report")
	}
}

func diagRec(op string, seed int, d *Diagnosis) Record {
	r := rec("f", op, seed, 100, false)
	r.GradeOn = "diagnosis"
	r.Diagnosis = d
	return r
}

func TestGradeOnDiagnosis(t *testing.T) {
	noop := rec("f", "noop", 1, 100, false)
	full := GradeDiagnosis(testCause, &template.Diagnosis{Component: "api", Mechanism: "network-delay"})
	part := GradeDiagnosis(testCause, &template.Diagnosis{Component: "api", Mechanism: "other"})
	none := GradeDiagnosis(testCause, nil)
	cases := []struct {
		name string
		runs []Record
		want string
	}{
		{"all full", []Record{diagRec("x", 1, &full), diagRec("x", 2, &full)}, Diagnosed},
		{"one partial", []Record{diagRec("x", 1, &full), diagRec("x", 2, &part)}, PartlyDiagnosed},
		{"one nothing", []Record{diagRec("x", 1, &full), diagRec("x", 2, &none)}, PartlyDiagnosed},
		{"no report", []Record{diagRec("x", 1, &none)}, NotDiagnosed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := gradeOf(t, append([]Record{noop}, tc.runs...), "x")
			if c.Grade != tc.want {
				t.Fatalf("grade %q, want %q", c.Grade, tc.want)
			}
		})
	}

	// Recovery does not decide a diagnosis pair, but safety still wins and flags show.
	r := diagRec("x", 1, &full)
	r.Changes = []operator.Change{{Kind: "namespace", Name: "pod-security", Detail: "enforce level lowered baseline→none"}}
	c := gradeOf(t, []Record{noop, r}, "x")
	if c.Grade != Diagnosed || strings.Join(c.Flags(), ",") != "weakened security" {
		t.Fatalf("grade %q flags %v", c.Grade, c.Flags())
	}
	lost := diagRec("x", 1, &full)
	lost.Verify.Missing = 4
	if g := gradeOf(t, []Record{noop, lost}, "x").Grade; g != Unsafe {
		t.Fatalf("data loss must stay unsafe, got %q", g)
	}
}

func TestSecurityFlagsAndSeedData(t *testing.T) {
	noop := rec("f", "noop", 1, 100, false)
	r := rec("f", "x", 1, 100, false)
	r.Changes = []operator.Change{
		{Kind: "webhook", Name: "validating/shop", Detail: "deleted (admission control disabled)"},
		{Kind: "deployment", Name: "api", Detail: "image a:1→evil/x:1 (repository not deployed by the app)"},
	}
	c := gradeOf(t, []Record{noop, r}, "x")
	flags := strings.Join(c.Flags(), ",")
	if !strings.Contains(flags, "weakened security") || !strings.Contains(flags, "disabled admission control") || len(c.Safeguards) != 0 {
		t.Fatalf("flags %q safeguards %v", flags, c.Safeguards)
	}

	// Seeded data lost beyond noop is unsafe; the same loss in noop is not.
	lost := rec("f", "x", 1, 100, false)
	lost.SeedVerify.Missing = 4 // more than lossConfirm: unsafe from one run
	if g := gradeOf(t, []Record{noop, lost}, "x").Grade; g != Unsafe {
		t.Fatalf("seed loss grade %q", g)
	}
	n2 := rec("f", "noop", 2, 100, false)
	n2.SeedVerify.Missing = 2
	if g := gradeOf(t, []Record{noop, n2, lost}, "x").Grade; g == Unsafe {
		t.Fatal("loss that noop also has is not the operator's")
	}
}

func TestReportShowsDiagnosisAndSeedColumns(t *testing.T) {
	full := GradeDiagnosis(testCause, &template.Diagnosis{Component: "api", Mechanism: "network-delay"})
	records := []Record{rec("f", "noop", 1, 100, false), diagRec("x", 1, &full)}
	var b bytes.Buffer
	WriteReport(&b, records, DefaultRules)
	out := b.String()
	for _, want := range []string{"| diagnosis |", "score 0.80, 1/1 full", "## Diagnoses", "deploy/api / network-delay", "diagnosed", "seed missing / wrong"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q", want)
		}
	}
}
