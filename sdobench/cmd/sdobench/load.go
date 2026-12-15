package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// runLoad implements `sdobench load [--cluster C] [--every 5s] [--for 1m]`: the
// host and cluster load signals a run records (docs/interference.md), one
// line per sample.
func runLoad(args []string) int {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	cluster := fs.String("cluster", "", "kind cluster (default $SDOBENCH_KIND_CLUSTER or sdobench)")
	every := fs.Duration("every", 5*time.Second, "time between samples")
	dur := fs.Duration("for", time.Minute, "how long to sample")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *dur)
	defer cancel()
	e := env.Env{KindCluster: *cluster}.WithDefaults()
	fmt.Println("time     host_cpu host_mem host_io load/cpu busy% steal% node_cpu node_mem node_io probe_ms api_ms kubelet_ms")
	run.WatchLoad(ctx, e, *every, func(x run.LoadSample) {
		fmt.Printf("%s %8.2f %8.2f %7.2f %8.2f %5.1f %6.2f %8.2f %8.2f %7.2f %8.2f %6.1f %10.1f\n", x.At.Format("15:04:05"),
			x.HostCPU, x.HostMem, x.HostIO, x.LoadCPU, x.Busy, x.Steal, x.NodeCPU, x.NodeMem, x.NodeIO, x.Probe, x.API, x.Kubelet)
	})
	return 0
}
