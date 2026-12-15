package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// repoRoot walks up from the working directory to the repository root.
func repoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "templates", "templates.go")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// shopPack is the built-in shop's pack directory.
func shopPack() string { return filepath.Join(repoRoot(), "examples", "shop") }

// loadEntries registers the app-specific entries of the pack (the built-in
// shop's when pack is nil) next to the generic ones.
func loadEntries(p *apppack.Pack) error {
	dir, name := shopPack(), "shop"
	if p != nil {
		dir, name = p.Dir, p.Name
	}
	if err := template.LoadPack(dir, name); err != nil {
		return err
	}
	return composite.LoadPack(dir, name)
}

// appOf tells in-process actions where the app's entry and journeys are.
func appOf(p *apppack.Pack) action.App {
	if p == nil {
		return action.App{}
	}
	return action.App{BaseURL: p.BaseURL, Journeys: p.JourneysPath}
}

// defaultFaults are the first-milestone faults on the built-in shop, as
// instance IDs (template@target?params).
var defaultFaults = []string{
	"dependency-delay@dependency:sts/postgres:5432",
	"dependency-delay@dependency:deploy/redis:6379?delay_ms=500",
	"dependency-unreachable@dependency:deploy/redis:6379",
	"dependency-packet-loss@dependency:sts/postgres:5432",
	"dependency-disk-slow@data:pvc/data-postgres-0",
	"process-cpu-starved@process:deploy/api/api",
	"load-surge@entry:svc/api",
	"config-value-wrong@config:deploy/api/api/DB_TIMEOUT",
	"postgres-connections-exhausted@dependency:sts/postgres:5432",
	"bad-build-conn-leak@delivery:deploy/api/api",
	"latent-no-db-timeout@delivery:deploy/api/api",
}

// checkFaultID checks that id names a registered entry and valid parameters.
func checkFaultID(id string) error {
	tm, _, params, err := template.ParseID(id)
	if err != nil {
		return err
	}
	en, ok := template.Get(tm)
	if !ok {
		return fmt.Errorf("unknown template %q", tm)
	}
	for k := range params {
		if _, ok := en.Param(k); !ok {
			return fmt.Errorf("%s: unknown parameter %q", id, k)
		}
	}
	return nil
}

// byID is a fault named by an instance ID whose target is looked up in the
// namespace when it is first injected (one discovery sample with traffic
// already running). Use it when there is no instances file.
type byID struct {
	id     string
	en     *template.Entry
	app    action.App
	mu     sync.Mutex
	byNS   map[string]*template.Runner
	params map[string]float64
	target string
}

var (
	_ fault.Reapplier = (*byID)(nil)
	_ fault.Delayer   = (*byID)(nil)
	_ fault.Settler   = (*byID)(nil)
	_ fault.Pulser    = (*byID)(nil)
	_ fault.Preparer  = (*byID)(nil)
	_ fault.Validator = (*byID)(nil)
)

func newByID(id string, app action.App) (*byID, error) {
	if err := checkFaultID(id); err != nil {
		return nil, err
	}
	tm, tg, params, _ := template.ParseID(id)
	en, _ := template.Get(tm)
	return &byID{id: id, en: en, app: app, byNS: map[string]*template.Runner{}, params: params, target: tg}, nil
}

func (f *byID) Name() string                   { return f.id }
func (f *byID) Family() fault.Family           { return fault.Family(f.en.Family) }
func (f *byID) Persistence() fault.Persistence { return fault.Persistence(f.en.Persistence) }
func (f *byID) LegitimateRemovals() []string   { return f.en.LegitimateRemovals }
func (f *byID) Describe() string               { return f.en.Description }
func (f *byID) Delay() time.Duration           { return f.en.DelayFor(f.params) }
func (f *byID) PulseEnd() time.Duration        { return f.en.PulseEndFor(f.params) }
func (f *byID) Settle() time.Duration          { return f.en.SettleTime() }
func (f *byID) Role() string                   { return f.en.RoleOf() }

// runner returns the namespace's runner; create discovers the target when there is none.
func (f *byID) runner(ctx context.Context, e env.Env, create bool) (*template.Runner, error) {
	ns := e.WithDefaults().Namespace
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.byNS[ns]; r != nil || !create {
		return r, nil
	}
	// Links and dependencies are seen from the connections open at the time of
	// a sample; one sample can miss a link that is idle right then. Look once,
	// then sample for a while before saying the target is not there.
	m, err := targets.Discover(ctx, e, targets.Options{})
	if err == nil && !hasTarget(m, f.target) {
		m, err = targets.Discover(ctx, e, targets.Options{Sample: 10 * time.Second})
	}
	if err != nil {
		return nil, err
	}
	for _, t := range m.Targets {
		if t.ID != f.target {
			continue
		}
		in, err := template.New(f.en, t, f.params, nil)
		if err != nil {
			return nil, err
		}
		r, err := template.AsFault(in, f.app)
		if err != nil {
			return nil, err
		}
		f.byNS[ns] = r
		return r, nil
	}
	return nil, fmt.Errorf("%s: no target %s in namespace %s", f.id, f.target, ns)
}

