package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

// runAudit implements `sdobench audit --namespace NS[,NS...] [--cluster C] [--clean]`:
// it lists fault state left on the kind nodes for the namespaces' pods (netem
// qdiscs, io.max limits, frozen cgroups, shm fillers, connection-hold helpers)
// and, with --clean, removes it. Exit status 1 when something was found.
func runAudit(args []string) int {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	nss := fs.String("namespace", "", "namespaces to audit (comma-separated)")
	cluster := fs.String("cluster", defaultCluster(), "kind cluster (default $SDOBENCH_KIND_CLUSTER, else sdobench)")
	clean := fs.Bool("clean", false, "remove what is found")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *nss == "" {
		fmt.Fprintln(os.Stderr, "--namespace is required")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	status := 0
	for _, ns := range splitList(*nss) {
		found, err := k8sfault.AuditNodes(ctx, env.Env{KindCluster: *cluster, Namespace: ns}, *clean)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", ns, err)
			status = 1
		}
		for _, f := range found {
			fmt.Printf("%s %s\n", ns, f)
			status = 1
		}
	}
	return status
}
