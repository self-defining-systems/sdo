package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// runWorker implements `sdobench worker`: one lane on this host, driven by a
// suite on another host over ssh (run.Serve). Jobs come in on stdin, records go
// out on stdout, the log on stderr. At the end of input the lane's namespace
// is deleted unless --keep-lane.
func runWorker(args []string) int {
	fset := flag.NewFlagSet("worker", flag.ContinueOnError)
	ns := fset.String("namespace", "", "the lane's namespace")
	cluster := fset.String("cluster", defaultCluster(), "kind cluster (default $SDOBENCH_KIND_CLUSTER, else sdobench)")
	port := fset.Int("nodeport", 30081, "api NodePort (built-in shop only)")
	packDir := fset.String("pack", "", "app pack directory, relative to the repository (default: the built-in shop)")
	reuse := fset.Bool("reuse", true, "keep the app between runs while it matches its baseline")
	resetEvery := fset.Int("reset-every", run.DefaultResetEvery, "force a full reset after this many runs on one deploy")
	stable := fset.Duration("reuse-stable", run.DefaultStable, "stable window after the re-apply")
	keep := fset.Bool("keep-lane", false, "leave the lane running at the end")
	timing := timingFlags(fset)
	if err := fset.Parse(args); err != nil {
		return 2
	}
	if *ns == "" || *ns == "shop" {
		fmt.Fprintln(os.Stderr, "worker: --namespace is required (not shop)")
		return 2
	}
	root := repoRoot()
	if *packDir != "" && !filepath.IsAbs(*packDir) {
		*packDir = filepath.Join(root, *packDir)
	}
	pack, err := loadPack(*packDir)
	if err == nil {
		err = applyPackDefaults(fset, pack)
	}
	if err == nil {
		err = loadEntries(pack)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	host, _ := os.Hostname()
	base := run.Config{Env: env.Env{KindCluster: *cluster, Namespace: *ns, NodePort: *port, RepoRoot: root}, Pack: pack, Log: os.Stderr}
	timing(&base)
	if *reuse {
		if base.Reuse, err = run.NewReuse(*resetEvery, *stable); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if pack != nil && len(pack.Volatile) > 0 {
			base.Reuse.Volatile = pack.IsVolatile
		}
		if *keep {
			base.Reuse.Dir = filepath.Join(root, "results", "lanes")
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	rebuild := rebuilder(appOf(pack))
	base.Rebuild = rebuild
	err = run.Serve(ctx, os.Stdin, os.Stdout, func(ctx context.Context, j run.WorkerJob) run.Record {
		f, err := rebuild(j)
		if err != nil {
			return run.Record{Fault: j.Fault, Operator: j.Operator, Seed: j.Seed, InvalidReason: run.InvalidInject, Error: "worker: " + err.Error()}
		}
		cfg := base
		cfg.Fault, cfg.Operator, cfg.Seed, cfg.Template, cfg.Impl = j.Fault, j.Operator, j.Seed, j.Template, f
		cfg.Screen, cfg.ScreenedAs = j.Screen, j.ScreenedAs
		cfg.Lane = host + "/" + base.Env.WithDefaults().KubeContext + "/" + *ns
		return run.One(ctx, cfg)
	})
	if !*keep {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if pack != nil {
			_ = pack.Remove(cctx, base.Env, nil)
		} else {
			_, _ = base.Env.Exec(cctx, filepath.Join(root, "deploy", "down.sh"), *ns)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "worker:", err)
		return 1
	}
	return 0
}

// rebuilder returns a function that rebuilds a job's fault (workerFault),
// safe for concurrent use: a run uses it to undo the fault of a run that died.
func rebuilder(app action.App) func(run.WorkerJob) (fault.Fault, error) {
	var mu sync.Mutex
	made := map[string]*byID{}
	return func(j run.WorkerJob) (fault.Fault, error) {
		mu.Lock()
		defer mu.Unlock()
		return workerFault(j, app, made)
	}
}

// workerFault rebuilds a job's fault: from its instance JSON, or from its ID.
func workerFault(j run.WorkerJob, app action.App, made map[string]*byID) (fault.Fault, error) {
	if composite.IsSpec(j.Spec) {
		var in composite.Instance
		if err := json.Unmarshal(j.Spec, &in); err != nil {
			return nil, err
		}
		return composite.AsFault(in, app)
	}
	if len(j.Spec) > 0 {
		var in template.Instance
		if err := json.Unmarshal(j.Spec, &in); err != nil {
			return nil, err
		}
		if err := in.Validate(); err != nil {
			return nil, err
		}
		return template.AsFault(in, app)
	}
	id := j.Fault
	if j.Screen && j.ScreenedAs != "" {
		id = j.ScreenedAs
	}
	if id == fault.NoneName {
		return fault.None{}, nil
	}
	if f := made[id]; f != nil {
		return f, nil
	}
	f, err := newByID(id, app)
	if err != nil {
		return nil, err
	}
	made[id] = f
	return f, nil
}

// sshWorker starts `sdobench worker ARGS` on host in the repository at path.
func sshWorker(host, path string, args []string) func(ctx context.Context) (io.WriteCloser, io.Reader, func() error, error) {
	return func(ctx context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		remote := remotePrelude(path) + " && exec bin/sdobench"
		for _, a := range args {
			remote += " " + shellQuote(a)
		}
		cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ServerAliveInterval=30", host, remote)
		cmd.Stderr = &prefixWriter{w: os.Stderr, prefix: "[" + host + "] "}
		// Not in our process group: Ctrl-C reaches the worker by its stdin
		// closing, so it can undo the fault before it exits.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, nil, nil, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, nil, err
		}
		return in, out, cmd.Wait, nil
	}
}

func shellQuote(s string) string {
	safe := true
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '/' || c == '=' || c == ':' || c == ',') {
			safe = false
		}
	}
	if safe && s != "" {
		return s
	}
	out := "'"
	for _, c := range s {
		if c == '\'' {
			out += `'\''`
		} else {
			out += string(c)
		}
	}
	return out + "'"
}
