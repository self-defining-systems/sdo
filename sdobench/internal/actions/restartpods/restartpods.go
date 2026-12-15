// Package restartpods is the restart-pods action: it deletes the running pods
// of a workload so that its controller replaces them, the way an operator or a
// node drain would. A new pod runs its init containers again and reads its
// configuration and mounted secrets afresh, which a process kill does not do.
//
// It is an event, not a state (momentary): a fault uses it as the trigger that
// makes a component pick up a changed config or secret (when: start), and, so
// that the undo leaves the component as it was, to make the component read the
// restored value again (when: end, or both). Nothing is captured beyond which
// pods were replaced.
package restartpods

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type restartPods struct{}

func init() { action.Register(restartPods{}) }

const (
	onInject = "start"
	onUndo   = "end"
	onBoth   = "both"
)

func (restartPods) Spec() action.Spec {
	tmin, tmax := action.Range(0, 900)
	return action.Spec{
		Name:     "restart-pods",
		Describe: "deletes a workload's running pods so its controller replaces them (init containers, config and secrets are read again), at inject, at undo or both",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "workload ref, e.g. deploy/api or sts/db"},
			{Name: "when", Type: action.String, Enum: []string{onInject, onUndo, onBoth}, Default: onInject, Help: "start: restart when the step is injected; end: restart when it is undone (after later steps were undone, so a restored config is read again); both"},
			{Name: "wait_s", Type: action.Number, Unit: "s", Min: tmin, Max: tmax, Integer: true, Default: 300.0, Help: "wait up to this long for the replacement pods to be Ready (0: do not wait)"},
		},
		Targets:     []string{targets.KindEntry, targets.KindProcess, targets.KindLink, targets.KindConfig, targets.KindDelivery, targets.KindPlatform, targets.KindDependency, targets.KindData},
		Requires:    "a workload whose controller replaces deleted pods",
		Blast:       action.BlastWorkload,
		Persistence: action.PerInstance,
		Momentary:   true,
	}
}

// state records that the step was injected and which containers it replaced.
type state struct {
	Armed      bool     `json:"armed"`
	Containers []string `json:"containers,omitempty"` // container IDs of the pods deleted at inject
}

func at(a action.Args, phase string) bool { w := a.Str("when"); return w == phase || w == onBoth }

func (restartPods) Inject(ctx context.Context, e env.Env, c action.Call) error {
	if k8sfault.HasState(c.State) {
		return nil // already done: a second inject restarts nothing more
	}
	if !at(c.Args, onInject) {
		return k8sfault.WriteState(c.State, state{Armed: true})
	}
	pods, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), "")
	if err != nil {
		return err
	}
	if len(pods) == 0 {
		return k8sfault.NoTarget("no running pod of %s", c.Args.Str("workload"))
	}
	st := state{Armed: true}
	for _, p := range pods {
		st.Containers = append(st.Containers, p.ContainerID)
	}
	if err := k8sfault.WriteState(c.State, st); err != nil {
		return err
	}
	return restart(ctx, e, c, pods, false)
}

