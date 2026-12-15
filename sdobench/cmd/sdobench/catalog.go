package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/catalog"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// runCatalog implements `sdobench catalog export --pack DIR [--targets F] [--runs a.jsonl,b.jsonl] [--out F] [--html F]`:
// the viewer's bundle for one app, built offline from the pack's saved
// component map (DIR/targets.json) or --targets. `sdobench view` serves the same
// bundles live; export is for a file to attach or archive.
func runCatalog(args []string) int {
	if len(args) > 0 && args[0] == "stats" {
		return runCatalogStats(args[1:], os.Stdout)
	}
	if len(args) == 0 || args[0] != "export" {
		fmt.Fprintln(os.Stderr, "usage: sdobench catalog export --pack DIR --targets targets.json [--runs a.jsonl,...] [--seed N] [--out bundle.json] [--html page.html]")
		fmt.Fprintln(os.Stderr, "       sdobench catalog stats [--examples DIR] [--json]")
		return 2
	}
	fs := flag.NewFlagSet("catalog export", flag.ContinueOnError)
	packDir := fs.String("pack", "", "app pack directory")
	tpath := fs.String("targets", "", "component map (default: the pack's saved targets.json; none: no graph)")
	runs := fs.String("runs", "", "runs.jsonl files (comma-separated): noop runs give measured impact")
	seed := fs.Int64("seed", 1, "seed for composers that draw at random")
	out := fs.String("out", "", "write the bundle here instead of stdout")
	html := fs.String("html", "", "also write the viewer with the bundle inlined: one self-contained page")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *packDir == "" {
		fmt.Fprintln(os.Stderr, "catalog export: --pack is required")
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
	if *tpath == "" {
		*tpath = filepath.Join(pack.Dir, targets.SnapshotFile)
	}
	var m *targets.Map
	if mm, err := targets.LoadSnapshot(*tpath); err == nil {
		m = mm
	} else if !os.IsNotExist(err) {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	spec, err := journey.LoadSpec(pack.JourneysPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var recs []run.Record
	for _, f := range splitList(*runs) {
		rs, err := run.ReadRecords(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		recs = append(recs, rs...)
	}
	b, err := catalog.Build(catalog.Input{App: pack.Name, Map: m, Journeys: spec, EntryService: pack.Entry.Service,
		Entries: template.All(), Composites: composite.All(), Runs: recs, Seed: *seed, Now: time.Now()})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	data, _ := json.MarshalIndent(b, "", " ")
	data = append(data, '\n')
	if *out == "" {
		os.Stdout.Write(data)
	} else if err := os.WriteFile(*out, data, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *html != "" {
		page, err := catalog.HTML(b)
		if err == nil {
			err = os.WriteFile(*html, page, 0o644)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	fmt.Fprintf(os.Stderr, "%s: %d nodes, %d edges, %d templates, %d faults, %d composites, %d journeys\n",
		b.App, len(b.Graph.Nodes), len(b.Graph.Edges), len(b.Templates), len(b.Faults), len(b.Composites), len(b.Journeys))
	return 0
}

// runCatalogStats implements `sdobench catalog stats [--examples DIR] [--json]`:
// the benchmark's counts (generic templates, decoys, composites and conflict
// rules built into the binary; per app pack under DIR its fault and decoy
// families, composites, journeys, targets and release variants, and how its
// composites expand on its saved map), computed offline from the working tree.
func runCatalogStats(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("catalog stats", flag.ContinueOnError)
	examples := fs.String("examples", "examples", "directory whose subdirectories are app packs")
	asJSON := fs.Bool("json", false, "print the counts as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "catalog stats: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	st, err := catalog.ComputeStats(*examples)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *asJSON {
		data, _ := json.MarshalIndent(st, "", "  ")
		_, err = stdout.Write(append(data, '\n'))
	} else {
		err = catalog.WriteStats(stdout, st)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
