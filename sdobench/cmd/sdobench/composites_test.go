package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

func poolForCLI(t *testing.T) []template.Instance {
	t.Helper()
	tgs := []targets.Target{
		{ID: "config:deploy/api/api/TIMEOUT", Kind: "config", Attrs: map[string]any{"workload": "deploy/api", "container": "api", "name": "TIMEOUT", "source": "literal", "via": "env", "looks_like": "duration"}},
		{ID: "delivery:deploy/worker/worker", Kind: "delivery", Attrs: map[string]any{"holds_data": false, "pod_selector": "app=worker", "workload": "deploy/worker", "container": "worker", "image": "x:1"}},
	}
	var out []template.Instance
	for _, n := range []string{"config-value-wrong", "decoy-image-rebuilt"} {
		en, _ := template.Get(n)
		for _, tg := range tgs {
			if en.Matches(tg) {
				in, err := template.New(en, tg, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, in)
			}
		}
	}
	if len(out) != 2 {
		t.Fatalf("pool %d", len(out))
	}
	return out
}

// Decoys run alone only when named; "none" runs no single instance.
func TestFilterInstancesLeavesDecoysOut(t *testing.T) {
	p := poolForCLI(t)
	def, _ := filterInstances(p, nil)
	if len(def) != 1 || def[0].Template != "config-value-wrong" {
		t.Fatalf("default %v", def)
	}
	named, _ := filterInstances(p, []string{"decoy-image-rebuilt"})
	if len(named) != 1 || named[0].Template != "decoy-image-rebuilt" {
		t.Fatalf("named %v", named)
	}
	if none, _ := filterInstances(p, []string{"none"}); len(none) != 0 {
		t.Fatalf("none %v", none)
	}
}

// Composite jobs carry their instance JSON (for workers and in-flight
// markers), get a cache key of their own and rebuild on a worker.
func TestCompositeJobsAndKey(t *testing.T) {
	en, ok := composite.Get("config-change-plus-image-decoy")
	if !ok {
		t.Fatal("no seed composite")
	}
	ins, skipped := composite.Compose(en, poolForCLI(t), 1)
	if len(ins) != 1 {
		t.Fatalf("composed %d, skipped %v", len(ins), skipped)
	}
	jobs, err := compositeJobs(ins, []string{"noop", "rollback"}, 2, action.App{})
	if err != nil || len(jobs) != 4 {
		t.Fatalf("%v %d", err, len(jobs))
	}
	j := jobs[0]
	if !composite.IsSpec(j.Spec) || j.Template != "config-change-plus-image-decoy" || !strings.HasPrefix(j.Fault, "config-change-plus-image-decoy[") {
		t.Fatalf("job %+v", j)
	}
	key := cacheKey(j, "shop@x", 20)
	if key == "" || !strings.Contains(key, "composite=") || key != cacheKey(jobs[1], "shop@x", 20) {
		t.Fatalf("key %q", key)
	}
	f, err := workerFault(j.ToWorker(), action.App{}, map[string]*byID{})
	if err != nil || f.Name() != j.Fault {
		t.Fatalf("worker rebuild: %v %v", err, f)
	}
	// A suite keeps what it composed, so a resumed suite runs the same ones.
	dir := t.TempDir()
	got, err := suiteComposites("", "config-change-plus-image-decoy", 1, poolForCLI(t), dir, "shop")
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %d", err, len(got))
	}
	b, _ := os.ReadFile(filepath.Join(dir, "composites.json"))
	var cf compositeFile
	if json.Unmarshal(b, &cf) != nil || len(cf.Composites) != 1 {
		t.Fatalf("saved %s", b)
	}
	var _ run.Job
}

func TestCompositeExpansionWritesCanonicalIDs(t *testing.T) {
	en, ok := composite.Get("config-change-plus-image-decoy")
	if !ok {
		t.Fatal("no seed composite")
	}
	ins, skipped := composite.Compose(en, poolForCLI(t), 1)
	if len(ins) != 1 {
		t.Fatalf("composed %d, skipped %v", len(ins), skipped)
	}
	f := expandedComposites(ins, skipped)
	path := filepath.Join(t.TempDir(), "mixed.json")
	write := func() {
		t.Helper()
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write()
	id := ins[0].ID()
	if len(f.IDs) != 1 || f.IDs[0] != id {
		t.Fatalf("index %v, want [%s]", f.IDs, id)
	}
	if got, err := pickComposite(path, id); err != nil || got.ID() != id {
		t.Fatalf("pickComposite(%q) = %q, %v", id, got.ID(), err)
	}
	f.IDs[0] = "wrong"
	write()
	if _, err := pickComposite(path, id); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("stale index accepted: %v", err)
	}
}

// --arg key=number overrides an entry's composer args; bad values and args
// that make the entry invalid are refused.
func TestComposerArgs(t *testing.T) {
	a := composerArgs{}
	for _, v := range []string{"decoy=1", "stagger_max=180"} {
		if err := a.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"decoy", "=1", "decoy=yes"} {
		if err := (composerArgs{}).Set(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	en, _ := composite.Get("random-faults-staggered")
	got, err := en.WithArgs(a)
	if err != nil {
		t.Fatal(err)
	}
	if o := composite.DrawOptionsOf(got); !o.Decoy || o.StaggerMax.Seconds() != 180 || o.StaggerMin.Seconds() != 60 || !o.Mask {
		t.Errorf("options %+v", o)
	}
	if o := composite.DrawOptionsOf(en); o.Decoy {
		t.Error("the registered entry changed")
	}
	if _, err := en.WithArgs(map[string]float64{"stagger_min": 300}); err == nil {
		t.Error("stagger_min above stagger_max accepted")
	}
}
