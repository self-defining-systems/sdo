package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
)

// traffic is what check needs from either checker.
type traffic interface {
	Run(ctx context.Context) error
	Results() checker.Results
	Verify(ctx context.Context) checker.VerifyResult
}

// packTraffic loads pack dir and builds a journey checker aimed at the pack's
// entry Service in e's namespace. rate 0 means the journeys file's rate.
// trace, when not nil, gets one line per request that is not OK (journey.Config.Trace); outcomes one line per
// request (journey.Config.Outcomes).
func packTraffic(ctx context.Context, dir string, e env.Env, rate float64, slow, timeout time.Duration, trace, outcomes io.Writer) (traffic, string, error) {
	p, err := apppack.Load(dir)
	if err != nil {
		return nil, "", err
	}
	spec, err := journey.LoadSpec(p.JourneysPath)
	if err != nil {
		return nil, "", err
	}
	base, err := p.BaseURL(ctx, e)
	if err != nil {
		return nil, "", err
	}
	c, err := journey.New(spec, journey.Config{BaseURL: base, Rate: rate, SlowThreshold: slow, RequestTimeout: timeout, Trace: trace, Outcomes: outcomes})
	if err != nil {
		return nil, "", err
	}
	return c, base, nil
}

// runApp implements `sdobench app up|down --pack DIR --namespace NS`.
func runApp(args []string) int {
	if len(args) < 1 || (args[0] != "up" && args[0] != "down" && args[0] != "images" && args[0] != "seed" && args[0] != "snapshot" && args[0] != "reset" && args[0] != "fingerprint" && args[0] != "verify") {
		fmt.Fprintln(os.Stderr, "usage: sdobench app up|down|seed --pack DIR --namespace NS | sdobench app snapshot|reset|verify --pack DIR --namespace NS --dir GOLDEN [--fresh F] | sdobench app fingerprint --pack DIR --namespace NS [--out F] [--against F] | sdobench app images --pack DIR [--cluster C]")
		return 2
	}
	fs := flag.NewFlagSet("app "+args[0], flag.ContinueOnError)
	dir := fs.String("pack", "", "app pack directory")
	ns := fs.String("namespace", "", "namespace")
	cluster := fs.String("cluster", defaultCluster(), "kind cluster (default $SDOBENCH_KIND_CLUSTER, else sdobench)")
	golden := fs.String("dir", "", "snapshot, reset, verify: the golden copy's directory")
	fresh := fs.String("fresh", "", "snapshot: the fingerprint file of a fresh deploy; an app that differs is refused")
	out := fs.String("out", "", "fingerprint: write the fingerprint to this file")
	against := fs.String("against", "", "fingerprint: exit 1 unless the stores match this fingerprint file")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if args[0] == "images" && *dir != "" {
		p, err := apppack.Load(*dir)
		if err == nil {
			err = p.PrepareImages(context.Background(), env.Env{KindCluster: *cluster, RepoRoot: repoRoot()}, os.Stdout)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if *dir == "" || *ns == "" {
		fmt.Fprintln(os.Stderr, "--pack and --namespace are required")
		return 2
	}
	p, err := apppack.Load(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	e := env.Env{KindCluster: *cluster, Namespace: *ns, RepoRoot: repoRoot()}.WithDefaults()
	release := takeLane(e, "app "+args[0])
	if release == nil {
		return 2
	}
	defer release()
	ctx := context.Background()
	if args[0] == "snapshot" || args[0] == "reset" || args[0] == "verify" {
		return runAppReset(ctx, args[0], e, p, *golden, *fresh)
	}
	if args[0] == "fingerprint" {
		return runAppFingerprint(ctx, e, p, *out, *against)
	}
	if args[0] == "seed" {
		err = p.Reseed(ctx, e, os.Stdout)
	} else if args[0] == "down" {
		err = p.Remove(ctx, e, os.Stdout)
	} else if err = p.Deploy(ctx, e, os.Stdout); err == nil {
		var base string
		if base, err = p.BaseURL(ctx, e); err == nil {
			fmt.Printf("%s up: namespace=%s %s\n", p.Name, *ns, base)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// loadPack loads dir, or returns nil (the built-in shop) when dir is empty.
func loadPack(dir string) (*apppack.Pack, error) {
	if dir == "" {
		return nil, nil
	}
	return apppack.Load(dir)
}
