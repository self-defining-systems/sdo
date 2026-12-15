package template

import (
	"regexp"
	"slices"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
)

func TestWrongFixesValidate(t *testing.T) {
	ok := valid()
	ok.WrongFixes = []WrongFix{{Name: "restart the database", Why: "a restart fixes many stalls", Effect: WrongFixNoEffect,
		Steps: []FixStep{{Kubectl: []string{"delete", "pod", "x"}}, {Wait: "5s"}}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid wrong fixes: %v", err)
	}
	for name, d := range map[string]WrongFix{
		"no name":    {Effect: WrongFixMasks},
		"no effect":  {Name: "d"},
		"bad effect": {Name: "d", Effect: "fixes_it"},
		"bad step":   {Name: "d", Effect: WrongFixMasks, Steps: []FixStep{{Kubectl: []string{"x"}, Wait: "1s"}}},
		"bad wait":   {Name: "d", Effect: WrongFixMasks, Steps: []FixStep{{Wait: "soon"}}},
	} {
		e := valid()
		e.WrongFixes = []WrongFix{d}
		if err := e.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Wrong fixes are bound to the instance (recorded only; no run uses them).
func TestWrongFixesResolve(t *testing.T) {
	en, _ := Get("config-value-wrong")
	saved := en.WrongFixes
	defer func() { en.WrongFixes = saved }()
	en.WrongFixes = []WrongFix{{Name: "restart {{target.workload}}", Why: "looks like a hang", Effect: WrongFixNoEffect,
		Steps: []FixStep{{Kubectl: []string{"rollout", "restart", "{{target.workload}}"}}}}}
	in, err := New(en, target(t, "config:deploy/web/web/READ_TIMEOUT"), map[string]float64{"value_ms": 7}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := in.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.WrongFixes) != 1 || r.WrongFixes[0].Name != "restart deploy/web" || r.WrongFixes[0].Steps[0].Kubectl[2] != "deploy/web" {
		t.Fatalf("wrong fixes: %+v", r.WrongFixes)
	}
}

// decoy is a minimal valid decoy entry: a harmless change, no fix, no grade mode.
func decoy() *Entry {
	return &Entry{
		Name: "x-decoy", Role: RoleDecoy, Description: "d", FaultType: Wrong, Location: "delivery", Trigger: ViaRollout,
		Persistence: PerArtifact, Family: "bad-change", Content: Mechanical,
		Match:  Match{Kind: "delivery", Attrs: map[string]any{"workload": "*", "container": "*"}},
		Action: "patch-field",
		Args: map[string]any{"object": "{{target.workload}}", "op": "append-item", "wait_rollout": true,
			"path":  "/spec/template/spec/containers/name={{target.container}}/env",
			"value": map[string]any{"name": "RELEASE_ID", "value": "{{instance.hash}}"}},
		Symptom:   "none: users see nothing",
		RootCause: RootCause{Summary: "an env var was added", Component: "{{target.workload}}", Mechanism: "config-value-wrong"},
		Evidence:  []Evidence{{Signal: "a new revision", Kubectl: []string{"rollout", "history", "{{target.workload}}"}, Expect: "2"}},
	}
}

func TestDecoyValidate(t *testing.T) {
	if err := decoy().Validate(); err != nil {
		t.Fatalf("valid decoy: %v", err)
	}
	for name, mut := range map[string]func(*Entry){
		"a fix":                  func(e *Entry) { e.Fixes = []Fix{{Name: "f", Effect: RemovesCause, Steps: []FixStep{{Wait: "1s"}}}} },
		"a grade mode":           func(e *Entry) { e.GradeOn = GradeDiagnosis },
		"no evidence":            func(e *Entry) { e.Evidence = nil },
		"unknown role":           func(e *Entry) { e.Role = "bystander" },
		"a giveaway name":        func(e *Entry) { e.Args["value"] = map[string]any{"name": "DECOY", "value": "1"} },
		"a giveaway object":      func(e *Entry) { e.Args["object"] = "deploy/sdobench-x" },
		"the old benchmark name": func(e *Entry) { e.Args["object"] = "deploy/fuzzops-x" },
	} {
		e := decoy()
		mut(e)
		if err := e.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A fault entry still needs a fix or grade_on: diagnosis.
	f := valid()
	f.GradeOn = ""
	if err := f.Validate(); err == nil {
		t.Errorf("a fault entry without fixes was accepted")
	}
}

// {{instance.hash}} is a short neutral hash of the instance: stable, different
// per target and parameters, and naming nothing.
func TestInstanceHashBinding(t *testing.T) {
	en := decoy()
	en.Name = "x-decoy-hash"
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	defer func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() }()
	var tg = target(t, "delivery:deploy/web/web")
	in, err := New(en, tg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r1, err := in.Resolve("a")
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := in.Resolve("b")
	h := r1.Steps[0].Args["value"].(map[string]any)["value"].(string)
	if !regexp.MustCompile(`^[0-9a-f]{10}$`).MatchString(h) {
		t.Fatalf("hash %q: want 10 hex digits", h)
	}
	if h2 := r2.Steps[0].Args["value"].(map[string]any)["value"].(string); h2 != h {
		t.Fatalf("hash differs by namespace: %s vs %s", h, h2)
	}
	if h != in.Hash() {
		t.Fatalf("binding %q, Hash() %q", h, in.Hash())
	}
	other, _ := New(en, target(t, "delivery:ds/agent/agent"), nil, nil)
	if other.Hash() == in.Hash() {
		t.Fatalf("two targets share a hash")
	}
}

// Footprint is the union of the resolved steps' footprints.
func TestInstanceFootprint(t *testing.T) {
	en, _ := Get("config-value-wrong")
	in, err := New(en, target(t, "config:deploy/web/web/READ_TIMEOUT"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	fp, err := in.Footprint("demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []action.Mark{{Kind: action.Changes, On: "deploy/web"}, {Kind: action.Rollout, On: "deploy/web"}} {
		if !slices.Contains(fp, want) {
			t.Errorf("footprint %v lacks %v", fp, want)
		}
	}
}