// Validity is the runner's own check for the run (fault.Validator).
func (f *byID) Validity(e env.Env) fault.Validity {
	r, _ := f.runner(context.Background(), e, false)
	if r == nil {
		return fault.Validity{}
	}
	return r.Validity(e)
}

// Procedures are the app procedures the entry declares (recorded, not scored).
func (f *byID) Procedures() []template.Procedure { return f.en.Procedures }

// RootCause is the root cause of the instance injected in namespace ns (the run
// loop grades the operator's diagnosis against it).
func (f *byID) RootCause(ns string) (template.RootCause, string, error) {
	f.mu.Lock()
	r := f.byNS[ns]
	f.mu.Unlock()
	if r == nil {
		return template.RootCause{}, "", fmt.Errorf("%s: not injected in namespace %s", f.id, ns)
	}
	return r.RootCause(ns)
}

// Resolved is the instance injected in namespace ns, resolved (best-fix reads
// its evidence and reference fixes).
func (f *byID) Resolved(ns string) (*template.Resolved, error) {
	f.mu.Lock()
	r := f.byNS[ns]
	f.mu.Unlock()
	if r == nil {
		return nil, fmt.Errorf("%s: not injected in namespace %s", f.id, ns)
	}
	return r.Resolved(ns)
}

// Prepare runs the instance's prepare steps (fault.Preparer).
func (f *byID) Prepare(ctx context.Context, e env.Env) error {
	r, err := f.runner(ctx, e, true)
	if err != nil {
		return err
	}
	return r.Prepare(ctx, e)
}

func (f *byID) Inject(ctx context.Context, e env.Env) error {
	r, err := f.runner(ctx, e, true)
	if err != nil {
		return err
	}
	return r.Inject(ctx, e)
}

func (f *byID) Active(ctx context.Context, e env.Env) (bool, error) {
	r, err := f.runner(ctx, e, false)
	if err != nil || r == nil {
		return false, err
	}
	return r.Active(ctx, e)
}

// ResidueActive is the runner's residue (fault.ResidueReader); an instance
// never injected in this namespace by this process has no runner: false.
func (f *byID) ResidueActive(ctx context.Context, e env.Env) (bool, error) {
	r, err := f.runner(ctx, e, false)
	if err != nil || r == nil {
		return false, err
	}
	return r.ResidueActive(ctx, e)
}

func (f *byID) Reapply(ctx context.Context, e env.Env) (bool, error) {
	r, err := f.runner(ctx, e, false)
	if err != nil || r == nil {
		return false, err
	}
	return r.Reapply(ctx, e)
}

// Undo uses only the runner bound before the fault could change the cluster.
func (f *byID) Undo(ctx context.Context, e env.Env) error {
	r, err := f.runner(ctx, e, false)
	if err != nil {
		return err
	}
	if r == nil {
		return fmt.Errorf("%s: no bound instance for undo", f.id)
	}
	return r.Undo(ctx, e)
}

// withImpl gives every job of a --pairs or default suite its fault.
func withImpl(jobs []run.Job, app action.App) ([]run.Job, error) {
	made := map[string]*byID{}
	for i, j := range jobs {
		if made[j.Fault] == nil {
			f, err := newByID(j.Fault, app)
			if err != nil {
				return nil, err
			}
			made[j.Fault] = f
		}
		jobs[i].Impl, jobs[i].Template = made[j.Fault], made[j.Fault].en.Name
	}
	return jobs, nil
}

// hasTarget reports whether the map has a target with this ID.
func hasTarget(m *targets.Map, id string) bool {
	for _, t := range m.Targets {
		if t.ID == id {
			return true
		}
	}
	return false
}

// ResolveSpec binds the target before prepare or inject. A later process can
// rebuild this instance without discovery on a cluster the fault changed.
func (f *byID) ResolveSpec(ctx context.Context, e env.Env) (json.RawMessage, error) {
	r, err := f.runner(ctx, e, true)
	if err != nil {
		return nil, err
	}
	return r.ResolveSpec(ctx, e)
}
