// Package processsignal is the process-signal action: it stops or kills every
// process of a container, from the node through the container's cgroup v2
// (cgroup.freeze stops them atomically, like SIGSTOP to all; cgroup.kill sends
// SIGKILL to all). A stopped pod stays Running, keeps its IP and accepts TCP
// connections but never answers. Undo continues (thaws) the stopped
// containers it stopped; a kill is momentary and has nothing to undo.
package processsignal

import (
	"context"
	"errors"
	"fmt"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type processSignal struct{}

func init() { action.Register(processSignal{}) }

func (processSignal) Spec() action.Spec {
	nmin, nmax := action.Range(1, 20)
	return action.Spec{
		Name:     "process-signal",
		Describe: "stops (freezes) or kills every process of a workload's containers, from the node",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "workload ref"},
			{Name: "container", Type: action.String, Help: "container name (default: the first)"},
			{Name: "signal", Type: action.String, Enum: []string{"stop", "kill"}, Default: "stop", Help: "stop: freeze until undone; kill: SIGKILL once"},
			{Name: "pods", Type: action.Number, Min: nmin, Max: nmax, Integer: true, Default: 1.0, Help: "how many pods (the first by name; capped at the running pods)"},
		},
		Targets:     []string{targets.KindProcess},
		Blast:       action.BlastPod,
		Persistence: action.PerInstance,
	}
}

// hit is one container the action stopped or killed.
type hit struct {
	Pod, Node, File, ContainerID string
}

type state struct{ Hits []hit }

func file(ctx context.Context, e env.Env, p k8sfault.Pod, signal string) (string, error) {
	dir, err := k8sfault.CgroupDir(ctx, e, p)
	if err != nil {
		return "", err
	}
	if signal == "kill" {
		return dir + "/cgroup.kill", nil
	}
	return dir + "/cgroup.freeze", nil
}

func pods(ctx context.Context, e env.Env, c action.Call) ([]k8sfault.Pod, error) {
	ps, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), c.Args.Str("container"))
	if err != nil {
		return nil, err
	}
	if n := c.Args.Int("pods"); n < len(ps) {
		ps = ps[:n]
	}
	return ps, nil
}

// MomentaryWith: a kill is an event (the container is replaced), a stop is a state.
func (processSignal) MomentaryWith(a action.Args) bool { return a.Str("signal") == "kill" }

func (processSignal) Inject(ctx context.Context, e env.Env, c action.Call) error {
	ps, err := pods(ctx, e, c)
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		return k8sfault.NoTarget("no running pod of %s", c.Args.Str("workload"))
	}
	var st state
	if _, err := k8sfault.LoadState(c.State, &st); err != nil {
		return err
	}
	sig := c.Args.Str("signal")
	for _, p := range ps {
		f, err := file(ctx, e, p, sig)
		if err != nil {
			return err
		}
		if sig == "stop" {
			if v, err := k8sfault.ReadCgroup(ctx, e, p.Node, f); err == nil && v == "1" {
				continue
			}
		}
		known := false
		for _, h := range st.Hits {
			known = known || h.ContainerID == p.ContainerID
		}
		if known && sig == "kill" {
			continue
		}
		if !known {
			st.Hits = append(st.Hits, hit{Pod: p.Name, Node: p.Node, File: f, ContainerID: p.ContainerID})
			if err := k8sfault.WriteState(c.State, st); err != nil {
				return err
			}
		}
		if err := k8sfault.WriteCgroup(ctx, e, p.Node, f, "1"); err != nil {
			return fmt.Errorf("%s pod %s: %w", sig, p.Name, err)
		}
	}
	return nil
}

// Active: stop - some container it stopped is still frozen; kill - some
// container it killed has not been replaced yet.
func (processSignal) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	var st state
	ok, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !ok {
		return false, err
	}
	live, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), c.Args.Str("container"))
	if err != nil {
		return false, k8sfault.IgnoreNotFound(err)
	}
	for _, h := range st.Hits {
		for _, p := range live {
			if p.ContainerID != h.ContainerID {
				continue
			}
			if c.Args.Str("signal") == "kill" {
				return true, nil
			}
			v, err := k8sfault.ReadCgroup(ctx, e, h.Node, h.File)
			if err == nil && v == "1" {
				return true, nil
			}
		}
	}
	return false, nil
}

// Undo thaws every container it froze that is still frozen. A replaced
// container is not frozen.
func (processSignal) Undo(ctx context.Context, e env.Env, c action.Call) error {
	var st state
	ok, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !ok {
		return err
	}
	var errs []error
	if c.Args.Str("signal") == "stop" {
		for _, h := range st.Hits {
			v, err := k8sfault.ReadCgroup(ctx, e, h.Node, h.File)
			if err != nil {
				errs = append(errs, k8sfault.IgnoreGone(err))
				continue
			}
			if v == "1" {
				errs = append(errs, k8sfault.WriteCgroup(ctx, e, h.Node, h.File, "0"))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return k8sfault.DropState(c.State)
}
