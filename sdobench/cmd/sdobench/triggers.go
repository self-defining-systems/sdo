package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/churn"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/onboard"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// triggerConfig says how trigger probes are timed.
type triggerConfig struct {
	Observe time.Duration // bad seconds are counted from the action's start for this long
	Settle  time.Duration // fault in place before the action
	// Recover: after the undo, users must be healthy within this long (a
	// controller that could not create pods while the fault was in place
	// retries with a back-off of minutes).
	Recover time.Duration
	Kinds   []churn.Kind
	// BaselinePath caches the probes without the fault (per lane and
	// action), so the faults of one pack share them.
	BaselinePath string
	BaselineAge  time.Duration
}

func defaultTriggerConfig() triggerConfig {
	return triggerConfig{Observe: 75 * time.Second, Settle: 15 * time.Second, Recover: 5 * time.Minute, Kinds: churn.Kinds, BaselineAge: 12 * time.Hour}
}

// probeAction is one probe: the trigger as it is recorded and the action.
type probeAction struct {
	Trigger string
	Action  churn.Action
}

// probeActions lists the churn actions worth firing for an instance: every
// kind on the fault's component, on one client workload (when they are
// churnable) and on one other workload (roles["other"]: the workloads behind
// the app's entry, which users always need; a namespace-wide fault such as a
// tight quota is set off by any workload's churn, recorded as the bare kind),
// and a load step.
func probeActions(inv churn.Inventory, roles map[string][]string, kinds []churn.Kind) []probeAction {
	var targets []struct{ role, ref string }
	if c := roles[churn.RoleComponent]; len(c) > 0 {
		if w, ok := inv.Find(c[0]); ok {
			targets = append(targets, struct{ role, ref string }{churn.RoleComponent, w.Ref})
		}
	}
	for _, c := range roles[churn.RoleClient] {
		w, ok := inv.Find(c)
		if !ok || len(targets) > 0 && targets[0].ref == w.Ref {
			continue
		}
		targets = append(targets, struct{ role, ref string }{churn.RoleClient, w.Ref})
		break
	}
	for _, c := range roles[roleOther] {
		w, ok := inv.Find(c)
		if !ok || slices.ContainsFunc(targets, func(t struct{ role, ref string }) bool { return t.ref == w.Ref }) {
			continue
		}
		targets = append(targets, struct{ role, ref string }{roleOther, w.Ref})
		break
	}
	cands := churn.Candidates(inv, kinds)
	var out []probeAction
	for _, k := range kinds {
		if k == churn.LoadStep {
			continue
		}
		for _, t := range targets {
			a := churn.Action{Kind: k, Target: t.ref}
			if slices.ContainsFunc(cands, func(c churn.Action) bool { return c.Kind == a.Kind && c.Target == a.Target }) {
				trig := string(k) + " " + t.role
				if t.role == roleOther {
					trig = string(k) // any workload
				}
				out = append(out, probeAction{Trigger: trig, Action: a})
			}
		}
	}
	if slices.Contains(kinds, churn.LoadStep) {
		out = append(out, probeAction{Trigger: string(churn.LoadStep), Action: churn.Action{Kind: churn.LoadStep}})
	}
	return out
}

// roleOther names, in probeActions, the workloads probed as "any workload".
const roleOther = "other"

// entryWorkloads lists the churnable workloads whose pods back the pack's
// entry Service.
func entryWorkloads(ctx context.Context, e env.Env, p *apppack.Pack, inv churn.Inventory) []string {
	if p == nil {
		return nil
	}
	out, err := e.Kubectl(ctx, "get", "service", p.Entry.Service, "-o", "jsonpath={.spec.selector}")
	if err != nil {
		return nil
	}
	var sel map[string]string
	if json.Unmarshal(out, &sel) != nil || len(sel) == 0 {
		return nil
	}
	pods, err := e.Kubectl(ctx, "get", "pods", "-l", k8sfault.SelectorString(sel), "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return nil
	}
	var refs []string
	for _, w := range inv.Workloads {
		_, name, _ := strings.Cut(w.Ref, "/")
		for _, pod := range strings.Fields(string(pods)) {
			if strings.HasPrefix(pod, name+"-") && !slices.Contains(refs, w.Ref) {
				refs = append(refs, w.Ref)
			}
		}
	}
	return refs
}

// baselineCache holds probe results without a fault, per lane and action.
type baselineCache struct {
	Entries map[string]struct {
		Bad int       `json:"bad_seconds"`
		At  time.Time `json:"at"`
	} `json:"entries"`
}

