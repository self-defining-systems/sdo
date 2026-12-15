package catalog

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// entryFiles counts the entry files (yaml, yml, json) directly in dir.
func entryFiles(t *testing.T, dir string) int {
	t.Helper()
	es, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range es {
		if ext := filepath.Ext(e.Name()); !e.IsDir() && (ext == ".yaml" || ext == ".yml" || ext == ".json") {
			n++
		}
	}
	return n
}

// The counts agree with the files in the working tree: one generic entry per
// file in templates/ and composites/, one rule per file in
// composites/conflicts/, and per pack one family per file in faults/, one
// composite per file in composites/ and one release variant per directory in
// releases/. Packs are sorted and the totals add up.
func TestStatsCountTheWorkingTree(t *testing.T) {
	st, err := ComputeStats("../../examples")
	if err != nil {
		t.Fatal(err)
	}
	g := st.Generic
	if got, want := g.FaultTemplates+g.DecoyTemplates, entryFiles(t, "../../templates"); got != want || g.DecoyTemplates == 0 {
		t.Errorf("generic templates %d (%d decoys), files %d", got, g.DecoyTemplates, want)
	}
	if want := entryFiles(t, "../../composites"); g.Composites != want || g.NamedComposites+g.DrawnComposites != want {
		t.Errorf("generic composites %+v, files %d", g, want)
	}
	if want := entryFiles(t, "../../composites/conflicts"); g.ConflictRules != want || want == 0 {
		t.Errorf("conflict rules %d, files %d", g.ConflictRules, want)
	}
	if len(st.Packs) == 0 || !slices.IsSortedFunc(st.Packs, func(a, b PackStats) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatalf("packs not sorted: %v", st.Packs)
	}
	var faults, comps int
	for _, p := range st.Packs {
		if want := entryFiles(t, filepath.Join(p.Dir, "faults")); p.FaultFamilies+p.DecoyFamilies != want {
			t.Errorf("%s: %d families, %d files", p.Name, p.FaultFamilies+p.DecoyFamilies, want)
		}
		if want := entryFiles(t, filepath.Join(p.Dir, "composites")); p.Composites != want {
			t.Errorf("%s: %d composites, %d files", p.Name, p.Composites, want)
		}
		if es, err := os.ReadDir(filepath.Join(p.Dir, "releases")); err == nil {
			dirs := 0
			for _, e := range es {
				if e.IsDir() {
					dirs++
				}
			}
			if p.Releases == nil || *p.Releases != dirs {
				t.Errorf("%s: releases %v, %d directories", p.Name, p.Releases, dirs)
			}
		} else if p.Releases != nil {
			t.Errorf("%s: releases %d without releases/", p.Name, *p.Releases)
		}
		if _, err := os.Stat(filepath.Join(p.Dir, "targets.json")); (err == nil) != (p.Targets != nil) || (p.Targets != nil) != (p.CompositeCheck != nil) {
			t.Errorf("%s: targets %v, composite check %v, targets.json present %v", p.Name, p.Targets, p.CompositeCheck, err == nil)
		}
		if c := p.CompositeCheck; c != nil && (c.ConflictFree > c.Instances || c.DistinctComponents > c.Instances) {
			t.Errorf("%s: composite check %+v", p.Name, *c)
		}
		faults += p.FaultFamilies
		comps += p.Composites
	}
	tt := st.Totals
	if tt.Packs != len(st.Packs) || tt.FaultFamilies != faults || tt.Composites != comps ||
		tt.AllFaultTemplates != g.FaultTemplates+faults || tt.AllComposites != g.Composites+comps {
		t.Errorf("totals %+v", tt)
	}
	// The registries are left with only the built-in entries.
	for _, en := range template.All() {
		if en.App != "" {
			t.Fatalf("template %s of pack %s left registered", en.Name, en.App)
		}
	}
	for _, en := range composite.All() {
		if en.App != "" {
			t.Fatalf("composite %s of pack %s left registered", en.Name, en.App)
		}
	}
}

// copyPack copies a pack's manifest, scripts, journeys and entries into dir
// under a new name, and nothing else (no targets.json).
func copyPack(t *testing.T, from, dir, name string) {
	t.Helper()
	manifest, err := os.ReadFile(filepath.Join(from, "app.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(manifest), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "name:") {
			lines[i] = "name: " + name
		}
	}
	write(t, filepath.Join(dir, "app.yaml"), strings.Join(lines, "\n"))
	for _, sub := range []string{".", "faults", "composites"} {
		es, _ := os.ReadDir(filepath.Join(from, sub))
		for _, e := range es {
			if e.IsDir() || e.Name() == "app.yaml" || e.Name() == "targets.json" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(from, sub, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			info, err := e.Info()
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, sub, e.Name()), string(data))
			if err := os.Chmod(filepath.Join(dir, sub, e.Name()), info.Mode().Perm()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A pack without a saved map or releases/ has no counts for them (nil, "-");
// releases count directories only; a directory without a manifest is not a
// pack; the JSON and the table carry the same counts.
func TestStatsOptionalCountsAndOutput(t *testing.T) {
	ex := t.TempDir()
	copyPack(t, "../../examples/shop", filepath.Join(ex, "synthetic-b"), "synthetic-b")
	copyPack(t, "../../examples/shop", filepath.Join(ex, "synthetic-a"), "synthetic-a")
	for _, d := range []string{"releases/1.0", "releases/2.0"} {
		if err := os.MkdirAll(filepath.Join(ex, "synthetic-b", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(ex, "synthetic-b", "releases", "variant.sh"), "#!/bin/sh\n")
	write(t, filepath.Join(ex, "not-a-pack", "README.md"), "notes\n")

	st, err := ComputeStats(ex)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Packs) != 2 || st.Packs[0].Name != "synthetic-a" || st.Packs[1].Name != "synthetic-b" {
		t.Fatalf("packs %+v", st.Packs)
	}
	a, b := st.Packs[0], st.Packs[1]
	if a.Journeys == 0 || a.Targets != nil || a.Releases != nil || a.CompositeCheck != nil {
		t.Errorf("synthetic-a has no map or releases: %+v", a)
	}
	if b.Journeys != a.Journeys || b.Releases == nil || *b.Releases != 2 || b.Targets != nil {
		t.Errorf("synthetic-b: %+v", b)
	}
	if a.FaultFamilies != b.FaultFamilies || a.FaultFamilies == 0 || a.Composites != b.Composites {
		t.Errorf("the same entries counted differently: %+v %+v", a, b)
	}
	if st.Totals.Releases != 2 || st.Totals.Journeys != 2*b.Journeys || st.Totals.FaultFamilies != 2*a.FaultFamilies {
		t.Errorf("totals %+v", st.Totals)
	}

	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var back Stats
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.Schema != StatsSchema || len(back.Packs) != 2 || back.Totals != st.Totals || back.Generic != st.Generic {
		t.Fatalf("JSON round trip: %s", data)
	}
	var raw struct {
		Packs []map[string]any `json:"packs"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"targets", "releases", "composite_check"} {
		if _, ok := raw.Packs[0][k]; ok {
			t.Errorf("synthetic-a JSON has %q, which it has no file for", k)
		}
	}

	var out bytes.Buffer
	if err := WriteStats(&out, st); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"fault templates", "conflict rules", "synthetic-a", "synthetic-b", "total (2)"} {
		if !strings.Contains(text, want) {
			t.Errorf("table lacks %q:\n%s", want, text)
		}
	}
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, "synthetic-a") && !strings.Contains(l, " - ") {
			t.Errorf("synthetic-a row shows no missing counts: %q", l)
		}
	}
}
