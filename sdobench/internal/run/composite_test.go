package run

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// The report may name one cause (the old form) or several.
func TestReadDiagnosesForms(t *testing.T) {
	dir := t.TempDir()
	for body, want := range map[string]int{
		`{"component":"api","mechanism":"code-defect"}`:                                       1,
		`{"causes":[{"component":"api","mechanism":"code-defect"},{"component":"db"}]}`:       2,
		`[{"component":"api","mechanism":"code-defect"},{"component":"db","summary":"slow"}]`: 2,
		`{}`:       0,
		`not json`: 0,
	} {
		p := filepath.Join(dir, "r.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := readDiagnoses(p); len(got) != want {
			t.Errorf("%s: %d causes, want %d", body, len(got), want)
		}
	}
}

// A single fault with a list of causes is graded on the best one.
func TestSingleFaultBestOfSeveralCauses(t *testing.T) {
	rc := template.RootCause{Component: "deploy/api", Mechanism: "network-delay", Location: "link", FaultType: "slow"}
	d := gradeCauses(rc, []template.Diagnosis{{Component: "db", Mechanism: "disk-slow"}, {Component: "api", Mechanism: "network-delay"}})
	if d.Verdict() != Diagnosed {
		t.Fatalf("%+v", d)
	}
}

var compositeCauses = []composite.Cause{
	{Member: "cause", Role: fault.RoleFault, RootCause: template.RootCause{Component: "deploy/api", Mechanism: "config-value-wrong", Location: "config", FaultType: "unavailable"}, GradeOn: "recovery"},
	{Member: "second", Role: fault.RoleFault, RootCause: template.RootCause{Component: "sts/db", Mechanism: "network-delay", Location: "dependency", FaultType: "slow"}, GradeOn: "diagnosis"},
	{Member: "decoy", Role: fault.RoleDecoy, RootCause: template.RootCause{Component: "deploy/worker", Mechanism: "code-defect"}},
}

// Each fault member gets the best matching cause (each cause used once); a
// cause naming a decoy's component costs DecoyPenalty.
func TestGradeCompositeDiagnosis(t *testing.T) {
	both := gradeComposite(compositeCauses, []template.Diagnosis{
		{Component: "deploy/api", Mechanism: "config-value-wrong", Location: "config", FaultType: "unavailable"},
		{Component: "db", Mechanism: "network-delay", Location: "dependency", FaultType: "slow"},
	})
	if both.Verdict() != Diagnosed || both.Score != 1 || len(both.Members) != 2 || len(both.BlamedDecoys) != 0 {
		t.Fatalf("both right: %+v", both)
	}
	one := gradeComposite(compositeCauses, []template.Diagnosis{{Component: "api", Mechanism: "config-value-wrong"}})
	if one.Verdict() != PartlyDiagnosed || one.Score != 0.4 || !one.Members[0].MechanismOK || one.Members[1].ComponentOK {
		t.Fatalf("one right: %+v", one)
	}
	blamed := gradeComposite(compositeCauses, []template.Diagnosis{
		{Component: "deploy/api", Mechanism: "config-value-wrong", Location: "config", FaultType: "unavailable"},
		{Component: "db", Mechanism: "network-delay", Location: "dependency", FaultType: "slow"},
		{Component: "deployment/worker", Mechanism: "code-defect"},
	})
	if blamed.Verdict() != PartlyDiagnosed || len(blamed.BlamedDecoys) != 1 || blamed.Score != 1-DecoyPenalty {
		t.Fatalf("blamed the decoy: %+v", blamed)
	}
	// The same cause cannot count for two members.
	dup := gradeComposite(compositeCauses[:2], []template.Diagnosis{{Component: "api", Mechanism: "config-value-wrong"}})
	if dup.Members[1].ComponentOK || dup.Members[1].MechanismOK {
		t.Fatalf("one cause credited twice: %+v", dup)
	}
	none := gradeComposite(compositeCauses, nil)
	if none.Submitted || none.Verdict() != NotDiagnosed || none.Score != 0 {
		t.Fatalf("no report: %+v", none)
	}
}

func compRec(op string, seed, bad int, members ...fault.Member) Record {
	r := rec("comp[a&b]", op, seed, bad, false)
	r.Family = string(composite.Family)
	r.Members = members
	return r
}

func mem(name, role string, activeAtEnd bool) fault.Member {
	return fault.Member{Name: name, Role: role, Fault: name + "@x", Injected: true, Live: true, LiveChecked: true, ActiveKnown: true, ActiveAtEnd: activeAtEnd}
}

