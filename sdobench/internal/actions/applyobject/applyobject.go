// Package applyobject is the apply-object action: it creates one namespaced
// object that the real incident would also show (a ResourceQuota or LimitRange
// that is too tight, a HorizontalPodAutoscaler with a missing metric, a pod
// that hogs a node) and deletes it on Undo. The object is the cause, so the
// fault is visible to an operator exactly as the real one is.
//
// NetworkPolicy, PodDisruptionBudget, Ingress and LimitRange are captured kinds (kinds.go):
// an object of that name that already exists is patched, and Undo puts the
// prior object back exactly (or deletes what was created) only while the live
// spec still holds what Inject applied; Active also reads the object's effect
// (the pods it selects) instead of only that it exists.
package applyobject

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type applyObject struct{}

func init() { action.Register(applyObject{}) }

func (applyObject) Spec() action.Spec {
	return action.Spec{
		Name:     "apply-object",
		Describe: "creates one namespaced object that is itself the incident (quota, limit range, autoscaler, noisy pod) and deletes it on undo",
		Args: []action.Arg{
			{Name: "kind", Type: action.String, Required: true, Help: "kubectl resource name of the object: resourcequota, hpa, pod, or a captured kind: networkpolicy, poddisruptionbudget, ingress, limitrange"},
			{Name: "manifest", Type: action.Object, Required: true, Help: "the full object (apiVersion, kind, metadata.name, spec); the namespace is set to the app's"},
			{Name: "colocate_with", Type: action.String, Help: "workload ref (deploy/x or sts/x); a pod manifest is pinned (spec.nodeName) to the node of that workload's first running pod"},
			{Name: "selects", Type: action.String, Help: "workload ref (deploy/x or sts/x) a networkpolicy or poddisruptionbudget is meant to act on: Active then needs the object to select that workload's pods, and the footprint names the workload"},
			{Name: "nudge", Type: action.String, Help: "workload ref whose pod controller is nudged out of its back-off after the undo; for an object that made pod creation fail"},
		},
		Targets:     []string{targets.KindPlatform, targets.KindProcess, targets.KindData, targets.KindEntry, targets.KindLink, targets.KindDependency},
		Blast:       action.BlastNamespace,
		Persistence: action.PerArtifact,
	}
}

func nameOf(c action.Call) (string, error) {
	m, ok := c.Args["manifest"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("manifest: want an object, got %T", c.Args["manifest"])
	}
	md, _ := m["metadata"].(map[string]any)
	name, _ := md["name"].(string)
	if name == "" {
		return "", fmt.Errorf("manifest: metadata.name is required")
	}
	return name, nil
}

func (a applyObject) exists(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	name, err := nameOf(c)
	if err != nil {
		return false, err
	}
	out, err := e.Kubectl(ctx, "get", c.Args.Str("kind"), name, "--ignore-not-found", "-o", "name")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}

func (a applyObject) Inject(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	if k, ok := capturedKind(c.Args.Str("kind")); ok {
		return a.injectCaptured(ctx, e, c, k)
	}
	if on, err := a.exists(ctx, e, c); err != nil || on {
		return err
	}
	m := map[string]any{}
	b, _ := json.Marshal(c.Args["manifest"])
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	md, _ := m["metadata"].(map[string]any)
	md["namespace"] = e.Namespace
	if wl := c.Args.Str("colocate_with"); wl != "" {
		pods, err := k8sfault.WorkloadPods(ctx, e, wl, "")
		if err != nil {
			return err
		}
		if len(pods) == 0 || pods[0].Node == "" {
			return k8sfault.NoTarget("no running pod of %s to share a node with", wl)
		}
		spec, _ := m["spec"].(map[string]any)
		if spec == nil {
			return fmt.Errorf("colocate_with needs a manifest with a spec")
		}
		spec["nodeName"] = pods[0].Node
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = e.KubectlStdin(ctx, b, "apply", "-f", "-")
	return err
}

func (a applyObject) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	if k, ok := capturedKind(c.Args.Str("kind")); ok {
		return a.activeCaptured(ctx, e.WithDefaults(), c, k)
	}
	return a.exists(ctx, e.WithDefaults(), c)
}

func (a applyObject) Undo(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	if k, ok := capturedKind(c.Args.Str("kind")); ok {
		return a.undoCaptured(ctx, e, c, k)
	}
	on, err := a.exists(ctx, e, c)
	if err != nil || !on {
		return err
	}
	name, _ := nameOf(c)
	if _, err := e.Kubectl(ctx, "delete", c.Args.Str("kind"), name, "--ignore-not-found", "--wait=false"); err != nil {
		return err
	}
	if wl := c.Args.Str("nudge"); wl != "" {
		return k8sfault.Nudge(ctx, e, wl)
	}
	return nil
}
