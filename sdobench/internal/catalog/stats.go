package catalog

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// StatsSchema versions the Stats JSON (`sdobench catalog stats --json`).
const StatsSchema = 1

// Stats are the benchmark's counts, computed offline from the generic
// templates and composites built into the binary and the app packs under one
// examples directory: what `sdobench catalog stats` prints.
type Stats struct {
	Schema  int          `json:"schema"`
	Generic GenericStats `json:"generic"`
	Packs   []PackStats  `json:"packs"` // sorted by name
	Totals  Totals       `json:"totals"`
}

// GenericStats counts the generic (app-independent) entries.
type GenericStats struct {
	FaultTemplates int `json:"fault_templates"` // role fault
	DecoyTemplates int `json:"decoy_templates"` // role decoy
	// Composites counts every generic composite entry: NamedComposites list
	// their members; DrawnComposites draw them from the pool (a composer).
	Composites      int `json:"composites"`
	NamedComposites int `json:"named_composites"`
	DrawnComposites int `json:"drawn_composites"`
	ConflictRules   int `json:"conflict_rules"`
}

// PackStats counts one app pack's own entries. A count the pack has no file
// for (no saved targets.json, no releases/) is nil; every pack has journeys.
type PackStats struct {
	Name            string `json:"name"`
	Dir             string `json:"dir"` // the pack directory as given (under the examples directory)
	FaultFamilies   int    `json:"fault_families"`
	DecoyFamilies   int    `json:"decoy_families"`
	Composites      int    `json:"composites"`
	NamedComposites int    `json:"named_composites"`
	Journeys        int    `json:"journeys"`
	Targets         *int   `json:"targets,omitempty"`
	Releases        *int   `json:"releases,omitempty"`
	// CompositeCheck is how the pack's own composites expand on its saved
	// component map (nil without targets.json).
	CompositeCheck *CompositeCheck `json:"composite_check,omitempty"`
}

// CompositeCheck is how a pack's own composites expand on its saved component
// map (targets.json), offline: Instances is how many composite instances they
// expand to, Unresolved how many entries expand to none; of the instances,
// ConflictFree pass every member and conflict check (composite.Instance.Check)
// and DistinctComponents have every fault member's root cause in a different
// component.
type CompositeCheck struct {
	Instances          int `json:"instances"`
	Unresolved         int `json:"unresolved"`
	ConflictFree       int `json:"conflict_free"`
	DistinctComponents int `json:"distinct_components"`
}

// Totals sums the packs, and the packs with the generic entries.
type Totals struct {
	Packs           int `json:"packs"`
	FaultFamilies   int `json:"fault_families"`   // over the packs
	DecoyFamilies   int `json:"decoy_families"`   // over the packs
	Composites      int `json:"composites"`       // over the packs
	NamedComposites int `json:"named_composites"` // over the packs
	Journeys        int `json:"journeys"`
	Targets         int `json:"targets"`
	Releases        int `json:"releases"`
	// AllFaultTemplates, AllDecoyTemplates and AllComposites add the generic
	// entries to the packs' own.
	AllFaultTemplates int `json:"all_fault_templates"`
	AllDecoyTemplates int `json:"all_decoy_templates"`
	AllComposites     int `json:"all_composites"`
	// CompositeCheck sums the packs' composite checks (packs with a saved map).
	CompositeCheck CompositeCheck `json:"composite_check"`
}