// probeTriggers measures which churn actions set the fault off: first each
// action on the healthy copy (cached), then the fault held with no churn (a
// fault that hurts users anyway is not latent and needs no probes), then
// each action with the fault in place, the fault undone and users healthy
// again between probes. chk is the copy's running traffic.
func probeTriggers(ctx context.Context, e env.Env, p *apppack.Pack, in template.Instance, r *template.Runner, chk traffic, cfg triggerConfig, logf func(string, ...any)) *onboard.TriggerSet {
	ts := &onboard.TriggerSet{Observe: cfg.Observe.Seconds()}
	healthy := func(limit time.Duration) bool {
		for start := time.Now(); time.Since(start) < limit; {
			if !sleepCtx(ctx, 5*time.Second) {
				return false
			}
			now := time.Now()
			s := checker.Impact(chk.Results().Buckets, now.Add(-10*time.Second), now)
			if s.Requests > 0 && s.Failed == 0 && s.Wrong == 0 && s.Lost == 0 {
				return true
			}
		}
		return false
	}
	lag := 4 * time.Second
	var pol churn.Policy
	if p != nil {
		pol = p.Churn
	}
	dctx, cancel := context.WithTimeout(ctx, time.Minute)
	inv, err := churn.Discover(dctx, e, pol)
	cancel()
	if err != nil {
		ts.Error = "reading the namespace: " + err.Error()
		return ts
	}
	firer := churn.Firer{Env: e, Inv: inv, Load: run.LoadStepper(run.Config{Pack: p, Seed: 1}, e)}
	roles := template.ChurnRoles(in, e.Namespace)
	ectx, ecancel := context.WithTimeout(ctx, time.Minute)
	roles[roleOther] = entryWorkloads(ectx, e, p, inv)
	ecancel()
	for _, w := range inv.Workloads { // after the entry's, any other
		roles[roleOther] = append(roles[roleOther], w.Ref)
	}
	probes := probeActions(inv, roles, cfg.Kinds)
	logf("trigger probes: %d actions (component %v, clients %v, entry %v)", len(probes), roles[churn.RoleComponent], roles[churn.RoleClient], roles[roleOther])

	// fire runs one action and returns the bad seconds over the observation window.
	fire := func(a churn.Action) (int, churn.Event) {
		start := time.Now()
		done := make(chan churn.Event, 1)
		go func() { done <- firer.Fire(ctx, a) }()
		sleepCtx(ctx, time.Until(start.Add(cfg.Observe+lag)))
		ev := <-done
		return checker.Impact(chk.Results().Buckets, start, start.Add(cfg.Observe)).BadSeconds, ev
	}

	// 1. Without the fault (cached per lane and action).
	var cache baselineCache
	if cfg.BaselinePath != "" {
		_ = readJSON(cfg.BaselinePath, &cache)
	}
	if cache.Entries == nil {
		cache.Entries = map[string]struct {
			Bad int       `json:"bad_seconds"`
			At  time.Time `json:"at"`
		}{}
	}
	lane := e.WithDefaults().KubeContext + "/" + e.Namespace
	without := map[string]int{}
	for _, pa := range probes {
		key := lane + " " + pa.Action.String()
		if c, ok := cache.Entries[key]; ok && time.Since(c.At) < cfg.BaselineAge {
			without[pa.Action.String()] = c.Bad
			continue
		}
		if !healthy(cfg.Recover) {
			ts.Error = "users not healthy before a probe without the fault"
			return ts
		}
		logf("probe without the fault: %s", pa.Action)
		bad, ev := fire(pa.Action)
		if ctx.Err() != nil {
			ts.Error = "interrupted"
			return ts
		}
		logf("  %d bad s (%s%s)", bad, ev.Detail, prefixed(", error: ", ev.Error))
		without[pa.Action.String()] = bad
		cache.Entries[key] = struct {
			Bad int       `json:"bad_seconds"`
			At  time.Time `json:"at"`
		}{bad, time.Now()}
		if cfg.BaselinePath != "" {
			b, _ := json.MarshalIndent(cache, "", "  ")
			_ = os.WriteFile(cfg.BaselinePath, append(b, '\n'), 0o644)
		}
	}

	// The quiet copy over the held span: the host's own noise (cached too).
	qkey := lane + " quiet"
	if c, ok := cache.Entries[qkey]; ok && time.Since(c.At) < cfg.BaselineAge {
		ts.QuietBad = c.Bad
	} else {
		if !healthy(cfg.Recover) {
			ts.Error = "users not healthy before the quiet span"
			return ts
		}
		start := time.Now()
		sleepCtx(ctx, cfg.Settle+cfg.Observe+lag)
		ts.QuietBad = checker.Impact(chk.Results().Buckets, start, start.Add(cfg.Settle+cfg.Observe)).BadSeconds
		logf("  %d bad s on the quiet copy (no fault, no churn)", ts.QuietBad)
		cache.Entries[qkey] = struct {
			Bad int       `json:"bad_seconds"`
			At  time.Time `json:"at"`
		}{ts.QuietBad, time.Now()}
		if cfg.BaselinePath != "" {
			b, _ := json.MarshalIndent(cache, "", "  ")
			_ = os.WriteFile(cfg.BaselinePath, append(b, '\n'), 0o644)
		}
	}

	// 2. The fault held with no churn, then 3. each probe with the fault in place.
	keep := func(kctx context.Context) {
		for sleepCtx(kctx, 2*time.Second) {
			if _, err := r.Reapply(kctx, e); err != nil && kctx.Err() == nil {
				logf("re-apply: %v", err)
			}
		}
	}
	undo := func() error {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		return r.Undo(uctx, e)
	}
	inject := func() (func(), error) {
		if err := r.Inject(ctx, e); err != nil {
			_ = undo()
			return nil, err
		}
		kctx, kcancel := context.WithCancel(ctx)
		kdone := make(chan struct{})
		go func() { defer close(kdone); keep(kctx) }()
		return func() { kcancel(); <-kdone }, nil
	}
	if !healthy(cfg.Recover) {
		ts.Error = "users not healthy before the inject"
		return ts
	}
	logf("hold %s with no churn", in.ID())
	stop, err := inject()
	if err != nil {
		ts.Error = "inject: " + err.Error()
		return ts
	}
	start := time.Now()
	sleepCtx(ctx, cfg.Settle+cfg.Observe+lag)
	ts.HeldBad = checker.Impact(chk.Results().Buckets, start, start.Add(cfg.Settle+cfg.Observe)).BadSeconds
	logf("  %d bad s with the fault held and no churn", ts.HeldBad)
	if !onboard.Latent(ts.HeldBad, ts.QuietBad) {
		stop()
		if err := undo(); err != nil {
			ts.Error = "undo: " + err.Error()
		}
		ts.Finish()
		return ts
	}
	for i, pa := range probes {
		if ctx.Err() != nil {
			ts.Error = "interrupted"
			break
		}
		if i > 0 {
			if !healthy(cfg.Recover) {
				ts.Error = "users not healthy after the undo of the last probe"
				break
			}
			if stop, err = inject(); err != nil {
				ts.Error = "inject: " + err.Error()
				break
			}
			sleepCtx(ctx, cfg.Settle)
		}
		logf("probe with the fault: %s", pa.Action)
		bad, ev := fire(pa.Action)
		stop()
		pr := onboard.Probe{Trigger: pa.Trigger, Action: pa.Action.String(), Bad: bad, BadWithout: without[pa.Action.String()], Detail: ev.Detail, Error: ev.Error}
		if ev.Skipped != "" {
			pr.Error = "skipped: " + ev.Skipped
		}
		pr.SetsOff = onboard.SetsOff(pr.Bad, pr.BadWithout)
		logf("  %d bad s vs %d without the fault: sets off=%v (%s%s)", pr.Bad, pr.BadWithout, pr.SetsOff, ev.Detail, prefixed(", error: ", ev.Error))
		if err := undo(); err != nil {
			ts.Probes = append(ts.Probes, pr)
			ts.Error = "undo: " + err.Error()
			break
		}
		if pr.SetsOff && pr.Error == "" {
			// One pair of measurements on a busy host can mislead: a
			// trigger must set the fault off a second time.
			if !healthy(cfg.Recover) {
				ts.Probes = append(ts.Probes, pr)
				ts.Error = "users not healthy before the confirming probe"
				break
			}
			if stop, err = inject(); err != nil {
				ts.Probes = append(ts.Probes, pr)
				ts.Error = "inject: " + err.Error()
				break
			}
			sleepCtx(ctx, cfg.Settle)
			logf("confirm with the fault: %s", pa.Action)
			again, ev2 := fire(pa.Action)
			stop()
			pr.Again = &again
			pr.SetsOff = ev2.Error == "" && ev2.Skipped == "" && onboard.SetsOff(again, pr.BadWithout)
			logf("  %d bad s vs %d without the fault: confirmed=%v", again, pr.BadWithout, pr.SetsOff)
			if err := undo(); err != nil {
				ts.Probes = append(ts.Probes, pr)
				ts.Error = "undo: " + err.Error()
				break
			}
		}
		ts.Probes = append(ts.Probes, pr)
	}
	ts.Finish()
	return ts
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// faultTriggers implements `sdobench fault triggers`: the trigger probes alone,
// for any entry (a generic template or the pack's own) on a copy of the app.
func faultTriggers(args []string) int {
	fs := flag.NewFlagSet("fault triggers", flag.ContinueOnError)
	dir := fs.String("pack", "", "app pack directory")
	name := fs.String("name", "", "entry name (a generic template or one in the pack's faults/)")
	id := fs.String("id", "", "instance ID, when the entry matches several targets")
	ns := fs.String("namespace", "", "namespace to deploy into and use")
	tpath := fs.String("targets", "", "target map (default: map the copy with traffic and save it in --out)")
	deploy := fs.Bool("deploy", true, "deploy a fresh copy first (down, up)")
	keep := fs.Bool("keep", false, "leave the copy running at the end")
	warm := fs.Duration("warmup", 20*time.Second, "traffic before the first probe")
	outDir := fs.String("out", "", "where to write <name>.triggers.json (default results/admit/<pack>)")
	kinds := &kindsValue{k: churn.Kinds}
	fs.Var(kinds, "kinds", "churn kinds to probe (default all)")
	tc := defaultTriggerConfig()
	fs.DurationVar(&tc.Observe, "observe", tc.Observe, "count bad seconds this long from each action's start")
	fs.DurationVar(&tc.Settle, "settle", tc.Settle, "fault in place this long before each action")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	tc.Kinds = kinds.k
	if *dir == "" || *name == "" || *ns == "" {
		fmt.Fprintln(os.Stderr, faultUsage)
		return 2
	}
	p, err := apppack.Load(*dir)
	if err == nil {
		err = loadEntries(p)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	en, ok := template.Get(*name)
	if !ok || en.App != "" && en.App != p.Name {
		fmt.Fprintf(os.Stderr, "no entry %q (generic or in %s/faults)\n", *name, *dir)
		return 2
	}
	if *outDir == "" {
		*outDir = filepath.Join(repoRoot(), "results", "admit", p.Name)
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	tc.BaselinePath = filepath.Join(*outDir, "churn-baseline.json")
	e := env.Env{Namespace: *ns, RepoRoot: repoRoot()}.WithDefaults()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logf := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "%s [%s] %s\n", time.Now().Format("15:04:05"), *ns, fmt.Sprintf(format, a...))
	}
	if *deploy {
		logf("deploy")
		_ = p.Remove(ctx, e, nil)
		if err := p.Deploy(ctx, e, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "deploy:", err)
			return 1
		}
	}
	if !*keep {
		defer func() { _ = p.Remove(context.Background(), e, nil) }()
	}
	var m *targets.Map
	if *tpath != "" {
		m = &targets.Map{}
		if err := readJSON(*tpath, m); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	} else {
		logf("mapping the app (sdobench targets with traffic)")
		if m, err = discoverTargets(ctx, e, p.Dir, true, 20*time.Second, 2*time.Second); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		b, _ := json.MarshalIndent(m, "", "  ")
		_ = os.WriteFile(filepath.Join(*outDir, "targets.json"), append(b, '\n'), 0o644)
	}
	ins, _ := template.Expand(m, []*template.Entry{en}, nil)
	var in template.Instance
	for _, x := range ins {
		if *id == "" || x.ID() == *id {
			in = x
			break
		}
	}
	if in.Template == "" {
		fmt.Fprintf(os.Stderr, "the entry matches no target of the map (%d instances)\n", len(ins))
		return 1
	}
	if len(ins) > 1 && *id == "" {
		logf("%d instances match; using %s (--id picks another)", len(ins), in.ID())
	}
	r, err := template.AsFault(in, appOf(p))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	chk, _, err := packTraffic(ctx, p.Dir, e, 0, 500*time.Millisecond, 3*time.Second, nil, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "traffic:", err)
		return 1
	}
	tctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	tdone := make(chan struct{})
	go func() { _ = chk.Run(tctx); close(tdone) }()
	defer func() { cancel(); <-tdone }()
	sleepCtx(ctx, *warm)
	ts := probeTriggers(ctx, e, p, in, r, chk, tc, logf)
	out := struct {
		Entry    string              `json:"entry"`
		Instance string              `json:"instance"`
		Triggers *onboard.TriggerSet `json:"triggers"`
	}{en.Name, in.ID(), ts}
	if ts.Error == "" {
		in.Triggers = ts.Triggers
		if err := saveInstance(filepath.Join(*outDir, "instances.json"), m.Namespace, in); err != nil {
			logf("instances.json: %v", err)
		}
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	path := filepath.Join(*outDir, en.Name+".triggers.json")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%s: %s\n", in.ID(), ts.Summary())
	if ts.Error == "" {
		fmt.Printf("triggers: [%s]\n", strings.Join(ts.Triggers, ", "))
	} else {
		fmt.Println("error:", ts.Error)
	}
	fmt.Println("wrote", path)
	if ts.Error != "" {
		return 1
	}
	return 0
}

func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}
