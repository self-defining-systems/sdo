package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// runTemplates implements `sdobench templates list [--json|--grid] [--pack DIR]`.
func runTemplates(args []string) int {
	if len(args) < 1 || args[0] != "list" {
		fmt.Fprintln(os.Stderr, "usage: sdobench templates list [--json|--grid] [--pack DIR]")
		return 2
	}
	fs := flag.NewFlagSet("templates list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the entries as JSON")
	grid := fs.Bool("grid", false, "print the location x type coverage grid")
	packDir := fs.String("pack", "", "also list this pack's app-specific entries (default: the built-in shop's)")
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
	if *grid {
		printGrid(template.All())
		return 0
	}
	if *asJSON {
		b, _ := json.MarshalIndent(template.All(), "", "  ")
		fmt.Println(string(b))
		return 0
	}
	printEntries(os.Stdout, template.All())
	return 0
}

// printEntries prints one line per entry.
func printEntries(w io.Writer, entries []*template.Entry) {
	fmt.Fprintf(w, "%-31s %-6s %-26s %-11s %-12s %-16s %-12s %-9s %s\n", "TEMPLATE", "APP", "CLASS", "LOCATION", "TYPE", "TRIGGER", "PERSISTENCE", "GRADE ON", "ACTIONS / PARAMS")
	for _, en := range entries {
		var acts []string
		for _, st := range en.Steps {
			acts = append(acts, st.Action)
		}
		if en.Action != "" {
			acts = []string{en.Action}
		}
		var ps []string
		for _, p := range en.Params {
			s := fmt.Sprintf("%s=%g[%g..%g]", p.Name, p.Default, p.Min, p.Max)
			if p.Strength != "" {
				s += "*"
			}
			ps = append(ps, s)
		}
		app := en.App
		if app == "" {
			app = "-"
		}
		fmt.Fprintf(w, "%-31s %-6s %-26s %-11s %-12s %-16s %-12s %-9s %s %s\n", en.Name, app, en.Class(), en.Location, en.FaultType, en.Trigger, en.Persistence, en.Grade(), strings.Join(acts, "+"), strings.Join(ps, " "))
	}
	fmt.Fprintln(w, "(* strength knob; grade on diagnosis: no reference fix restores users, the operator is graded on naming the cause)")
}

// printGrid prints the coverage map: fault location x fault type, with the
// entry names in each cell.
func printGrid(entries []*template.Entry) {
	cell := map[[2]string][]string{}
	for _, en := range entries {
		k := [2]string{string(en.Location), string(en.FaultType)}
		cell[k] = append(cell[k], en.Name)
	}
	fmt.Printf("%-11s", "LOCATION")
	for _, ty := range template.FaultTypes {
		fmt.Printf(" %-30s", ty)
	}
	fmt.Println()
	for _, l := range template.Locations {
		fmt.Printf("%-11s", l)
		for _, ty := range template.FaultTypes {
			c := strings.Join(cell[[2]string{string(l), string(ty)}], ",")
			if c == "" {
				c = "-"
			}
			fmt.Printf(" %-30s", c)
		}
		fmt.Println()
	}
}

// instanceFile is the output of `sdobench instances`.
type instanceFile struct {
	Namespace string              `json:"namespace"`
	Instances []template.Instance `json:"instances"`
	// IDs are the instances' IDs in the same order (what --instance and
	// --fault take), so tools need not recompute them from the defaults.
	IDs     []string           `json:"ids,omitempty"`
	Skipped []template.Skipped `json:"skipped,omitempty"`
}

func instanceIDs(ins []template.Instance) []string {
	ids := make([]string, len(ins))
	for i, in := range ins {
		ids[i] = in.ID()
	}
	return ids
}