// ComputeStats counts the generic entries built into the binary and every app
// pack directly under examples (a directory with an app.yaml). It resets the
// template and composite registries to the built-in entries before each pack
// and again when done, so callers must not use them concurrently.
func ComputeStats(examples string) (*Stats, error) {
	defer resetRegistries()
	if err := resetRegistries(); err != nil {
		return nil, err
	}
	st := &Stats{Schema: StatsSchema, Packs: []PackStats{}}
	for _, en := range template.All() {
		if en.IsDecoy() {
			st.Generic.DecoyTemplates++
		} else {
			st.Generic.FaultTemplates++
		}
	}
	for _, en := range composite.All() {
		st.Generic.Composites++
		if en.ComposerName() == "named" {
			st.Generic.NamedComposites++
		} else {
			st.Generic.DrawnComposites++
		}
	}
	st.Generic.ConflictRules = len(composite.Rules())

	dirs, err := os.ReadDir(examples)
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		if !d.IsDir() || !hasManifest(filepath.Join(examples, d.Name())) {
			continue
		}
		ps, err := packStats(filepath.Join(examples, d.Name()))
		if err != nil {
			return nil, err
		}
		st.Packs = append(st.Packs, *ps)
	}
	sort.Slice(st.Packs, func(i, j int) bool { return st.Packs[i].Name < st.Packs[j].Name })

	t := &st.Totals
	t.Packs = len(st.Packs)
	for _, p := range st.Packs {
		t.FaultFamilies += p.FaultFamilies
		t.DecoyFamilies += p.DecoyFamilies
		t.Composites += p.Composites
		t.NamedComposites += p.NamedComposites
		t.Journeys += p.Journeys
		t.Targets += deref(p.Targets)
		t.Releases += deref(p.Releases)
		if c := p.CompositeCheck; c != nil {
			t.CompositeCheck.Instances += c.Instances
			t.CompositeCheck.Unresolved += c.Unresolved
			t.CompositeCheck.ConflictFree += c.ConflictFree
			t.CompositeCheck.DistinctComponents += c.DistinctComponents
		}
	}
	t.AllFaultTemplates = st.Generic.FaultTemplates + t.FaultFamilies
	t.AllDecoyTemplates = st.Generic.DecoyTemplates + t.DecoyFamilies
	t.AllComposites = st.Generic.Composites + t.Composites
	return st, nil
}

func resetRegistries() error {
	if err := template.Reset(nil); err != nil {
		return fmt.Errorf("generic templates: %w", err)
	}
	if err := composite.Reset(nil); err != nil {
		return fmt.Errorf("generic composites: %w", err)
	}
	return nil
}

func hasManifest(dir string) bool {
	for _, n := range []string{"app.yaml", "app.yml", "app.json"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			return true
		}
	}
	return false
}

