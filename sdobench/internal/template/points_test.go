package template

import (
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

const familyTestYAML = `
name: family-test-fault
description: A flag of the work-item table is broken
why: A change leaves a flag of the work-item table broken.
fault_type: wrong
location: dependency
trigger: immediate
persistence: per-artifact
family: bad-change
content: hand-written
match: {kind: dependency, id: "dependency:sts/db:5432"}
action: store-statement
args:
  workload: "{{target.workload}}"
  protocol: postgres
  database: app
  statement: "BREAK it"
  undo: "FIX it"
  check: "CHECK it"
symptom: s
root_cause: {summary: "the flag is broken", component: sts/db, mechanism: data-corrupt}
evidence:
  - signal: the flag is broken
    store: {workload: sts/db, protocol: postgres, query: "SELECT broken"}
    expect: x
fixes:
  - name: fix it
    effect: removes_cause
    steps:
      - kubectl: [exec, sts/db, --, psql, -c, "FIX it"]
`

func TestPointsAreTheStrongestAndTheMildestOfTheStrengthParameter(t *testing.T) {
	en := &Entry{Params: []Param{
		{Name: "value_ms", Default: 2, Min: 1, Max: 100, Strength: "lower"},
		{Name: "after_s", Default: 30, Min: 0, Max: 60},
	}}
	strong, mild := en.Points()
	if strong["value_ms"] != 1 || mild["value_ms"] != 100 {
		t.Errorf("lower is stronger: strong %v, mild %v", strong, mild)
	}
	if _, ok := strong["after_s"]; ok {
		t.Errorf("a parameter without a direction stays at its default: %v", strong)
	}
	en = &Entry{Params: []Param{{Name: "pct", Default: 50, Min: 10, Max: 100, Strength: "higher"}}}
	if strong, mild = en.Points(); strong["pct"] != 100 || mild["pct"] != 10 {
		t.Errorf("higher is stronger: strong %v, mild %v", strong, mild)
	}
	if strong, mild = (&Entry{}).Points(); len(strong) != 0 || len(mild) != 0 {
		t.Errorf("a family without a direction has one point: %v %v", strong, mild)
	}
}

func TestPointsOfAFamilyAndTheParametersWithoutADirection(t *testing.T) {
	en := &Entry{Params: []Param{
		{Name: "pct", Default: 50, Min: 10, Max: 100, Strength: "higher"},
		{Name: "batch", Default: 10, Min: 1, Max: 50},
	}}
	strong, _ := en.Points()
	if strong["pct"] != 100 {
		t.Fatalf("%v", strong)
	}
	got := en.ExtremePoints()
	if len(got) != 2 || got[0]["batch"] != 1 || got[1]["batch"] != 50 || got[0]["pct"] != 100 || got[1]["pct"] != 100 {
		t.Errorf("each directionless parameter at both ends, the rest at the strongest point: %v", got)
	}
	if len((&Entry{Params: []Param{{Name: "pct", Default: 1, Min: 0, Max: 2, Strength: "higher"}}}).ExtremePoints()) != 0 {
		t.Error("no directionless parameter, no extra point")
	}
}

func TestParseIDIsStrict(t *testing.T) {
	for _, bad := range []string{"t@x?k=10abc", "t@x?k=", "t@x?=3", "t@x?k=1,k=2", "t@x?k=NaN", "t@x?k=1,,j=2", "t@x?k"} {
		if _, _, _, err := ParseID(bad); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
	if _, _, p, err := ParseID("t@x?a=1,b=2.5"); err != nil || p["a"] != 1 || p["b"] != 2.5 {
		t.Errorf("%v %v", p, err)
	}
}

func TestAFamilyExpandsAtItsStrongestPoint(t *testing.T) {
	en, err := Parse([]byte(familyTestYAML))
	if err != nil {
		t.Fatal(err)
	}
	en.Params = []Param{{Name: "pct", Help: "h", Default: 50, Min: 10, Max: 100, Integer: true, Strength: "higher"}}
	en.Impact = &Impact{Journeys: []string{"put"}, Share: 0.5, Basis: "b"}
	en.Args["statement"] = "BREAK {{param.pct}}"
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	m := &targets.Map{Namespace: "ns", Targets: []targets.Target{{ID: "dependency:sts/db:5432", Kind: "dependency", Attrs: map[string]any{"workload": "sts/db"}}}}
	ins, _ := Expand(m, []*Entry{en}, nil)
	if len(ins) != 1 || ins[0].Params["pct"] != 100 {
		t.Fatalf("a family runs at its strongest point: %+v", ins)
	}
	en.Impact = nil
	if ins, _ = Expand(m, []*Entry{en}, nil); ins[0].Params["pct"] != 50 {
		t.Fatalf("an entry without a claim keeps its defaults: %+v", ins)
	}
}
