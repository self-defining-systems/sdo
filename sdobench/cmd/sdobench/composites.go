package main

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// compositeFile is the output of `sdobench composites expand`.
type compositeFile struct {
	IDs        []string             `json:"composite_ids"`
	Composites []composite.Instance `json:"composites"`
	Skipped    []composite.Skipped  `json:"skipped,omitempty"`
}

func expandedComposites(ins []composite.Instance, skipped []composite.Skipped) compositeFile {
	ids := make([]string, len(ins))
	for i, in := range ins {
		ids[i] = in.ID()
	}
	return compositeFile{IDs: ids, Composites: ins, Skipped: skipped}
}

// runComposites implements `sdobench composites list|expand`.
func runComposites(args []string) int {
	if len(args) == 0 || (args[0] != "list" && args[0] != "expand") {
		fmt.Fprintln(os.Stderr, "usage: sdobench composites list [--pack DIR] | sdobench composites expand --instances i.json [--pack DIR] [--names a,b] [--seed N] [--arg k=v ...] [--out c.json]")
		return 2
	}
	fs := flag.NewFlagSet("composites", flag.ContinueOnError)
	packDir := fs.String("pack", "", "app pack directory (default: the built-in shop)")
	instFile := fs.String("instances", "", "expand: the instances to choose members from (from `sdobench instances`)")
	names := fs.String("names", "all", "expand: composite entries (comma-separated, or all)")
	seed := fs.Int64("seed", 1, "expand: seed for composers that draw at random")
	out := fs.String("out", "", "expand: write the composites here (default stdout)")
	cargs := composerArgs{}
	fs.Var(cargs, "arg", "expand: override a composer arg of every named entry, `key=number` (repeatable; e.g. decoy=1, stagger_max=180)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	pack, err := loadPack(*packDir)
	if err == nil {
		err = loadEntries(pack)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if args[0] == "list" {
		fmt.Println("composers:")
		for _, c := range composite.Composers() {
			fmt.Printf("  %-8s %s\n", c.Name(), c.Describe())
		}
		fmt.Println("conflict rules:")
		for _, r := range composite.Rules() {
			fmt.Printf("  %-26s %s x %s: %s\n", r.Name, r.A, r.B, r.Why)
		}
		fmt.Println("composites:")
		for _, en := range composite.All() {
			var ms []string
			for _, m := range en.Members {
				t := strings.Join(m.Templates(), "|")
				if m.After != "" {
					t += " after " + m.After
				}
				if m.AfterActive != "" {
					t += " after " + m.AfterActive + " is in effect"
				}
				ms = append(ms, m.Name+"="+t)
			}
			app := "generic"
			if en.App != "" {
				app = en.App
			}
			fmt.Printf("  %s (%s, %s): %s\n", en.Name, app, en.ComposerName(), strings.Join(ms, "; "))
		}
		return 0
	}
	if *instFile == "" {
		fmt.Fprintln(os.Stderr, "composites expand: --instances is required")
		return 2
	}
	pool, err := readInstances(*instFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	entries, err := compositeEntries(*names)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	for i, en := range entries {
		if entries[i], err = en.WithArgs(cargs); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	ins, skipped := composite.Expand(entries, pool, *seed)
	composite.NameProblems(ins, packName(pack))
	b, _ := json.MarshalIndent(expandedComposites(ins, skipped), "", "  ")
	if *out == "" {
		fmt.Println(string(b))
	} else if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "composites: %d composed, %d entries skipped\n", len(ins), len(skipped))
	for _, s := range skipped {
		fmt.Fprintf(os.Stderr, "  skipped %s: %s\n", s.Composite, s.Reason)
	}
	return 0
}

// composerArgs collects repeated --arg key=number flags.
type composerArgs map[string]float64

func (a composerArgs) String() string { return fmt.Sprint(map[string]float64(a)) }
func (a composerArgs) Set(v string) error {
	k, x, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("want key=number, got %q", v)
	}
	f, err := strconv.ParseFloat(x, 64)
	if err != nil {
		return fmt.Errorf("%s: %w", k, err)
	}
	a[k] = f
	return nil
}

// packName is the pack's name, or the built-in shop's.
func packName(p *apppack.Pack) string {
	if p == nil {
		return "shop"
	}
	return p.Name
}

// compositeEntries resolves "all" or a list of composite names; "all" is
// the generic entries plus the loaded pack's.
func compositeEntries(names string) ([]*composite.Entry, error) {
	if names == "" || names == "all" {
		return composite.All(), nil
	}
	var out []*composite.Entry
	for _, n := range splitList(names) {
		en, ok := composite.Get(n)
		if !ok {
			return nil, fmt.Errorf("unknown composite %q (sdobench composites list)", n)
		}
		out = append(out, en)
	}
	return out, nil
}

// suiteComposites returns the composites a suite runs: from a file, or
// composed from the pool (kept in dir/composites.json, so a resumed suite
// runs the same ones).
func suiteComposites(file, names string, seed int64, pool []template.Instance, dir, app string) ([]composite.Instance, error) {
	if file != "" && names != "" {
		return nil, fmt.Errorf("use --composites or --composites-file, not both")
	}
	saved := filepath.Join(dir, "composites.json")
	switch {
	case file != "":
		return readComposites(file)
	case names == "":
		return nil, nil
	case fileExists(saved):
		fmt.Fprintf(os.Stderr, "suite: using the composites composed earlier (%s)\n", saved)
		return readComposites(saved)
	}
	entries, err := compositeEntries(names)
	if err != nil {
		return nil, err
	}
	ins, skipped := composite.Expand(entries, pool, seed)
	composite.NameProblems(ins, app)
	for _, s := range skipped {
		fmt.Fprintf(os.Stderr, "suite: composite %s skipped: %s\n", s.Composite, s.Reason)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	b, _ := json.MarshalIndent(expandedComposites(ins, skipped), "", "  ")
	return ins, os.WriteFile(saved, append(b, '\n'), 0o644)
}

// pickComposite selects exactly one instance from a checked composite file.
func pickComposite(path, id string) (composite.Instance, error) {
	ins, err := readComposites(path)
	if err != nil {
		return composite.Instance{}, err
	}
	var picked []composite.Instance
	for _, in := range ins {
		if id == "" || in.ID() == id {
			picked = append(picked, in)
		}
	}
	if len(picked) != 1 {
		return composite.Instance{}, fmt.Errorf("%s: %d composites match %q (give --composite ID)", path, len(picked), id)
	}
	return picked[0], nil
}

// readComposites reads a composites file and checks every composite.
func readComposites(path string) ([]composite.Instance, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f compositeFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.IDs != nil && len(f.IDs) != len(f.Composites) {
		return nil, fmt.Errorf("%s: composite_ids index length does not match composites", path)
	}
	for i, in := range f.Composites {
		if f.IDs != nil && f.IDs[i] != in.ID() {
			return nil, fmt.Errorf("%s: composite_ids entry %q does not match %q", path, f.IDs[i], in.ID())
		}
		if err := in.Check("check"); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", path, in.ID(), err)
		}
	}
	return f.Composites, nil
}

// compositeJobs builds the jobs of composite instances: every composite with
// every operator, repeated; no screening (a composite is run as it is).
func compositeJobs(ins []composite.Instance, ops []string, repeats int, app action.App) ([]run.Job, error) {
	var faults []fault.Fault
	var names []string
	specs, shareds := map[string][]byte{}, map[string][]string{}
	for _, in := range ins {
		f, err := composite.AsFault(in, app)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", in.ID(), err)
		}
		faults, names = append(faults, f), append(names, in.Composite)
		specs[f.Name()], _ = json.Marshal(in)
		var shared []string
		for _, m := range in.Members {
			en, _ := template.Get(m.Instance.Template)
			for _, s := range sharedOf(en) {
				if !contains(shared, s) {
					shared = append(shared, s)
				}
			}
		}
		shareds[f.Name()] = shared
	}
	jobs := run.InstanceJobs(faults, names, ops, repeats)
	for i := range jobs {
		jobs[i].Spec, jobs[i].Shared = specs[jobs[i].Fault], shareds[jobs[i].Fault]
	}
	return jobs, nil
}

// compositeKey names a composite for the baseline cache: the composite entry
// and every member's template entry (hashed) and the instance JSON.
func compositeKey(j run.Job, version string, rate float64) string {
	var in composite.Instance
	if json.Unmarshal(j.Spec, &in) != nil {
		return ""
	}
	h := sha256.New()
	en, ok := composite.Get(in.Composite)
	if !ok {
		return ""
	}
	b, _ := json.Marshal(en)
	h.Write(b)
	for _, m := range in.Members {
		t, ok := template.Get(m.Instance.Template)
		if !ok {
			return ""
		}
		b, _ := json.Marshal(withoutTriggers(t))
		h.Write(b)
	}
	h.Write(j.Spec)
	return fmt.Sprintf("measure=%d pack=%s composite=%x id=%s rate=%g", run.MeasureVersion, version, h.Sum(nil)[:8], j.Fault, rate)
}
