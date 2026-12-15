// Package fdlimit is the fd-limit action: it lowers the soft limit on open
// files (RLIMIT_NOFILE) of every process of a container, from the node with
// prlimit, so new opens, accepts and connects fail with EMFILE ("too many open
// files") while descriptors already open keep working. Only the soft limit
// changes, so Undo can put every process back to what it had and the hard
// limit still bounds what a process may raise itself to. A process forked
// later inherits the lowered limit; replacing the pod ends the fault.
package fdlimit

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type fdLimit struct{}

func init() { action.Register(fdLimit{}) }

func (fdLimit) Spec() action.Spec {
	nmin, nmax := action.Range(4, 4096)
	return action.Spec{
		Name:     "fd-limit",
		Describe: "lowers the open-files soft limit (RLIMIT_NOFILE) of every process of a workload's container, from the node with prlimit",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "workload ref"},
			{Name: "container", Type: action.String, Help: "container name (default: the first)"},
			{Name: "nofile", Type: action.Number, Unit: "files", Min: nmin, Max: nmax, Integer: true, Default: 16.0, Strength: "lower", Help: "the soft limit on open files"},
			{Name: "pods", Type: action.Number, Min: ptr(1), Max: ptr(20), Integer: true, Default: 1.0, Help: "how many pods (the first by name; capped at the running pods)"},
		},
		Targets:     []string{targets.KindProcess},
		Requires:    "prlimit on the node and a cgroup v2 container",
		Blast:       action.BlastPod,
		Persistence: action.PerInstance,
		NodeLevel:   true,
	}
}

func ptr(f float64) *float64 { return &f }

// proc is one process whose limit was lowered.
type proc struct {
	PID        int `json:"pid"`
	Soft, Hard string
}

// target is one container the action touched, with the soft limit each process had.
type target struct {
	Pod, Node, ContainerID, Dir string
	Procs                       []proc
	Default                     string // soft limit of the first process, for processes forked later
}

type state struct{ Targets []target }

// limits reads a process's soft and hard open-files limit from /proc/PID/limits.
func limits(ctx context.Context, e env.Env, node string, pid int) (soft, hard string, err error) {
	out, err := k8sfault.ReadCgroup(ctx, e, node, "/proc/"+strconv.Itoa(pid)+"/limits")
	if err != nil {
		return "", "", err
	}
	return ParseLimits(out)
}

// ParseLimits finds the "Max open files" row of /proc/PID/limits.
func ParseLimits(text string) (soft, hard string, err error) {
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(line, "Max open files"); ok {
			f := strings.Fields(rest)
			if len(f) >= 2 {
				return f[0], f[1], nil
			}
		}
	}
	return "", "", fmt.Errorf("no \"Max open files\" row in /proc/PID/limits")
}

func pids(ctx context.Context, e env.Env, node, dir string) ([]int, error) {
	out, err := k8sfault.ReadCgroup(ctx, e, node, dir+"/cgroup.procs")
	if err != nil {
		return nil, err
	}
	var ps []int
	for _, f := range strings.Fields(out) {
		if n, err := strconv.Atoi(f); err == nil {
			ps = append(ps, n)
		}
	}
	return ps, nil
}

func setSoft(ctx context.Context, e env.Env, node string, pid int, soft, hard string) error {
	_, err := e.NodeExec(ctx, node, "prlimit", "--pid", strconv.Itoa(pid), "--nofile="+soft+":"+hard)
	return err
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

func (fdLimit) Inject(ctx context.Context, e env.Env, c action.Call) error {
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
	want := strconv.Itoa(c.Args.Int("nofile"))
	for _, p := range ps {
		dir, err := k8sfault.CgroupDir(ctx, e, p)
		if err != nil {
			return err
		}
		ti := -1
		for i, t := range st.Targets {
			if t.ContainerID == p.ContainerID {
				ti = i
			}
		}
		if ti < 0 {
			st.Targets = append(st.Targets, target{Pod: p.Name, Node: p.Node, ContainerID: p.ContainerID, Dir: dir})
			ti = len(st.Targets) - 1
		}
		t := &st.Targets[ti]
		ids, err := pids(ctx, e, p.Node, dir)
		if err != nil {
			return err
		}
		for _, pid := range ids {
			soft, hard, err := limits(ctx, e, p.Node, pid)
			if err != nil {
				continue // exited since it was listed
			}
			if soft == want {
				continue
			}
			known := false
			for _, q := range t.Procs {
				known = known || q.PID == pid
			}
			if !known {
				t.Procs = append(t.Procs, proc{PID: pid, Soft: soft, Hard: hard})
				if t.Default == "" {
					t.Default = soft
				}
				if err := k8sfault.WriteState(c.State, st); err != nil { // record before changing
					return err
				}
			}
			if err := setSoft(ctx, e, p.Node, pid, want, hard); err != nil {
				return fmt.Errorf("pod %s pid %d: %w", p.Name, pid, err)
			}
		}
	}
	return k8sfault.WriteState(c.State, st)
}

// Active: some process of a container it touched still has the lowered limit.
func (fdLimit) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	var st state
	ok, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !ok {
		return false, err
	}
	live, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), c.Args.Str("container"))
	if err != nil {
		return false, k8sfault.IgnoreNotFound(err)
	}
	want := strconv.Itoa(c.Args.Int("nofile"))
	for _, t := range st.Targets {
		for _, p := range live {
			if p.ContainerID != t.ContainerID {
				continue
			}
			ids, err := pids(ctx, e, t.Node, t.Dir)
			if err != nil {
				continue
			}
			for _, pid := range ids {
				if soft, _, err := limits(ctx, e, t.Node, pid); err == nil && soft == want {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// Undo puts every process of a container it touched back to the soft limit it
// had (a process forked since gets the limit of the container's first process),
// only where the lowered value is still in place.
func (fdLimit) Undo(ctx context.Context, e env.Env, c action.Call) error {
	var st state
	ok, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !ok {
		return err
	}
	live, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), c.Args.Str("container"))
	if err != nil {
		return k8sfault.IgnoreNotFound(err)
	}
	want := strconv.Itoa(c.Args.Int("nofile"))
	for _, t := range st.Targets {
		for _, p := range live {
			if p.ContainerID != t.ContainerID {
				continue
			}
			ids, err := pids(ctx, e, t.Node, t.Dir)
			if err != nil {
				continue
			}
			for _, pid := range ids {
				soft, hard, err := limits(ctx, e, t.Node, pid)
				if err != nil || soft != want {
					continue
				}
				orig := t.Default
				for _, q := range t.Procs {
					if q.PID == pid {
						orig = q.Soft
					}
				}
				if orig == "" {
					continue
				}
				if err := setSoft(ctx, e, t.Node, pid, orig, hard); err != nil {
					return fmt.Errorf("pod %s pid %d: %w", t.Pod, pid, err)
				}
			}
		}
	}
	return k8sfault.DropState(c.State)
}
