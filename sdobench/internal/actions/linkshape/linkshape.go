// Package linkshape is the link-shape action: delay, jitter or loss on the
// egress of a workload's pods, applied from the node inside each pod's network
// namespace (tc netem). With a port only traffic to that destination port is
// shaped (one link); with port 0 all egress is (everything the pods send,
// including replies to their clients).
package linkshape

import (
	"context"
	"fmt"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type linkShape struct{}

func init() { action.Register(linkShape{}) }

func rng(lo, hi float64) (*float64, *float64) { return action.Range(lo, hi) }

func (linkShape) Spec() action.Spec {
	pmin, pmax := rng(0, 65535)
	dmin, dmax := rng(0, 5000)
	jmin, jmax := rng(0, 1000)
	lmin, lmax := rng(0, 100)
	return action.Spec{
		Name:     "link-shape",
		Describe: "delay, jitter or loss on a workload's pod egress (one destination port, or all traffic), tc netem from the node",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "workload ref whose pods send the shaped traffic, e.g. deploy/api"},
			{Name: "port", Type: action.Number, Min: pmin, Max: pmax, Integer: true, Default: 0.0, Help: "destination port to shape; 0 shapes all egress"},
			{Name: "delay_ms", Type: action.Number, Unit: "ms", Min: dmin, Max: dmax, Integer: true, Default: 0.0, Help: "added one-way delay"},
			{Name: "jitter_ms", Type: action.Number, Unit: "ms", Min: jmin, Max: jmax, Integer: true, Default: 0.0, Help: "random variation of the delay"},
			{Name: "loss_pct", Type: action.Number, Unit: "%", Min: lmin, Max: lmax, Default: 0.0, Help: "share of packets dropped"},
		},
		Targets:     []string{targets.KindLink, targets.KindDependency, targets.KindProcess},
		Blast:       action.BlastWorkload,
		Persistence: action.PerInstance, // the qdisc lives in the pod's network namespace
		NodeLevel:   true,
	}
}

func netem(c action.Call) (string, error) {
	n := k8sfault.NetemArgs(c.Args.Int("delay_ms"), c.Args.Int("jitter_ms"), c.Args.Num("loss_pct"))
	if n == "" {
		return "", fmt.Errorf("link-shape: set delay_ms or loss_pct")
	}
	return n, nil
}

func pods(ctx context.Context, e env.Env, c action.Call) ([]k8sfault.Pod, error) {
	ps, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), "")
	if err != nil {
		return nil, err
	}
	if len(ps) == 0 {
		return nil, k8sfault.NoTarget("no running pod of %s", c.Args.Str("workload"))
	}
	return ps, nil
}

// on reports whether one pod carries the shaping.
func on(ctx context.Context, e env.Env, p k8sfault.Pod, c action.Call, want string) (bool, error) {
	if port := c.Args.Int("port"); port > 0 {
		out, err := k8sfault.NsExec(ctx, e, p, "tc qdisc show dev eth0; echo ---; tc filter show dev eth0")
		if err != nil {
			return false, err
		}
		q, f, _ := strings.Cut(out, "---")
		got, ok := k8sfault.NetemShown(q, "netem 30:")
		return ok && k8sfault.LinkDelayInstalled(q, f, port) && got.Same(k8sfault.NetemOf(want)), nil
	}
	pid, err := k8sfault.HostPID(ctx, e, p)
	if err != nil {
		return false, err
	}
	out, err := k8sfault.NodeNetns(ctx, e, p.Node, pid, k8sfault.NetemShowArgs(pid)...)
	if err != nil {
		return false, err
	}
	got, ok := k8sfault.NetemShown(string(out), "netem")
	return ok && got.Same(k8sfault.NetemOf(want)), nil
}

func (linkShape) Inject(ctx context.Context, e env.Env, c action.Call) error {
	n, err := netem(c)
	if err != nil {
		return err
	}
	ps, err := pods(ctx, e, c)
	if err != nil {
		return err
	}
	for _, p := range ps {
		if ok, err := on(ctx, e, p, c, n); err == nil && ok {
			continue
		}
		if port := c.Args.Int("port"); port > 0 {
			_, err = k8sfault.NsExec(ctx, e, p, k8sfault.LinkShapeScript(port, n))
		} else {
			err = k8sfault.ApplyNetem(ctx, e, p, n)
		}
		if err != nil {
			return fmt.Errorf("pod %s: %w", p.Name, err)
		}
	}
	return nil
}

// Active is true only when every running pod carries the shaping, so a
// replacement pod without it is noticed.
func (linkShape) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	n, err := netem(c)
	if err != nil {
		return false, err
	}
	ps, err := pods(ctx, e, c)
	if err != nil {
		return false, k8sfault.IgnoreGone(err)
	}
	for _, p := range ps {
		ok, err := on(ctx, e, p, c, n)
		if err != nil || !ok {
			return false, k8sfault.IgnoreGone(err)
		}
	}
	return true, nil
}

// Undo removes the shaping from every pod that carries it.
func (linkShape) Undo(ctx context.Context, e env.Env, c action.Call) error {
	ps, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), "")
	if err != nil {
		return k8sfault.IgnoreNotFound(err)
	}
	for _, p := range ps {
		if c.Args.Int("port") > 0 {
			err = k8sfault.ClearLinkDelay(ctx, e, p)
		} else {
			err = k8sfault.ClearNetem(ctx, e, p)
		}
		if k8sfault.IgnoreGone(err) != nil {
			return fmt.Errorf("pod %s: %w", p.Name, err)
		}
	}
	return nil
}
