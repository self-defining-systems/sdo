package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/lanelock"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// runRecover implements `sdobench recover --namespace NS [--cluster C] [--pack DIR]`:
// undo the fault a killed run left on the lane (its in-flight marker) and
// remove fault state from the nodes, holding the lane's lock. Exit 0 when the
// lane is clean; 1 when it may still be faulted (a failed undo keeps the
// marker); lanelock.ExitBusy (2) when another process holds the lane, which a
// caller may wait out; lanelock.ExitInvalid (3) on flag errors and a pack that
// does not load, which no retry can fix.
func runRecover(args []string) int {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	ns := fs.String("namespace", "", "namespace")
	cluster := fs.String("cluster", defaultCluster(), "kind cluster (default $SDOBENCH_KIND_CLUSTER, else sdobench)")
	packDir := fs.String("pack", "", "app pack (its app-specific entries, to rebuild the fault)")
	if err := fs.Parse(args); err != nil {
		return lanelock.ExitInvalid
	}
	if *ns == "" {
		fmt.Fprintln(os.Stderr, "--namespace is required")
		return lanelock.ExitInvalid
	}
	pack, err := loadPackAndEntries(*packDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return lanelock.ExitInvalid
	}
	e := env.Env{KindCluster: *cluster, Namespace: *ns, RepoRoot: repoRoot()}.WithDefaults()
	release, err := lanelock.Take(e, "recover")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		if errors.Is(err, lanelock.ErrBusy) {
			return lanelock.ExitBusy
		}
		return 1
	}
	defer release()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := run.Config{Env: e, Rebuild: rebuilder(appOf(pack))}
	why, err := run.Recover(ctx, cfg, func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) })
	if why != "" {
		fmt.Println(why)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// loadPackAndEntries loads the pack in dir (none: the default app) and the fault entries it brings: everything a
// command that works on a lane needs from the pack before it touches the cluster.
func loadPackAndEntries(dir string) (*apppack.Pack, error) {
	pack, err := loadPack(dir)
	if err == nil {
		err = loadEntries(pack)
	}
	return pack, err
}

// takeLane locks the lane of e for this process (lanelock); on failure it
// prints why and returns nil.
func takeLane(e env.Env, what string) func() {
	release, err := lanelock.Take(e, what)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return nil
	}
	return release
}

// revision is set at build time (-ldflags "-X main.revision=$(git rev-parse HEAD)", as `make build` does): Go
// stamps no VCS information into a binary built in a git worktree.
var revision string

// runVersion implements `sdobench version`: the revision this binary was built
// from and the measure version of its runs, as JSON. Tools that run sdobench
// for an experiment check it, so the runs of one experiment are measured by
// one binary.
func runVersion(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: sdobench version")
		return 2
	}
	v := struct {
		Revision       string `json:"revision"`
		Modified       bool   `json:"modified"`
		MeasureVersion int    `json:"measure_version"`
	}{Revision: "unknown", MeasureVersion: run.MeasureVersion}
	if revision != "" {
		v.Revision, v.Modified = strings.TrimSuffix(revision, "-dirty"), strings.HasSuffix(revision, "-dirty")
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if revision == "" {
					v.Revision = s.Value
				}
			case "vcs.modified":
				v.Modified = s.Value == "true"
			}
		}
	}
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
	return 0
}