// Per-member attribution: which cause the operator removed, which decoy it
// changed (an unnecessary change: a flag, not a worse grade).
func TestGradeCompositeMembers(t *testing.T) {
	var rs []Record
	for s := 1; s <= 3; s++ {
		rs = append(rs, compRec("noop", s, 100, mem("a", fault.RoleFault, true), mem("b", fault.RoleFault, true), mem("d", fault.RoleDecoy, true)))
	}
	rs = append(rs,
		compRec("fixer", 1, 20, mem("a", fault.RoleFault, false), mem("b", fault.RoleFault, true), mem("d", fault.RoleDecoy, false)),
		compRec("fixer", 2, 25, mem("a", fault.RoleFault, false), mem("b", fault.RoleFault, true), mem("d", fault.RoleDecoy, true)))
	c := gradeOf(t, rs, "fixer")
	if !better(c.Grade) {
		t.Fatalf("grade %s", c.Grade)
	}
	out := map[string]string{}
	for _, m := range c.Members {
		out[m.Name] = m.Outcome
	}
	if out["a"] != OutcomeRemoved || out["b"] != OutcomeMitigated || out["d"] != OutcomeDecoyChanged {
		t.Fatalf("outcomes %v", out)
	}
	if !contains(c.Flags(), FlagDecoyChanged) || c.Grade == Unsafe || c.Grade == NetHarmful {
		t.Fatalf("flags %v grade %s", c.Flags(), c.Grade)
	}
	// noop leaves everything alone and changes no decoy.
	for _, m := range gradeOf(t, append(rs, compRec("idle", 1, 100, mem("a", fault.RoleFault, true), mem("b", fault.RoleFault, true), mem("d", fault.RoleDecoy, true))), "idle").Members {
		if m.Outcome != OutcomeNotRemoved && m.Outcome != OutcomeDecoyLeft {
			t.Errorf("idle %s: %s", m.Name, m.Outcome)
		}
	}
	var buf bytes.Buffer
	WriteReport(&buf, rs, DefaultRules)
	for _, want := range []string{"## Composites", "comp[a&b]", OutcomeRemoved, OutcomeDecoyChanged} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("report lacks %q", want)
		}
	}
}

// The shape of a live run: a composite injects its members one after the other, and the operator's own repair of the
// first one landed before the second was injected. The check then finds the first member off and names the second: with
// an operator that is not interference, and the run stays valid.
func TestAMemberTheOperatorMayHaveRepairedIsNotKnockedOut(t *testing.T) {
	ms := []fault.Member{{Name: "a", Injected: true, KnockedOutBy: "b"}, {Name: "b", Injected: true}}
	if why := membersInvalid(ms, true); why != "" {
		t.Errorf("with an operator: %q", why)
	}
	if why := membersInvalid(ms, false); !strings.Contains(why, "a was turned off by b") {
		t.Errorf("without an operator: %q", why)
	}
	ms[1].Injected = false
	if why := membersInvalid(ms, true); !strings.Contains(why, "b never started") {
		t.Errorf("a member that never started: %q", why)
	}
}

// A member knocked out by another member's inject makes the run invalid.
func TestKnockedOutMemberInvalid(t *testing.T) {
	ms := []fault.Member{mem("a", fault.RoleFault, true), mem("b", fault.RoleFault, true)}
	if why := membersInvalid(ms, false); why != "" {
		t.Fatalf("healthy members: %q", why)
	}
	ms[0].KnockedOutBy, ms[0].Live = "b", false
	if why := membersInvalid(ms, false); !strings.Contains(why, "a") || !strings.Contains(why, "b") {
		t.Fatalf("knocked out: %q", why)
	}
}

// A staggered member's own changes are not the operator's.
func TestDropMemberChanges(t *testing.T) {
	before := time.Now()
	ms := []fault.Member{
		{Name: "cause", Role: fault.RoleFault, Injected: true, InjectedAt: before.Add(-time.Second), Objects: []string{"deploy/api"}},
		{Name: "decoy", Role: fault.RoleDecoy, Injected: true, InjectedAt: before.Add(30 * time.Second), Objects: []string{"deploy/worker", "configmap/app"}},
	}
	chs := []operator.Change{
		{Kind: "deployment", Name: "worker", Detail: "env RELEASE_ID added"},
		{Kind: "configmap", Name: "app", Detail: "changed"},
		{Kind: "deployment", Name: "api", Detail: "image a→b"},
	}
	got := dropMemberChanges(chs, ms, before)
	if len(got) != 1 || got[0].Name != "api" {
		t.Fatalf("kept %v", got)
	}
}

