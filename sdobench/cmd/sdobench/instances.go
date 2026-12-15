package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// splitList splits "a,b" and drops empty items.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseOperators checks a comma-separated operator list.
func parseOperators(s string) ([]string, error) {
	ops := splitList(s)
	if len(ops) == 0 {
		return nil, fmt.Errorf("--operators is empty")
	}
	for _, o := range ops {
		if _, ok := operator.Get(o); !ok {
			return nil, fmt.Errorf("unknown operator %q", o)
		}
	}
	return ops, nil
}

// filterInstances keeps the instances of the named templates. With no names
// it keeps every fault and leaves decoys out (a decoy runs alone only when
// named, for its admission check); "none" keeps nothing.
func filterInstances(ins []template.Instance, names []string) ([]template.Instance, error) {
	if len(names) == 1 && names[0] == "none" {
		return nil, nil
	}
	for _, n := range names {
		if _, ok := template.Get(n); !ok {
			return nil, fmt.Errorf("unknown template %q", n)
		}
	}
	if len(names) == 0 {
		var out []template.Instance
		for _, in := range ins {
			if en, ok := template.Get(in.Template); ok && !en.IsDecoy() {
				out = append(out, in)
			}
		}
		return out, nil
	}
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	var out []template.Instance
	for _, in := range ins {
		if want[in.Template] {
			out = append(out, in)
		}
	}
	return out, nil
}

// readInstances reads an instances file (the output of `sdobench instances`) or
// one instance, and validates every instance.
func readInstances(path string) ([]template.Instance, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f instanceFile
	if err := json.Unmarshal(b, &f); err != nil || f.Instances == nil {
		var one template.Instance
		if err := json.Unmarshal(b, &one); err != nil || one.Template == "" {
			return nil, fmt.Errorf("%s: neither an instances file nor an instance", path)
		}
		f.Instances = []template.Instance{one}
	}
	for i := range f.Instances {
		if f.Instances[i].Params == nil {
			f.Instances[i].Params = map[string]float64{}
		}
		if err := f.Instances[i].Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return f.Instances, nil
}

// instanceFaults adapts instances to faults for the run loop; names[i] is the template of faults[i].
func instanceFaults(ins []template.Instance, app action.App) (faults []fault.Fault, names []string, err error) {
	for _, in := range ins {
		f, err := template.AsFault(in, app)
		if err != nil {
			return nil, nil, err
		}
		faults, names = append(faults, f), append(names, in.Template)
	}
	return faults, names, nil
}

// discoverInstances deploys the pack on a fresh copy in e's namespace, maps it
// with traffic running, removes the copy and expands every selected template
// into instances with default parameters. The target map and the instances are
// written to outDir when it is not empty.
func discoverInstances(ctx context.Context, p *apppack.Pack, e env.Env, content []template.ContentEntry, sample time.Duration, outDir string) ([]template.Instance, error) {
	fmt.Fprintf(os.Stderr, "discover: deploying %s in %s\n", p.Name, e.Namespace)
	if err := p.Deploy(ctx, e, os.Stderr); err != nil {
		return nil, fmt.Errorf("discover: deploy: %w", err)
	}
	m, err := discoverTargets(ctx, e, p.Dir, true, sample, 2*time.Second)
	_ = p.Remove(context.Background(), e, nil)
	if err != nil {
		return nil, fmt.Errorf("discover: %w", err)
	}
	ins, skipped := template.Expand(m, template.All(), content)
	fmt.Fprintf(os.Stderr, "discover: %d targets, %d instances, %d skipped (no content)\n", len(m.Targets), len(ins), len(skipped))
	if outDir != "" {
		tb, _ := json.MarshalIndent(m, "", "  ")
		ib, _ := json.MarshalIndent(instanceFile{Namespace: m.Namespace, Instances: ins, Skipped: skipped}, "", "  ")
		for name, b := range map[string][]byte{"targets.json": tb, "instances.json": ib} {
			if err := os.WriteFile(filepath.Join(outDir, name), append(b, '\n'), 0o644); err != nil {
				return nil, err
			}
		}
	}
	return ins, nil
}
