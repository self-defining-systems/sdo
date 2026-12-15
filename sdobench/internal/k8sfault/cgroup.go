package k8sfault

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// ParseCgroupPath returns the cgroup v2 directory (as seen on the node) from
// the contents of /proc/<pid>/cgroup.
func ParseCgroupPath(procCgroup string) (string, error) {
	for _, line := range strings.Split(procCgroup, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok && strings.HasPrefix(rest, "/") {
			return "/sys/fs/cgroup" + rest, nil
		}
	}
	return "", fmt.Errorf("no cgroup v2 entry in %q", procCgroup)
}

// CgroupDir returns the node-side cgroup directory of the pod's container.
func CgroupDir(ctx context.Context, e env.Env, p Pod) (string, error) {
	pid, err := HostPID(ctx, e, p)
	if err != nil {
		return "", err
	}
	out, err := e.NodeExec(ctx, p.Node, "cat", "/proc/"+strconv.Itoa(pid)+"/cgroup")
	if err != nil {
		if strings.Contains(err.Error(), "No such file") {
			// The container exited after it was located (e.g. its pod was just deleted).
			return "", fmt.Errorf("%w: %v", ErrNoTarget, err)
		}
		return "", err
	}
	return ParseCgroupPath(string(out))
}

// WriteCgroup writes value to a cgroup control file on the node.
func WriteCgroup(ctx context.Context, e env.Env, node, file, value string) error {
	_, err := e.NodeExec(ctx, node, "sh", "-c", `echo "$0" > "$1"`, value, file)
	return err
}

// ReadCgroup reads a cgroup control file on the node.
func ReadCgroup(ctx context.Context, e env.Env, node, file string) (string, error) {
	out, err := e.NodeExec(ctx, node, "cat", file)
	if err != nil {
		if strings.Contains(err.Error(), "No such file") {
			return "", fmt.Errorf("%w: %v", ErrNoTarget, err)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// CPUMaxFile is the container's cgroup v2 CPU limit file.
func CPUMaxFile(dir string) string { return dir + "/cpu.max" }

// CPUMaxFromLimit converts a Kubernetes CPU limit ("500m", "1", "") into the
// cpu.max value the kubelet sets for it.
func CPUMaxFromLimit(limit string) string {
	limit = strings.TrimSpace(limit)
	if limit == "" {
		return "max 100000"
	}
	var milli float64
	if s, ok := strings.CutSuffix(limit, "m"); ok {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return "max 100000"
		}
		milli = v
	} else {
		v, err := strconv.ParseFloat(limit, 64)
		if err != nil {
			return "max 100000"
		}
		milli = v * 1000
	}
	return fmt.Sprintf("%d 100000", int(milli*100))
}

// ThrottleCPU limits the container's cgroup to percent% of one CPU.
func ThrottleCPU(ctx context.Context, e env.Env, p Pod, percent int) error {
	dir, err := CgroupDir(ctx, e, p)
	if err != nil {
		return err
	}
	return WriteCgroup(ctx, e, p.Node, CPUMaxFile(dir), fmt.Sprintf("%d 100000", percent*1000))
}

// RestoreCPU puts back the cpu.max the kubelet derives from the pod's CPU limit.
func RestoreCPU(ctx context.Context, e env.Env, p Pod) error {
	out, err := e.Kubectl(ctx, "get", "pod", p.Name, "-o", "jsonpath={.spec.containers[0].resources.limits.cpu}")
	if err != nil {
		return err
	}
	dir, err := CgroupDir(ctx, e, p)
	if err != nil {
		return err
	}
	return WriteCgroup(ctx, e, p.Node, CPUMaxFile(dir), CPUMaxFromLimit(string(out)))
}
