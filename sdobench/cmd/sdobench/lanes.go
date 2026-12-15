package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// laneEnvs names the lanes exactly as `sdobench suite` does (makeLanes):
// lane i is namespace <prefix>i on cluster clusters[(i-1) % len(clusters)].
func laneEnvs(prefix string, n int, clusters []string, root string) []env.Env {
	var out []env.Env
	for i := 1; i <= n; i++ {
		out = append(out, env.Env{KindCluster: clusters[(i-1)%len(clusters)], Namespace: fmt.Sprintf("%s%d", prefix, i), NodePort: 30080 + i, RepoRoot: root}.WithDefaults())
	}
	return out
}

// laneInfo is one line of the lanes manifest (results/lanes/<prefix>.json).
type laneInfo struct {
	run.Provisioned
	Kubeconfig string `json:"kubeconfig,omitempty"`
	Error      string `json:"error,omitempty"`
}

// runLanes implements `sdobench lanes up|down`: provision N isolated copies of
// an app (one namespace each, spread over kind clusters) that later suites
// reuse with --keep-lanes and external operators run against.
func runLanes(args []string) int {
	if len(args) < 1 || (args[0] != "up" && args[0] != "down" && args[0] != "restore") {
		fmt.Fprintln(os.Stderr, "usage: sdobench lanes up|down|restore --pack DIR --lanes N --clusters a,b [--namespace-prefix P] [--fresh] [--kubeconfigs DIR] [--max-deploys K]")
		return 2
	}
	fs := flag.NewFlagSet("lanes "+args[0], flag.ContinueOnError)
	packDir := fs.String("pack", "", "app pack directory")
	n := fs.Int("lanes", 1, "number of copies")
	clusters := fs.String("clusters", defaultCluster(), "kind clusters to spread the copies over (lane i on cluster (i-1) mod len) (default $SDOBENCH_KIND_CLUSTER, else sdobench)")
	prefix := fs.String("namespace-prefix", "", "namespaces <prefix>1..N (default the pack name)")
	fresh := fs.Bool("fresh", false, "redeploy lanes that are already running and match their baseline")
	kubeconfigs := fs.String("kubeconfigs", "", "also write a namespace-scoped kubeconfig per lane into this directory (for an external operator)")
	maxDeploys := fs.Int("max-deploys", run.DefaultMaxDeploys, "at most this many deploys at once on this host (shared with every suite)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	pack, err := loadPack(*packDir)
	if err == nil && pack == nil {
		err = fmt.Errorf("--pack is required")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *prefix == "" {
		*prefix = pack.Name
	}
	root := repoRoot()
	lanesDir := filepath.Join(root, "results", "lanes")
	envs := laneEnvs(*prefix, *n, splitList(*clusters), root)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logf := func(ns string) func(string, ...any) {
		return func(format string, a ...any) {
			fmt.Fprintf(os.Stderr, "%s [%s] %s\n", time.Now().Format("15:04:05"), ns, fmt.Sprintf(format, a...))
		}
	}
	if args[0] == "restore" {
		// Put every lane's stores back to their golden copy (between problems
		// an external operator works on, without a redeploy).
		failed := 0
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, e := range envs {
			wg.Add(1)
			go func(e env.Env) {
				defer wg.Done()
				start := time.Now()
				err := run.RestoreStores(ctx, e, pack.Stores)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					failed++
					logf(e.Namespace)("restore: %v", err)
					return
				}
				logf(e.Namespace)("stores restored in %s", time.Since(start).Round(time.Second))
			}(e)
		}
		wg.Wait()
		if failed > 0 {
			return 1
		}
		return 0
	}
	if args[0] == "down" {
		var wg sync.WaitGroup
		for _, e := range envs {
			wg.Add(1)
			go func(e env.Env) {
				defer wg.Done()
				if err := pack.Remove(ctx, e, nil); err != nil {
					logf(e.Namespace)("down: %v", err)
				}
				_ = os.Remove(filepath.Join(lanesDir, e.KubeContext+"_"+e.Namespace+".json"))
			}(e)
		}
		wg.Wait()
		_ = os.Remove(filepath.Join(lanesDir, *prefix+".json"))
		return 0
	}
	reuse, _ := run.NewReuse(0, 0)
	reuse.Dir = lanesDir
	if len(pack.Volatile) > 0 {
		reuse.Volatile = pack.IsVolatile
	}
	out := make([]laneInfo, len(envs))
	var wg sync.WaitGroup
	t0 := time.Now()
	for i, e := range envs {
		wg.Add(1)
		go func(i int, e env.Env) {
			defer wg.Done()
			log := logf(e.Namespace)
			cfg := run.Config{Env: e, Pack: pack, Reuse: reuse, MaxDeploys: *maxDeploys}
			// The operator's ServiceAccount and binding go in before the
			// baseline, so they are part of what a fresh copy looks like.
			var prepare func(context.Context, env.Env) error
			path := ""
			if *kubeconfigs != "" {
				path = filepath.Join(*kubeconfigs, e.KubeContext+"_"+e.Namespace+".kubeconfig")
				prepare = func(ctx context.Context, e env.Env) error {
					if err := os.MkdirAll(*kubeconfigs, 0o700); err != nil {
						return err
					}
					if b, err := exec.CommandContext(ctx, filepath.Join(root, "deploy", "lane-kubeconfig.sh"), e.KubeContext, e.Namespace, path).CombinedOutput(); err != nil {
						return fmt.Errorf("kubeconfig: %v: %s", err, b)
					}
					return nil
				}
			}
			p, err := run.Provision(ctx, cfg, *fresh, prepare, log)
			out[i].Provisioned = p
			if err != nil {
				out[i].Error = err.Error()
				log("FAILED: %v", err)
				return
			}
			out[i].Kubeconfig = path
			log("ready: %s (deploy wait %.0fs, deploy %.0fs, warm-up %.0fs, golden copy %.0fs, kept %v)", p.BaseURL, p.Wait, p.Deploy, p.Warmup, p.GoldenS, p.Kept)
		}(i, e)
	}
	wg.Wait()
	fmt.Fprintf(os.Stderr, "lanes up: %d lanes in %s\n", len(envs), time.Since(t0).Round(time.Second))
	b, _ := json.MarshalIndent(out, "", "  ")
	_ = os.MkdirAll(lanesDir, 0o755)
	manifest := filepath.Join(lanesDir, *prefix+".json")
	if err := os.WriteFile(manifest, append(b, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	fmt.Println(string(b))
	for _, l := range out {
		if l.Error != "" {
			return 1
		}
	}
	return 0
}
