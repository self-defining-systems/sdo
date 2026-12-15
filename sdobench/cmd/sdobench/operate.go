package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
)

// runOperate implements `sdobench operate --name X --namespace NS --nodeport N --duration D`.
// It snapshots the namespace, runs the operator for the duration, prints its
// actions and the snapshot diff. Exit code 2 on usage errors.
func runOperate(args []string) int {
	fs := flag.NewFlagSet("operate", flag.ContinueOnError)
	name := fs.String("name", "noop", "operator name (see `sdobench list`)")
	ns := fs.String("namespace", "shop", "namespace")
	port := fs.Int("nodeport", 30080, "api NodePort")
	dur := fs.Duration("duration", 60*time.Second, "how long to run the operator")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	op, ok := operator.Get(*name)
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown operator %q\n", *name)
		return 2
	}
	e := env.Env{Namespace: *ns, NodePort: *port}.WithDefaults()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	before, err := operator.TakeSnapshot(ctx, e)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if l, ok := op.(operator.Logger); ok {
		l.SetLog(os.Stdout)
	}
	runCtx, cancel := context.WithTimeout(ctx, *dur)
	defer cancel()
	if err := op.Run(runCtx, e); err != nil {
		fmt.Fprintln(os.Stderr, "operator:", err)
	}
	var n int
	if r, ok := op.(operator.Reporter); ok {
		n = len(r.Actions())
	}
	fmt.Printf("operator %s: %d actions\n", op.Name(), n)
	after, err := operator.TakeSnapshot(context.Background(), e)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	changes := operator.Diff(before, after)
	fmt.Printf("snapshot diff: %d changes\n", len(changes))
	for _, c := range changes {
		fmt.Println("  " + c.String())
	}
	return 0
}