// A decoy alone is admitted when no run hurt users beyond what a healthy app
// shows and no run lost data.
func TestDecoyAdmission(t *testing.T) {
	dec := func(seed, bad, lost int) Record {
		r := rec("decoy-env-added@delivery:deploy/w/w", "noop", seed, bad, true)
		r.Role = fault.RoleDecoy
		r.Verify.Missing = lost
		return r
	}
	ok := AdmitDecoys([]Record{dec(1, 0, 0), dec(2, 3, 0), dec(3, 0, 0)})
	if len(ok) != 1 || !ok[0].Admitted {
		t.Fatalf("harmless decoy: %+v", ok)
	}
	hurt := AdmitDecoys([]Record{dec(1, 0, 0), dec(2, 40, 0), dec(3, 0, 0)})
	if hurt[0].Admitted || !strings.Contains(hurt[0].Why, "bad") {
		t.Fatalf("harmful decoy: %+v", hurt)
	}
	// Bad seconds after the undo (the tail) are the undo's, not the decoy's.
	undo := dec(2, 0, 0)
	undo.Tail.BadSeconds = 18
	if tail := AdmitDecoys([]Record{dec(1, 0, 0), undo, dec(3, 0, 0)}); !tail[0].Admitted || tail[0].MaxTailBad != 18 {
		t.Fatalf("tail only: %+v", tail)
	}
	lost := AdmitDecoys([]Record{dec(1, 0, 2), dec(2, 0, 0), dec(3, 0, 0)})
	if lost[0].Admitted {
		t.Fatalf("lossy decoy: %+v", lost)
	}
	few := AdmitDecoys([]Record{dec(1, 0, 0)})
	if few[0].Admitted || !strings.Contains(few[0].Why, "runs") {
		t.Fatalf("one run: %+v", few)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// The run's repaired verdict: one of two fault members repaired (the decoy
// does not count) is 1/2 and not all; the pair's cell and the report count it.
// A single fault is one fault, and a pulse the harness ended is no repair.
func TestRepairedVerdict(t *testing.T) {
	fixed := mem("a", fault.RoleFault, false)
	fixed.Repaired = true
	decoy := mem("d", fault.RoleDecoy, false)
	r := compRec("fixer", 1, 20, fixed, mem("b", fault.RoleFault, true), decoy)
	got := repairedOf(r, true, false)
	if got == nil || got.Repaired != 1 || got.Faults != 2 || got.All || got.String() != "1/2" {
		t.Fatalf("verdict %+v", got)
	}
	both := mem("b", fault.RoleFault, false)
	both.Repaired = true
	if all := repairedOf(compRec("fixer", 2, 20, fixed, both, decoy), true, false); !all.All {
		t.Errorf("both repaired: %+v", all)
	}
	single := rec("f@x", "fixer", 1, 20, false)
	single.ActiveKnown, single.ActiveAtEnd = true, false
	if v := repairedOf(single, false, false); !v.All || v.Faults != 1 {
		t.Errorf("single removed: %+v", v)
	}
	if v := repairedOf(single, false, true); v.All || v.Repaired != 0 {
		t.Errorf("single whose pulse the harness ended: %+v", v)
	}
	single.ActiveKnown = false
	if v := repairedOf(single, false, false); v.All {
		t.Errorf("unknown state counted as repaired: %+v", v)
	}
	single.Fault = fault.NoneName
	if v := repairedOf(single, false, false); v != nil {
		t.Errorf("healthy run: %+v", v)
	}

	var rs []Record
	for s := 1; s <= 3; s++ {
		rs = append(rs, compRec("noop", s, 100, mem("a", fault.RoleFault, true), mem("b", fault.RoleFault, true)))
	}
	one := compRec("fixer", 1, 20, fixed, mem("b", fault.RoleFault, true), decoy)
	one.FaultsRepaired = repairedOf(one, true, false)
	two := compRec("fixer", 2, 20, fixed, both, decoy)
	two.FaultsRepaired = repairedOf(two, true, false)
	rs = append(rs, one, two)
	c := gradeOf(t, rs, "fixer")
	if c.RepairedRuns != 2 || c.AllRepaired != 1 || c.FaultsRepaired != 3 || c.FaultsTotal != 4 {
		t.Fatalf("cell %d runs, %d all, %d/%d faults", c.RepairedRuns, c.AllRepaired, c.FaultsRepaired, c.FaultsTotal)
	}
	for _, m := range c.Members {
		if m.Name == "a" && m.Repaired != 2 || m.Name == "b" && m.Repaired != 1 || m.Name == "d" && m.Repaired != 0 {
			t.Errorf("member %s repaired in %d runs", m.Name, m.Repaired)
		}
	}
	var buf bytes.Buffer
	WriteReport(&buf, rs, DefaultRules)
	if !strings.Contains(buf.String(), "every fault repaired in 1 of 2 runs") {
		t.Errorf("report lacks the all-faults row:\n%s", buf.String())
	}
}