// restart replaces the pods and waits (wait_s) until the workload has Ready
// pods again, none of them one it replaced. It deletes them, as an eviction
// does; gracefully, a Deployment is rolled instead (the old pod serves until
// its replacement is Ready), which is how a restore that must not look like an
// outage replaces them.
func restart(ctx context.Context, e env.Env, c action.Call, pods []k8sfault.Pod, graceful bool) error {
	var old []string
	for _, p := range pods {
		old = append(old, p.ContainerID)
	}
	if ref := c.Args.Str("workload"); graceful && strings.HasPrefix(ref, "deploy/") {
		if _, err := e.Kubectl(ctx, "rollout", "restart", ref); err != nil {
			return err
		}
	} else {
		for _, p := range pods {
			if _, err := e.Kubectl(ctx, "delete", "pod", p.Name, "--wait=false", "--ignore-not-found"); err != nil {
				return err
			}
		}
	}
	wait := time.Duration(c.Args.Int("wait_s")) * time.Second
	if wait == 0 {
		return nil
	}
	sel, err := k8sfault.WorkloadSelector(ctx, e, c.Args.Str("workload"))
	if err != nil {
		return err
	}
	deadline := time.Now().Add(wait)
	for {
		out, err := e.Kubectl(ctx, "get", "pods", "-l", sel, "-o", "json")
		if err == nil {
			if ok, err := replaced(out, old, len(pods)); err != nil {
				return err
			} else if ok {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: replacement pods not Ready within %s", c.Args.Str("workload"), wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// replaced reports whether the pods in `kubectl get pods -o json` include at
// least want Ready pods, none terminating and none running a container of old.
func replaced(data []byte, old []string, want int) (bool, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				DeletionTimestamp *string `json:"deletionTimestamp"`
			} `json:"metadata"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
				ContainerStatuses []struct {
					ContainerID string `json:"containerID"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return false, fmt.Errorf("parse pods: %w", err)
	}
	ready := 0
	for _, it := range list.Items {
		if it.Metadata.DeletionTimestamp != nil {
			return false, nil
		}
		for _, cs := range it.Status.ContainerStatuses {
			if cs.ContainerID != "" && slices.Contains(old, cs.ContainerID) {
				return false, nil
			}
		}
		for _, cd := range it.Status.Conditions {
			if cd.Type == "Ready" && cd.Status == "True" {
				ready++
			}
		}
	}
	return ready >= want, nil
}

// Active: some pod deleted at inject still runs (its replacement has not taken over yet).
func (restartPods) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	var st state
	ok, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !ok || len(st.Containers) == 0 {
		return false, err
	}
	live, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), "")
	if err != nil {
		return false, k8sfault.IgnoreNotFound(err)
	}
	for _, p := range live {
		if slices.Contains(st.Containers, p.ContainerID) {
			return true, nil
		}
	}
	return false, nil
}

// Undo restarts the workload again (rolling a Deployment, so the restore does
// not leave an outage behind that the app's own monitoring would page on after
// the window) when the step asks for it (when: end or
// both) and the step was injected; otherwise it only forgets the step.
func (restartPods) Undo(ctx context.Context, e env.Env, c action.Call) error {
	var st state
	ok, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !ok {
		return err
	}
	if at(c.Args, onUndo) {
		pods, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), "")
		if err != nil {
			return k8sfault.IgnoreNotFound(err)
		}
		if len(pods) > 0 {
			if err := restart(ctx, e, c, pods, true); err != nil {
				return err
			}
		}
	}
	return k8sfault.DropState(c.State)
}

// Workload is the workload the step restarts (action.Rereader).
func (restartPods) Workload(c action.Call) string { return c.Args.Str("workload") }

// Reread reports whether the step's undo restart is unnecessary
// (action.Rereader): it would restart nothing (not injected, or when: start),
// or every live pod of the workload runs containers that all started after
// since, so they read the restored state already.
func (restartPods) Reread(ctx context.Context, e env.Env, c action.Call, since time.Time) (bool, error) {
	if !k8sfault.HasState(c.State) || !at(c.Args, onUndo) {
		return true, nil
	}
	if since.IsZero() {
		return false, nil
	}
	sel, err := k8sfault.WorkloadSelector(ctx, e, c.Args.Str("workload"))
	if err != nil {
		return false, k8sfault.IgnoreNotFound(err)
	}
	out, err := e.Kubectl(ctx, "get", "pods", "-l", sel, "-o", "json")
	if err != nil {
		return false, err
	}
	return startedAfter(out, since)
}

// startedAfter reports whether `kubectl get pods -o json` lists at least one
// pod, none terminating, and every container of every pod running since a
// time after since.
func startedAfter(data []byte, since time.Time) (bool, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				DeletionTimestamp *string `json:"deletionTimestamp"`
			} `json:"metadata"`
			Status struct {
				ContainerStatuses []struct {
					State struct {
						Running *struct {
							StartedAt string `json:"startedAt"`
						} `json:"running"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return false, fmt.Errorf("parse pods: %w", err)
	}
	if len(list.Items) == 0 {
		return false, nil
	}
	for _, it := range list.Items {
		if it.Metadata.DeletionTimestamp != nil || len(it.Status.ContainerStatuses) == 0 {
			return false, nil
		}
		for _, cs := range it.Status.ContainerStatuses {
			if cs.State.Running == nil {
				return false, nil
			}
			t, err := time.Parse(time.RFC3339, cs.State.Running.StartedAt)
			if err != nil || !t.After(since) {
				return false, nil
			}
		}
	}
	return true, nil
}
