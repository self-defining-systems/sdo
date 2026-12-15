package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// runTargets implements `sdobench targets`: discover an app's fault locations.
func runTargets(args []string) int {
	fs := flag.NewFlagSet("targets", flag.ContinueOnError)
	ns := fs.String("namespace", "shop", "namespace to discover")
	nodePort := fs.Int("nodeport", 30080, "entry NodePort (used by --traffic)")
	sample := fs.Duration("sample", 20*time.Second, "how long to sample established connections")
	interval := fs.Duration("interval", 2*time.Second, "time between connection samples")
	withTraffic := fs.Bool("traffic", false, "run the traffic checker against the entry while sampling")
	out := fs.String("out", "", "write the JSON target map to this file (raw: it can hold config values; never commit it)")
	from := fs.String("from", "", "read this raw target map instead of discovering (with --save: turn a raw map into the pack's snapshot)")
	save := fs.Bool("save", false, "write the pack's committed snapshot, <pack>/targets.json, with only allow-listed attributes (needs --pack; use --traffic)")
	pack := fs.String("pack", "", "app pack directory: --traffic sends the pack's journeys to its entry Service")
	var cfgFiles multiFlag
	fs.Var(&cfgFiles, "config-file", "with --from: TARGET_ID=PATH, the text of a ConfigMap file target the map holds no value for (a saved snapshot), read from PATH (the pack's own data file) to emit its per-key config targets; repeatable")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	e := env.Env{Namespace: *ns, NodePort: *nodePort}.WithDefaults()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var m *targets.Map
	var err error
	if *from != "" {
		m = &targets.Map{}
		err = readJSON(*from, m)
		if err == nil {
			err = expandKeys(m, cfgFiles)
		}
	} else if len(cfgFiles) > 0 {
		err = fmt.Errorf("targets: --config-file needs --from")
	} else {
		m, err = discoverTargets(ctx, e, *pack, *withTraffic, *sample, *interval)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Print(targets.Summary(m))
	if *save {
		if *pack == "" {
			fmt.Fprintln(os.Stderr, "targets: --save needs --pack")
			return 2
		}
		if !*withTraffic && *from == "" {
			fmt.Fprintln(os.Stderr, "targets: warning: no --traffic, so links between services are missed in this snapshot")
		}
		path := filepath.Join(*pack, targets.SnapshotFile)
		if err := targets.SaveSnapshot(path, m); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("wrote", path, "(allow-listed attributes only)")
		if d := targets.DroppedAttrs(m); len(d) > 0 {
			fmt.Println("dropped attributes (add to internal/targets/snapshot.go only after review):", strings.Join(d, ", "))
		}
	}
	if *out != "" {
		b, _ := json.MarshalIndent(m, "", "  ")
		if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("wrote", *out)
	}
	return 0
}

// discoverTargets maps the app in e's namespace. With traffic on, the pack's
// journeys (or the built-in checker) run against the entry while connections
// are sampled, so links show up. A traffic setup error is returned as an error.
func discoverTargets(ctx context.Context, e env.Env, packDir string, withTraffic bool, sample, interval time.Duration) (*targets.Map, error) {
	done := make(chan struct{})
	stopTraffic := func() {}
	if withTraffic {
		var c traffic
		var err error
		if packDir != "" {
			c, _, err = packTraffic(ctx, packDir, e, 20, 500*time.Millisecond, 3*time.Second, nil, nil)
		} else {
			c, err = checker.New(checker.Config{BaseURL: e.BaseURL(), Rate: 20, SlowThreshold: 500 * time.Millisecond, RequestTimeout: 3 * time.Second})
		}
		if err != nil {
			return nil, err
		}
		tctx, cancel := context.WithCancel(ctx)
		go func() { _ = c.Run(tctx); close(done) }()
		stopTraffic = func() { cancel(); <-done }
	}
	m, err := targets.Discover(ctx, e, targets.Options{Sample: sample, Interval: interval})
	stopTraffic()
	return m, err
}

// multiFlag is a repeatable string flag.
type multiFlag []string

func (f *multiFlag) String() string     { return strings.Join(*f, ",") }
func (f *multiFlag) Set(v string) error { *f = append(*f, v); return nil }

// expandKeys adds the per-key config targets of the map's ConfigMap files
// (targets.ExpandKeys), taking the text of the files named by --config-file
// ID=PATH from disk.
func expandKeys(m *targets.Map, cfgFiles []string) error {
	texts := map[string]string{}
	for _, kv := range cfgFiles {
		id, path, ok := strings.Cut(kv, "=")
		if !ok || id == "" || path == "" {
			return fmt.Errorf("targets: --config-file %q: want TARGET_ID=PATH", kv)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		texts[id] = string(b)
	}
	n, err := targets.ExpandKeys(m, texts)
	if n > 0 {
		fmt.Printf("added %d per-key config targets\n", n)
	}
	return err
}