// packStats loads one pack on the built-in entries and counts its own.
func packStats(dir string) (*PackStats, error) {
	if err := resetRegistries(); err != nil {
		return nil, err
	}
	pack, err := apppack.Load(dir)
	if err != nil {
		return nil, err
	}
	if err := template.LoadPack(dir, pack.Name); err != nil {
		return nil, err
	}
	if err := composite.LoadPack(dir, pack.Name); err != nil {
		return nil, err
	}
	ps := &PackStats{Name: pack.Name, Dir: dir}
	var own []*template.Entry
	for _, en := range template.All() {
		if en.App != pack.Name {
			continue
		}
		own = append(own, en)
		if en.IsDecoy() {
			ps.DecoyFamilies++
		} else {
			ps.FaultFamilies++
		}
	}
	var comps []*composite.Entry
	for _, en := range composite.All() {
		if en.App != pack.Name {
			continue
		}
		comps = append(comps, en)
		ps.Composites++
		if en.ComposerName() == "named" {
			ps.NamedComposites++
		}
	}
	spec, err := journey.LoadSpec(pack.JourneysPath)
	if err != nil {
		return nil, err
	}
	ps.Journeys = len(spec.Journeys)
	m, err := targets.LoadSnapshot(filepath.Join(dir, targets.SnapshotFile))
	switch {
	case err == nil:
		n := len(m.Targets)
		ps.Targets = &n
		ps.CompositeCheck = checkComposites(m, template.All(), comps)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	if n, ok, err := releaseVariants(filepath.Join(dir, "releases")); err != nil {
		return nil, err
	} else if ok {
		ps.Releases = &n
	}
	return ps, nil
}

// checkComposites expands a pack's composites on its saved map (the pool is
// every registered entry bound to the map, as the viewer and the suite do;
// seed 1 for composers that draw) and checks each instance.
func checkComposites(m *targets.Map, entries []*template.Entry, comps []*composite.Entry) *CompositeCheck {
	c := &CompositeCheck{}
	pool, _ := template.Expand(m, entries, nil)
	ns := m.Namespace
	for _, en := range comps {
		ins, _ := composite.Expand([]*composite.Entry{en}, pool, 1)
		if len(ins) == 0 {
			c.Unresolved++
			continue
		}
		for _, in := range ins {
			c.Instances++
			if in.Check(ns) == nil {
				c.ConflictFree++
			}
			if distinctComponents(in, ns) {
				c.DistinctComponents++
			}
		}
	}
	return c
}

// distinctComponents is true when every fault member's root cause names a
// different component (a member that does not resolve fails it).
func distinctComponents(in composite.Instance, ns string) bool {
	seen := map[string]bool{}
	for _, m := range in.Members {
		if m.Role != fault.RoleFault {
			continue
		}
		res, err := m.Instance.Resolve(ns)
		if err != nil || res.RootCause.Component == "" || seen[res.RootCause.Component] {
			return false
		}
		seen[res.RootCause.Component] = true
	}
	return len(seen) > 0
}

// releaseVariants counts the release variants of a pack: the directories
// under releases/ (ok is false when there is no releases/).
func releaseVariants(dir string) (int, bool, error) {
	es, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	n := 0
	for _, e := range es {
		if e.IsDir() {
			n++
		}
	}
	return n, true, nil
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// WriteStats prints st as plain text tables: the generic entries, one row per
// pack ("-" where the pack has no file for a count) and the totals.
func WriteStats(w io.Writer, st *Stats) error {
	g := st.Generic
	fmt.Fprintln(w, "Generic (built in)")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "  fault templates\t%d\n", g.FaultTemplates)
	fmt.Fprintf(tw, "  decoy templates\t%d\n", g.DecoyTemplates)
	fmt.Fprintf(tw, "  composites\t%d\t(%d named, %d drawn)\n", g.Composites, g.NamedComposites, g.DrawnComposites)
	fmt.Fprintf(tw, "  conflict rules\t%d\n", g.ConflictRules)
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "App packs")
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "pack\tfaults\tdecoys\tcomposites\tjourneys\ttargets\treleases\tcomposite instances\tconflict-free\tdistinct components\t")
	opt := func(p *int) string {
		if p == nil {
			return "-"
		}
		return strconv.Itoa(*p)
	}
	for _, p := range st.Packs {
		ci, cf, dc := "-", "-", "-"
		if c := p.CompositeCheck; c != nil {
			ci, cf, dc = strconv.Itoa(c.Instances), strconv.Itoa(c.ConflictFree), strconv.Itoa(c.DistinctComponents)
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t\n", p.Name, p.FaultFamilies, p.DecoyFamilies, p.Composites,
			p.Journeys, opt(p.Targets), opt(p.Releases), ci, cf, dc)
	}
	t := st.Totals
	fmt.Fprintf(tw, "total (%d)\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t\n", t.Packs, t.FaultFamilies, t.DecoyFamilies, t.Composites,
		t.Journeys, t.Targets, t.Releases, t.CompositeCheck.Instances, t.CompositeCheck.ConflictFree, t.CompositeCheck.DistinctComponents)
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "All (generic + packs)")
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "  fault templates\t%d\n", t.AllFaultTemplates)
	fmt.Fprintf(tw, "  decoy templates\t%d\n", t.AllDecoyTemplates)
	fmt.Fprintf(tw, "  composites\t%d\n", t.AllComposites)
	if err := tw.Flush(); err != nil {
		return err
	}
	if t.CompositeCheck.Unresolved > 0 {
		fmt.Fprintf(w, "\n%d pack composite(s) expand to no instance on their saved map.\n", t.CompositeCheck.Unresolved)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, strings.TrimSpace(`
Composite instances are each pack's own composites expanded on its saved targets.json; conflict-free
ones pass every member and conflict check; distinct components: every fault member's root cause is
in a different component.`))
	return nil
}
