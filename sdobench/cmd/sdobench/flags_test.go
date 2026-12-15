package main

import (
	"flag"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

func TestPackDefaultsFillOnlyUnsetFlags(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	minW := fs.Duration("min-window", 45*time.Second, "")
	pods := fs.Int("lane-pods", 10, "")
	settle := fs.Duration("settle", 20*time.Second, "")
	if err := fs.Parse([]string{"--settle=5s"}); err != nil {
		t.Fatal(err)
	}
	p := &apppack.Pack{Name: "x", Defaults: map[string]string{"min-window": "30s", "lane-pods": "14", "settle": "1s", "not-a-flag": "1"}}
	if err := applyPackDefaults(fs, p); err != nil {
		t.Fatal(err)
	}
	if *minW != 30*time.Second || *pods != 14 || *settle != 5*time.Second {
		t.Fatalf("min-window %s lane-pods %d settle %s", *minW, *pods, *settle)
	}
	p.Defaults = map[string]string{"lane-pods": "many"}
	if err := applyPackDefaults(flag.NewFlagSet("y", flag.ContinueOnError), p); err != nil {
		t.Fatal("a flag the command lacks is ignored")
	}
	fs2 := flag.NewFlagSet("z", flag.ContinueOnError)
	fs2.Int("lane-pods", 10, "")
	if err := applyPackDefaults(fs2, p); err == nil {
		t.Fatal("expected an error for a bad value")
	}
}

func TestStuckShareFlag(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	apply := timingFlags(fs)
	if err := fs.Parse([]string{"--stuck-share=0.75"}); err != nil {
		t.Fatal(err)
	}
	var cfg run.Config
	apply(&cfg)
	if cfg.EarlyStop == nil || cfg.EarlyStop.StuckShare != 0.75 {
		t.Fatalf("early stop %+v", cfg.EarlyStop)
	}
}

func TestDefaultClusterFollowsTheEnvironment(t *testing.T) {
	t.Setenv("SDOBENCH_KIND_CLUSTER", "")
	if got := defaultCluster(); got != "sdobench" {
		t.Errorf("no env: %q", got)
	}
	t.Setenv("SDOBENCH_KIND_CLUSTER", "lane7")
	if got := defaultCluster(); got != "lane7" {
		t.Errorf("env lane7: %q", got)
	}
}
