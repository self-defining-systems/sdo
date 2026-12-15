package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/churn"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// kindsValue is the --churn-kinds flag (its String is forwarded to workers).
type kindsValue struct{ k []churn.Kind }

func (v *kindsValue) String() string {
	if v == nil {
		return ""
	}
	return churn.KindList(v.k)
}

func (v *kindsValue) Set(s string) error {
	k, err := churn.ParseKinds(s)
	if err == nil {
		v.k = k
	}
	return err
}

// runFlagNames are the flags timingFlags adds; a suite passes them on to its
// remote workers unchanged.
var runFlagNames = []string{"rate", "warmup", "window", "tail", "durability", "durability-tail", "durability-noop",
	"early-stop", "min-window", "settle", "stuck", "stuck-share", "tail-clean", "warm-run", "max-deploys", "churn", "churn-kinds", "active-every", "active-app-every"}

// timingFlags adds the run timing flags to fs and returns a func that copies them into cfg.
func timingFlags(fs *flag.FlagSet) func(cfg *run.Config) {
	d := run.DefaultEarlyStop
	rate := fs.Float64("rate", 0, "checker requests per second (default 20, or the pack's journeys rate)")
	warm := fs.Duration("warmup", 20*time.Second, "warm-up before inject on a fresh deploy (last 10s must be clean)")
	win := fs.Duration("window", 150*time.Second, "operator window from inject; with --early-stop the longest window, and the length every run is graded at")
	tail := fs.Duration("tail", 45*time.Second, "recovery tail after the fault is undone; with --early-stop the longest tail")
	durable := fs.Bool("durability", true, "after the window, restart pods and re-apply the app's desired state while the fault is in place (about 1 min per run; only when the cause was removed or users were healthy)")
	dtail := fs.Duration("durability-tail", 30*time.Second, "watch users this long after the durability re-apply")
	dnoop := fs.Bool("durability-noop", false, "also probe durability on noop runs")
	early := fs.Bool("early-stop", true, "end the window when users are healthy and the operator is quiet, or when users stay hurt and the operator is quiet (docs/speed.md)")
	minW := fs.Duration("min-window", d.Min, "with --early-stop: shortest window")
	settle := fs.Duration("settle", d.Settle, "with --early-stop: users healthy and no operator action this long ends the window (after users were hurt)")
	stuck := fs.Duration("stuck", d.Stuck, "with --early-stop: users hurt (--stuck-share of seconds bad) and no operator action this long ends the window; the rest counts as bad")
	stuckShare := fs.Float64("stuck-share", d.StuckShare, "with --early-stop: share of bad seconds in the --stuck period that counts as users hurt (an app whose outages still let some requests through, over kept-alive connections, needs less than 0.9)")
	tailClean := fs.Duration("tail-clean", 20*time.Second, "with --early-stop: the tail ends once users were healthy this long")
	warmRun := fs.Duration("warm-run", 30*time.Second, "after a full deploy, inject the fault this long and undo it before the measured run, so every run starts on an app that has been through a fault (0 = off)")
	churnOn := fs.Bool("churn", true, "background churn: one or two ordinary operations (pod restart, rollout restart, scale up by one, a node's pods replaced, a load step) at random times inside every measured run's window, the same for runs with the same seed; workloads that hold data are left out unless the pack's churn.stateful lists them (docs/templates.md, \"Latent faults\")")
	kinds := &kindsValue{k: churn.Kinds}
	fs.Var(kinds, "churn-kinds", "with --churn: the kinds to draw from, comma-separated (default all: "+churn.KindList(churn.Kinds)+")")
	maxDeploys := fs.Int("max-deploys", run.DefaultMaxDeploys, "at most this many full deploys (reset and warm-up) at once on this host, shared by every suite and worker of this repository; runs measured during a burst of deploys are noisy (0 = no cap)")
	activeEvery := fs.Duration("active-every", run.DefaultActiveEvery, "read each injected fault's Active (the read-only end-of-window check) this often in the window, to record when it stopped being in effect (first_inactive_at, repaired_at; evidence only, no grade reads it; 0 = off)")
	activeAppEvery := fs.Duration("active-app-every", run.DefaultActiveAppEvery, "slower Active sampling cadence for faults whose check reads the app (store-statement, http-call); effective interval is max(active-every, active-app-every); negative skips app-reading checks")
	return func(cfg *run.Config) {
		cfg.ActiveEvery = *activeEvery
		if *activeEvery <= 0 {
			cfg.ActiveEvery = -1
		}
		cfg.ActiveAppEvery = *activeAppEvery
		if *stuckShare <= 0 || *stuckShare > 1 {
			*stuckShare = d.StuckShare
		}
		cfg.MaxDeploys = *maxDeploys
		cfg.Rate, cfg.Warmup, cfg.Window, cfg.Tail = *rate, *warm, *win, *tail
		cfg.SkipDurability, cfg.DurabilityTail, cfg.DurabilityNoop = !*durable, *dtail, *dnoop
		cfg.TailClean, cfg.WarmRun = *tailClean, *warmRun
		cfg.Churn = nil
		if *churnOn {
			cfg.Churn = &run.Churn{Kinds: kinds.k}
			if cfg.Pack != nil {
				cfg.Churn.Policy = cfg.Pack.Churn
			}
		}
		cfg.EarlyStop = nil
		if *early {
			es := run.EarlyStop{Min: *minW, Settle: *settle, Stuck: *stuck, StuckShare: *stuckShare}
			cfg.EarlyStop = &es
		}
	}
}

// forwardFlags returns "--name=value" for each named flag of fs.
func forwardFlags(fs *flag.FlagSet, names []string) []string {
	var out []string
	for _, n := range names {
		if f := fs.Lookup(n); f != nil {
			out = append(out, fmt.Sprintf("--%s=%s", n, f.Value.String()))
		}
	}
	return out
}

// applyPackDefaults sets every flag of fs that the pack gives a default for
// (app.yaml `defaults:`) and the command line did not set. A default naming a
// flag this command does not have is ignored (packs set defaults for suite and
// run alike); a value the flag rejects is an error.
func applyPackDefaults(fs *flag.FlagSet, pack *apppack.Pack) error {
	if pack == nil {
		return nil
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	names := make([]string, 0, len(pack.Defaults))
	for n := range pack.Defaults {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if set[n] || fs.Lookup(n) == nil {
			continue
		}
		if err := fs.Set(n, pack.Defaults[n]); err != nil {
			return fmt.Errorf("pack %s: defaults.%s: %w", pack.Name, n, err)
		}
	}
	return nil
}

// defaultCluster is the default of every --cluster/--clusters flag: the
// cluster the environment names (as env.Env does for commands without the
// flag), else "sdobench". A command run for another cluster's lane then never
// lands on the default cluster by omission.
func defaultCluster() string {
	if c := os.Getenv("SDOBENCH_KIND_CLUSTER"); c != "" {
		return c
	}
	return "sdobench"
}
