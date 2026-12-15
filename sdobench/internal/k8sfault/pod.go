package k8sfault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// ErrNoTarget means the pod or container to act on is not running (yet).
var ErrNoTarget = errors.New("pod has no running container")

// NoTarget returns an error that wraps ErrNoTarget with a message.
func NoTarget(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrNoTarget, fmt.Sprintf(format, args...))
}

// IgnoreGone treats "nothing running" as success (for Undo and Active).
func IgnoreGone(err error) error {
	if errors.Is(err, ErrNoTarget) {
		return nil
	}
	return err
}

// IgnoreNotFound treats a kubectl NotFound error as success.
func IgnoreNotFound(err error) error {
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return nil
	}
	return err
}

// Pod is a running pod, optionally located at node level.
type Pod struct {
	Name        string
	Node        string
	ContainerID string            // of the named (or first) container; "" if not running
	PID         int               // host PID of the container's init process; 0 until located
	Mounts      map[string]string // container path -> host path; set with PID
}

// ParseContainerID turns "containerd://abc" into "abc".
func ParseContainerID(s string) (string, error) {
	s = strings.TrimSpace(s)
	i := strings.Index(s, "://")
	if i < 0 || i+3 >= len(s) {
		return "", fmt.Errorf("%w: container id %q", ErrNoTarget, s)
	}
	return s[i+3:], nil
}

// ParseCrictlInspect extracts the init PID and mounts from `crictl inspect -o json`.
func ParseCrictlInspect(out []byte) (int, map[string]string, error) {
	var d struct {
		Info struct {
			PID         int `json:"pid"`
			RuntimeSpec struct {
				Mounts []struct {
					Destination string `json:"destination"`
					Source      string `json:"source"`
				} `json:"mounts"`
			} `json:"runtimeSpec"`
		} `json:"info"`
	}
	if err := json.Unmarshal(out, &d); err != nil {
		return 0, nil, fmt.Errorf("parse crictl inspect: %w", err)
	}
	if d.Info.PID <= 0 {
		return 0, nil, fmt.Errorf("%w: crictl reports pid %d", ErrNoTarget, d.Info.PID)
	}
	m := map[string]string{}
	for _, mt := range d.Info.RuntimeSpec.Mounts {
		m[mt.Destination] = mt.Source
	}
	return d.Info.PID, m, nil
}

// Locate finds a pod's first container on its node through crictl.
func Locate(ctx context.Context, e env.Env, pod string) (Pod, error) {
	node, err := e.PodNode(ctx, pod)
	if err != nil {
		return Pod{}, fmt.Errorf("%w: %v", ErrNoTarget, err)
	}
	out, err := e.Kubectl(ctx, "get", "pod", pod, "-o", "jsonpath={.status.containerStatuses[0].containerID}")
	if err != nil {
		return Pod{}, err
	}
	id, err := ParseContainerID(string(out))
	if err != nil {
		return Pod{}, err
	}
	p := Pod{Name: pod, Node: node, ContainerID: string(out)}
	return withPID(ctx, e, p, id)
}

func withPID(ctx context.Context, e env.Env, p Pod, id string) (Pod, error) {
	out, err := e.NodeExec(ctx, p.Node, "crictl", "inspect", "-o", "json", id)
	if err != nil {
		return Pod{}, fmt.Errorf("%w: %v", ErrNoTarget, err)
	}
	p.PID, p.Mounts, err = ParseCrictlInspect(out)
	return p, err
}

// LocateLabel locates the alphabetically first pod with the label selector.
func LocateLabel(ctx context.Context, e env.Env, selector string) (Pod, error) {
	pods, err := e.PodsByLabel(ctx, selector)
	if err != nil {
		return Pod{}, err
	}
	if len(pods) == 0 {
		return Pod{}, fmt.Errorf("%w: no pod matches %s in namespace %s", ErrNoTarget, selector, e.Namespace)
	}
	sort.Strings(pods)
	return Locate(ctx, e, pods[0])
}

// HostPID returns the node-side PID of the pod's container, locating it when needed.
func HostPID(ctx context.Context, e env.Env, p Pod) (int, error) {
	if p.PID > 0 {
		return p.PID, nil
	}
	id, err := ParseContainerID(p.ContainerID)
	if err != nil {
		return 0, NoTarget("pod %s has no running container", p.Name)
	}
	q, err := withPID(ctx, e, p, id)
	if err != nil {
		return 0, fmt.Errorf("pod %s: %w", p.Name, err)
	}
	return q.PID, nil
}

// WorkloadSelector returns the pod label selector of a workload ref such as "deploy/api".
func WorkloadSelector(ctx context.Context, e env.Env, ref string) (string, error) {
	out, err := e.Kubectl(ctx, "get", ref, "-o", "jsonpath={.spec.selector.matchLabels}")
	if err != nil {
		return "", err
	}
	var labels map[string]string
	if err := json.Unmarshal(out, &labels); err != nil || len(labels) == 0 {
		return "", fmt.Errorf("%s has no matchLabels selector (%q)", ref, strings.TrimSpace(string(out)))
	}
	return SelectorString(labels), nil
}

// SelectorString renders labels as "a=1,b=2" (sorted).
func SelectorString(labels map[string]string) string {
	var parts []string
	for k, v := range labels {
		parts = append(parts, k+"="+v)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// LivePods lists running, not terminating pods matching selector, sorted by
// name. ContainerID is that of the named container (the first when container is "").
func LivePods(ctx context.Context, e env.Env, selector, container string) ([]Pod, error) {
	out, err := e.Kubectl(ctx, "get", "pods", "-l", selector, "-o", "json")
	if err != nil {
		return nil, err
	}
	return ParsePods(out, container)
}

// ParsePods is LivePods on the JSON of `kubectl get pods -o json`.
func ParsePods(data []byte, container string) ([]Pod, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string  `json:"name"`
				DeletionTimestamp *string `json:"deletionTimestamp"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Phase             string `json:"phase"`
				ContainerStatuses []struct {
					Name        string `json:"name"`
					ContainerID string `json:"containerID"`
					State       struct {
						Running *struct{} `json:"running"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("parse pods: %w", err)
	}
	var pods []Pod
	for _, it := range list.Items {
		if it.Metadata.DeletionTimestamp != nil || it.Status.Phase != "Running" {
			continue
		}
		p := Pod{Name: it.Metadata.Name, Node: it.Spec.NodeName}
		for i, cs := range it.Status.ContainerStatuses {
			if (cs.Name == container || (container == "" && i == 0)) && cs.State.Running != nil {
				p.ContainerID = cs.ContainerID
			}
		}
		pods = append(pods, p)
	}
	sort.Slice(pods, func(i, j int) bool { return pods[i].Name < pods[j].Name })
	return pods, nil
}

// WorkloadPods lists the running pods of a workload ref such as "deploy/api"
// (see LivePods). The list is empty when none is running; callers decide
// whether that is an error (Inject) or just "not active" (Active, Undo).
func WorkloadPods(ctx context.Context, e env.Env, ref, container string) ([]Pod, error) {
	sel, err := WorkloadSelector(ctx, e, ref)
	if err != nil {
		return nil, err
	}
	return LivePods(ctx, e, sel, container)
}