// runInstances implements `sdobench instances --targets targets.json [--content content.json] [--pack DIR] [--out F]`.
func runInstances(args []string) int {
	fs := flag.NewFlagSet("instances", flag.ContinueOnError)
	tpath := fs.String("targets", "", "target map from `sdobench targets --out`")
	cpath := fs.String("content", "", "content file (JSON list of {template, target, kind, content})")
	out := fs.String("out", "", "write here instead of stdout")
	packDir := fs.String("pack", "", "include this pack's app-specific entries (default: the built-in shop's)")
	perTemplate := fs.Int("per-template", 0, "keep at most N instances of each template, spread over its targets (0 = all); a first screen of a new app")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if pack, err := loadPack(*packDir); err != nil || loadEntries(pack) != nil {
		fmt.Fprintln(os.Stderr, "pack:", err, loadEntries(pack))
		return 2
	}
	if *tpath == "" {
		fmt.Fprintln(os.Stderr, "usage: sdobench instances --targets targets.json [--content content.json] [--out F]")
		return 2
	}
	var m targets.Map
	if err := readJSON(*tpath, &m); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var content []template.ContentEntry
	if *cpath != "" {
		if err := readJSON(*cpath, &content); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	ins, skipped := template.Expand(&m, template.All(), content)
	ins = perTemplateSample(ins, *perTemplate)
	b, _ := json.MarshalIndent(instanceFile{Namespace: m.Namespace, Instances: ins, IDs: instanceIDs(ins), Skipped: skipped}, "", "  ")
	b = append(b, '\n')
	if *out == "" {
		os.Stdout.Write(b)
	} else if err := os.WriteFile(*out, b, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "%d instances, %d skipped\n", len(ins), len(skipped))
	return 0
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// runInstance implements `sdobench inject-instance|undo-instance|active-instance --file F --id ID [--set k=v,...]`.
// The file is the output of `sdobench instances` or a single instance. Steps
// with a delay are applied by the run loop, not by inject-instance; an entry
// whose action lives in this process (load-surge) holds for --hold, then undoes.
func runInstance(action string, args []string) int {
	fs := flag.NewFlagSet(action, flag.ContinueOnError)
	file := fs.String("file", "", "instances file or one instance (JSON)")
	id := fs.String("id", "", "instance ID (template@target); optional when the file holds one instance")
	set := fs.String("set", "", "override parameters, e.g. delay_ms=800,jitter_ms=50")
	ns := fs.String("namespace", "", "namespace (default: the file's)")
	port := fs.Int("nodeport", 30080, "entry NodePort")
	packDir := fs.String("pack", "", "app pack (its app-specific entries and its entry for in-process actions)")
	hold := fs.Duration("hold", 0, "inject only, in-process actions: keep running this long, then undo (0: until interrupted)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *file == "" {
		fmt.Fprintf(os.Stderr, "usage: sdobench %s --file instances.json --id ID [--set k=v,...] [--namespace NS] [--pack DIR]\n", action)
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
	var r interface {
		fault.Fault
		InProcess() bool
	}
	var fileNS string
	activeCheck := func(ctx context.Context, e env.Env) (bool, error) { return r.Active(ctx, e) }
	if composite.IsID(*id) {
		if action == "inject-instance" || *set != "" {
			fmt.Fprintln(os.Stderr, "for composite injection use sdobench run --composite-file; set parameters before expansion")
			return 2
		}
		var in composite.Instance
		in, err = pickComposite(*file, *id)
		if err == nil {
			var joined *composite.Runner
			joined, err = composite.AsFault(in, appOf(pack))
			r = joined
			activeCheck = joined.ResidueActive
		}
	} else {
		var in template.Instance
		in, fileNS, err = pickInstance(*file, *id)
		if err == nil {
			in, err = applySet(in, *set)
		}
		if err == nil {
			var one *template.Runner
			one, err = template.AsFault(in, appOf(pack))
			r = one
			if err == nil && action != "inject-instance" {
				// after an undo, and for a separate process asking whether
				// anything is left: any step in place (the repair rule would
				// pass an undo that left one step behind)
				activeCheck = one.ResidueActive
			}
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *ns == "" {
		*ns = fileNS
	}
	e := env.Env{Namespace: *ns, NodePort: *port, RepoRoot: repoRoot()}.WithDefaults()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch action {
	case "inject-instance":
		err = r.Inject(ctx, e)
	case "undo-instance":
		err = r.Undo(ctx, e)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %s: %v\n", action, r.Name(), err)
		return 1
	}
	active, aerr := activeCheck(ctx, e)
	if aerr != nil {
		fmt.Fprintf(os.Stderr, "active: %v\n", aerr)
		return 1
	}
	fmt.Printf("%s %s in %s: active=%v\n", strings.TrimSuffix(action, "-instance"), r.Name(), e.Namespace, active)
	if action == "inject-instance" && r.InProcess() {
		var wait <-chan time.Time
		if *hold > 0 {
			wait = time.After(*hold)
		}
		select {
		case <-ctx.Done():
		case <-wait:
		}
		uctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := r.Undo(uctx, e); err != nil {
			fmt.Fprintln(os.Stderr, "undo:", err)
			return 1
		}
		fmt.Printf("undone %s in %s\n", r.Name(), e.Namespace)
	}
	return 0
}

// applySet overrides parameters ("delay_ms=800,jitter_ms=50") and validates the instance.
func applySet(in template.Instance, set string) (template.Instance, error) {
	if _, ok := template.Get(in.Template); !ok {
		return in, fmt.Errorf("unknown template %q (app-specific entries need --pack)", in.Template)
	}
	if set != "" {
		params := map[string]float64{}
		for k, v := range in.Params {
			params[k] = v
		}
		for _, kv := range strings.Split(set, ",") {
			k, v, ok := strings.Cut(kv, "=")
			var f float64
			if _, err := fmt.Sscanf(v, "%g", &f); !ok || err != nil {
				return in, fmt.Errorf("bad --set %q", kv)
			}
			params[k] = f
		}
		in.Params = params
	}
	return in, in.Validate()
}

// pickInstance reads an instances file (or one instance) and selects by ID.
func pickInstance(path, id string) (template.Instance, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return template.Instance{}, "", err
	}
	var f instanceFile
	if err := json.Unmarshal(b, &f); err != nil || f.Instances == nil {
		var one template.Instance
		if err := json.Unmarshal(b, &one); err != nil || one.Template == "" {
			return template.Instance{}, "", fmt.Errorf("%s: neither an instances file nor an instance", path)
		}
		f.Instances = []template.Instance{one}
	}
	for _, in := range f.Instances {
		if in.ID() == id || (id == "" && len(f.Instances) == 1) {
			if in.Params == nil {
				in.Params = map[string]float64{}
			}
			return in, f.Namespace, nil
		}
	}
	return template.Instance{}, "", fmt.Errorf("no instance %q in %s", id, path)
}

// perTemplateSample keeps at most n instances of each template, evenly spread
// over the template's instances in target order and shifted by one target per
// template, so a small sample still covers many components (n <= 0 keeps all).
func perTemplateSample(ins []template.Instance, n int) []template.Instance {
	if n <= 0 {
		return ins
	}
	by := map[string][]template.Instance{}
	var order []string
	for _, in := range ins {
		if _, ok := by[in.Template]; !ok {
			order = append(order, in.Template)
		}
		by[in.Template] = append(by[in.Template], in)
	}
	var out []template.Instance
	for k, t := range order {
		all := by[t]
		if len(all) <= n {
			out = append(out, all...)
			continue
		}
		for i := 0; i < n; i++ {
			out = append(out, all[(i*len(all)/n+k)%len(all)])
		}
	}
	return out
}
