// Package cgroupthrottle is the cgroup-throttle action: it limits the CPU
// (cpu.max) or disk IO (io.max on the disk behind a mount) of a workload's
// containers, written from the node into their cgroup v2 files. The pods stay
// Ready; they are only slow (a gray failure). The prior value of every file it
// writes is captured and put back by Undo.
package cgroupthrottle

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type cgroupThrottle struct{}

func init() { action.Register(cgroupThrottle{}) }

func (cgroupThrottle) Spec() action.Spec {
	cmin, cmax := action.Range(1, 100)
	nmin, nmax := action.Range(1, 20)
	fmin, fmax := action.Range(0, 100)
	// The kernel refuses an iops limit of 1 (io.max write fails with EIO, seen on Linux 6.8).
	imin, imax := action.Range(2, 100000)
	return action.Spec{
		Name:     "cgroup-throttle",
		Describe: "limits CPU (cpu.max) or disk IO (io.max) of a workload's containers from the node",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "workload ref, e.g. deploy/api"},
			{Name: "container", Type: action.String, Help: "container name (default: the first)"},
			{Name: "resource", Type: action.String, Enum: []string{"cpu", "io"}, Default: "cpu", Help: "what to throttle"},
			{Name: "pods", Type: action.Number, Min: nmin, Max: nmax, Integer: true, Default: 1.0, Help: "how many pods (the first by name; capped at the running pods)"},
			{Name: "cpu_percent", Type: action.Number, Unit: "% of one CPU", Min: cmin, Max: cmax, Integer: true, Default: 5.0, Help: "cpu: the limit"},
			{Name: "mount_path", Type: action.String, Help: "io: a path mounted in the container; the disk behind it is throttled"},
			{Name: "read_iops", Type: action.Number, Min: imin, Max: imax, Integer: true, Default: 20.0, Help: "io: read operations per second"},
			{Name: "write_iops", Type: action.Number, Min: imin, Max: imax, Integer: true, Default: 2.0, Help: "io: write operations per second"},
			{Name: "bytes_per_s", Type: action.Number, Unit: "B/s", Min: action.Ptr(4096), Max: action.Ptr(1 << 30), Integer: true, Default: 1048576.0, Help: "io: read and write bandwidth"},
			{Name: "fallback_cpu_percent", Type: action.Number, Min: fmin, Max: fmax, Integer: true, Default: 0.0, Help: "io: when the disk cannot be throttled (no io controller, no resolvable device), throttle CPU to this instead; 0 = fail"},
		},
		Targets:     []string{targets.KindProcess, targets.KindData, targets.KindDependency},
		Blast:       action.BlastPod,
		Persistence: action.PerInstance, // the cgroup goes with the container
		NodeLevel:   true,
	}
}

// file is one cgroup file written: its prior content line and what was written.
type file struct {
	Pod, Node, Path string
	Before, Wrote   string
}

type state struct{ Files []file }

// resolveDiskScript prints MAJ:MIN of the whole disk backing the path $1
// (partitions are mapped to their parent, since io.max applies per disk).
const resolveDiskScript = `p="$1"; d=$(stat -c %D "$p") || exit 1
n=$((0x$d)); maj=$(( (n>>8)&4095 )); min=$(( (n&255) | ((n>>12)&1048320) ))
s=$(readlink -f /sys/dev/block/$maj:$min) || exit 1
if [ -f "$s/partition" ]; then s=$(dirname "$s"); fi
cat "$s/dev"`

var devRE = regexp.MustCompile(`^[1-9][0-9]*:[0-9]+$`)

// plan returns the files to write for one pod: path and value.
func plan(ctx context.Context, e env.Env, c action.Call, p k8sfault.Pod) (path, value string, err error) {
	dir, err := k8sfault.CgroupDir(ctx, e, p)
	if err != nil {
		return "", "", err
	}
	cpu := func(pct int) (string, string, error) {
		return k8sfault.CPUMaxFile(dir), fmt.Sprintf("%d 100000", pct*1000), nil
	}
	if c.Args.Str("resource") != "io" {
		return cpu(c.Args.Int("cpu_percent"))
	}
	dev, err := disk(ctx, e, c, p)
	if err == nil {
		if _, err = e.NodeExec(ctx, p.Node, "test", "-e", dir+"/io.max"); err == nil {
			bps := c.Args.Int("bytes_per_s")
			return dir + "/io.max", fmt.Sprintf("%s rbps=%d wbps=%d riops=%d wiops=%d", dev, bps, bps, c.Args.Int("read_iops"), c.Args.Int("write_iops")), nil
		}
	}
	if f := c.Args.Int("fallback_cpu_percent"); f > 0 {
		return cpu(f)
	}
	return "", "", err
}

