package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// The committed smoke definition loads, names packs that exist and fault IDs
// whose templates exist, and its pairs build suite jobs (screen first).
func TestSmokeDefinitionIsValid(t *testing.T) {
	root := filepath.Join("..", "..")
	def, err := loadSmoke(filepath.Join(root, "suites", "smoke.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	prefixes := map[string]bool{}
	for _, a := range def.Apps {
		if prefixes[a.Prefix] {
			t.Fatalf("prefix %s used twice", a.Prefix)
		}
		prefixes[a.Prefix] = true
		pack, err := apppack.Load(filepath.Join(root, a.Pack))
		if err != nil {
			t.Fatalf("%s: %v", a.Name, err)
		}
		if pack.Images == "" {
			t.Errorf("%s: no images script; host setup cannot prepare it", a.Name)
		}
		if err := loadEntries(pack); err != nil {
			t.Fatal(err)
		}
		pairs, err := parsePairs(a.pairs())
		if err != nil {
			t.Fatalf("%s: %v", a.Name, err)
		}
		jobs, err := idJobs(run.Jobs(pairs, 1), appOf(pack), true, false)
		if err != nil {
			t.Fatalf("%s: %v", a.Name, err)
		}
		if len(jobs) == 0 || !jobs[0].Screen {
			t.Fatalf("%s: no screening job first", a.Name)
		}
		if a.LanePods < 1 {
			t.Errorf("%s: lane_pods must be set", a.Name)
		}
		for _, f := range a.Faults {
			if strings.Count(strings.Join(f.Operators, ","), "noop") < 1 {
				t.Errorf("%s %s: no noop baseline", a.Name, f.ID)
			}
		}
	}
}
