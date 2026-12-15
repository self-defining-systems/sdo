// Package shmfill is the shm-fill action: it fills the shared-memory tmpfs
// (/dev/shm) of a workload's pods, as a leaked segment would. The tmpfs of a
// pod is a directory on its node, so a file written there from the node is
// visible inside every container of the pod as a file in /dev/shm and uses its
// memory quota; no object is created in the app namespace. Replacing the pod
// gives a fresh, empty tmpfs and ends the fault; Undo removes the file.
package shmfill

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type shmFill struct{}

func init() { action.Register(shmFill{}) }

// File is the name of the filler file in /dev/shm; it reads like a leaked segment.
const File = "shm_leaked_segment"

func (shmFill) Spec() action.Spec {
	pmin, pmax := action.Range(1, 20)
	fmin, fmax := action.Range(10, 100)
	return action.Spec{
		Name:     "shm-fill",
		Describe: "fills the /dev/shm tmpfs of a workload's pods with one file, from the node",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "workload ref"},
			{Name: "container", Type: action.String, Help: "container name (default: the first)"},
			{Name: "percent", Type: action.Number, Unit: "%", Min: fmin, Max: fmax, Integer: true, Default: 100.0, Strength: "higher", Help: "how much of the tmpfs to fill (100 = until it is full)"},
			{Name: "pods", Type: action.Number, Min: pmin, Max: pmax, Integer: true, Default: 1.0, Help: "how many pods (the first by name; capped at the running pods)"},
		},
		Targets:     []string{targets.KindProcess},
		Requires:    "the container mounts /dev/shm (every pod does)",
		Blast:       action.BlastPod,
		Persistence: action.PerInstance,
		NodeLevel:   true,
	}
}

// fillScript runs with `sh -c script file percent`: it writes the file until
// the tmpfs holds percent of its size (or is full).
const fillScript = `d=$(dirname "$0"); t=$(df -Pk "$d" | awk 'NR==2{print $2}')
n=$((t * $1 / 100)); [ "$1" -ge 100 ] && n=$((t + 1024))
dd if=/dev/zero of="$0" bs=1k count="$n" 2>/dev/null; true`

// activeScript runs with `sh -c script file`: yes when the file exists and holds data.
const activeScript = `[ -s "$0" ] && echo yes || echo no`

func shmDir(p k8sfault.Pod) (string, bool) {
	d, ok := p.Mounts["/dev/shm"]
	return d, ok && d != ""
}

func podsOf(ctx context.Context, e env.Env, c action.Call) ([]k8sfault.Pod, error) {
	ps, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), c.Args.Str("container"))
	if err != nil {
		return nil, err
	}
	if n := c.Args.Int("pods"); n < len(ps) {
		ps = ps[:n]
	}
	// Mounts are known after locating the container.
	for i := range ps {
		q, err := k8sfault.Locate(ctx, e, ps[i].Name)
		if err != nil {
			return nil, err
		}
		ps[i].Mounts = q.Mounts
	}
	return ps, nil
}

func (shmFill) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	ps, err := podsOf(ctx, e, c)
	if err != nil {
		return false, k8sfault.IgnoreNotFound(k8sfault.IgnoreGone(err))
	}
	for _, p := range ps {
		d, ok := shmDir(p)
		if !ok {
			continue
		}
		out, err := e.NodeExec(ctx, p.Node, "sh", "-c", activeScript, d+"/"+File)
		if err != nil {
			return false, err
		}
		if strings.TrimSpace(string(out)) == "yes" {
			return true, nil
		}
	}
	return false, nil
}

func (s shmFill) Inject(ctx context.Context, e env.Env, c action.Call) error {
	ps, err := podsOf(ctx, e, c)
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		return k8sfault.NoTarget("no running pod of %s", c.Args.Str("workload"))
	}
	for _, p := range ps {
		d, ok := shmDir(p)
		if !ok {
			return k8sfault.NoTarget("pod %s has no /dev/shm mount", p.Name)
		}
		f := d + "/" + File
		if out, err := e.NodeExec(ctx, p.Node, "sh", "-c", activeScript, f); err == nil && strings.TrimSpace(string(out)) == "yes" {
			continue
		}
		if _, err := e.NodeExec(ctx, p.Node, "sh", "-c", fillScript, f, strconv.Itoa(c.Args.Int("percent"))); err != nil {
			return err
		}
	}
	return nil
}

func (shmFill) Undo(ctx context.Context, e env.Env, c action.Call) error {
	ps, err := podsOf(ctx, e, c)
	if err != nil {
		return k8sfault.IgnoreNotFound(k8sfault.IgnoreGone(err))
	}
	var errs []error
	for _, p := range ps {
		if d, ok := shmDir(p); ok {
			_, err := e.NodeExec(ctx, p.Node, "rm", "-f", d+"/"+File)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