func disk(ctx context.Context, e env.Env, c action.Call, p k8sfault.Pod) (string, error) {
	q, err := k8sfault.Locate(ctx, e, p.Name)
	if err != nil {
		return "", err
	}
	src, ok := q.Mounts[c.Args.Str("mount_path")]
	if !ok {
		return "", fmt.Errorf("no mount %q in pod %s", c.Args.Str("mount_path"), p.Name)
	}
	out, err := e.NodeExec(ctx, p.Node, "sh", "-c", resolveDiskScript, "sh", src)
	if err != nil {
		return "", err
	}
	d := strings.TrimSpace(string(out))
	if !devRE.MatchString(d) {
		return "", fmt.Errorf("not a block device number: %q", d)
	}
	return d, nil
}

func targetPods(ctx context.Context, e env.Env, c action.Call) ([]k8sfault.Pod, error) {
	ps, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), c.Args.Str("container"))
	if err != nil {
		return nil, err
	}
	if n := c.Args.Int("pods"); n < len(ps) {
		ps = ps[:n]
	}
	return ps, nil
}

// holds reports whether a cgroup file holds the written value (io.max holds one line per device).
func holds(cur, wrote string) bool {
	if cur == wrote {
		return true
	}
	dev, want, _ := strings.Cut(wrote, " ")
	for _, l := range strings.Split(cur, "\n") {
		if d, v, _ := strings.Cut(strings.TrimSpace(l), " "); d == dev {
			return strings.Fields(v)[0] != "" && sameIO(v, want)
		}
	}
	return false
}

// sameIO compares io.max limits ignoring order.
func sameIO(a, b string) bool {
	fa, fb := strings.Fields(a), strings.Fields(b)
	if len(fa) != len(fb) {
		return false
	}
	m := map[string]bool{}
	for _, x := range fa {
		m[x] = true
	}
	for _, x := range fb {
		if !m[x] {
			return false
		}
	}
	return true
}

// before returns the prior value to put back: for io.max the device's line,
// or a reset line when the device had no limit.
func before(cur, path, wrote string) string {
	if !strings.HasSuffix(path, "/io.max") {
		return cur
	}
	dev, _, _ := strings.Cut(wrote, " ")
	for _, l := range strings.Split(cur, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), dev+" ") {
			return strings.TrimSpace(l)
		}
	}
	return dev + " rbps=max wbps=max riops=max wiops=max"
}

func (cgroupThrottle) Inject(ctx context.Context, e env.Env, c action.Call) error {
	ps, err := targetPods(ctx, e, c)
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
	for _, p := range ps {
		path, value, err := plan(ctx, e, c, p)
		if err != nil {
			return err
		}
		cur, err := k8sfault.ReadCgroup(ctx, e, p.Node, path)
		if err != nil {
			return err
		}
		if holds(cur, value) {
			continue
		}
		known := false
		for _, f := range st.Files {
			known = known || (f.Pod == p.Name && f.Path == path)
		}
		if !known {
			st.Files = append(st.Files, file{Pod: p.Name, Node: p.Node, Path: path, Before: before(cur, path, value), Wrote: value})
			if err := k8sfault.WriteState(c.State, st); err != nil {
				return err
			}
		}
		if err := k8sfault.WriteCgroup(ctx, e, p.Node, path, value); err != nil {
			return err
		}
	}
	return nil
}

// Active is true while every targeted pod holds the limit.
func (cgroupThrottle) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	ps, err := targetPods(ctx, e, c)
	if err != nil || len(ps) == 0 {
		return false, k8sfault.IgnoreGone(k8sfault.IgnoreNotFound(err))
	}
	for _, p := range ps {
		path, value, err := plan(ctx, e, c, p)
		if err != nil {
			return false, k8sfault.IgnoreGone(err)
		}
		cur, err := k8sfault.ReadCgroup(ctx, e, p.Node, path)
		if err != nil || !holds(cur, value) {
			return false, k8sfault.IgnoreGone(err)
		}
	}
	return true, nil
}

// Undo writes back the captured value of every file that still holds what was written.
func (cgroupThrottle) Undo(ctx context.Context, e env.Env, c action.Call) error {
	var st state
	ok, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !ok {
		return err
	}
	var errs []error
	for _, f := range st.Files {
		cur, err := k8sfault.ReadCgroup(ctx, e, f.Node, f.Path)
		if err != nil {
			errs = append(errs, k8sfault.IgnoreGone(err))
			continue
		}
		if holds(cur, f.Wrote) {
			errs = append(errs, k8sfault.IgnoreGone(k8sfault.WriteCgroup(ctx, e, f.Node, f.Path, f.Before)))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return k8sfault.DropState(c.State)
}
