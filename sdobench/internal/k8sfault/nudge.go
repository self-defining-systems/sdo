package k8sfault

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Nudge makes a pod controller retry now. After pod creation fails (for
// example an admission webhook rejected it), a ReplicaSet or StatefulSet backs
// off for minutes, so removing the cause alone brings the pods back late. The
// nudge adds and removes an annotation on the controller object, which wakes
// it and leaves the object as it was.
//
// ref is a workload such as "deploy/api" (its ReplicaSets are nudged) or
// "sts/db". Objects that no longer exist are skipped.
//
// A StatefulSet does not replace a pod that is stuck from a bad revision
// (Pending, crash-looping) even after the revision is rolled back, so for a
// StatefulSet the nudge also deletes pods that are not Ready and do not belong
// to the current revision; the controller then recreates them from the good one.
func Nudge(ctx context.Context, e env.Env, ref string) error {
	owners := []string{ref}
	if strings.HasPrefix(ref, "deploy/") {
		sel, err := WorkloadSelector(ctx, e, ref)
		if err != nil {
			return IgnoreNotFound(err)
		}
		out, err := e.Kubectl(ctx, "get", "rs", "-l", sel, "-o", "name")
		if err != nil {
			return err
		}
		owners = strings.Fields(string(out))
	}
	for _, o := range owners {
		if _, err := e.Kubectl(ctx, "annotate", o, "resync=1", "--overwrite"); err != nil {
			return IgnoreNotFound(err)
		}
		if _, err := e.Kubectl(ctx, "annotate", o, "resync-"); err != nil {
			return IgnoreNotFound(err)
		}
	}
	if strings.HasPrefix(ref, "sts/") {
		return deleteStuckStatefulSetPods(ctx, e, ref)
	}
	return nil
}

func deleteStuckStatefulSetPods(ctx context.Context, e env.Env, ref string) error {
	// A change made just before (a rollback) is not in the status until the
	// controller has observed it; wait for that, or the bad revision looks current.
	for i := 0; i < 15; i++ {
		out, err := e.Kubectl(ctx, "get", ref, "-o", "jsonpath={.metadata.generation}/{.status.observedGeneration}")
		if err != nil {
			return IgnoreNotFound(err)
		}
		gen, obs, _ := strings.Cut(strings.TrimSpace(string(out)), "/")
		if gen == obs {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	out, err := e.Kubectl(ctx, "get", ref, "-o", "jsonpath={.status.updateRevision}")
	if err != nil {
		return IgnoreNotFound(err)
	}
	rev := strings.TrimSpace(string(out))
	sel, err := WorkloadSelector(ctx, e, ref)
	if err != nil || rev == "" {
		return IgnoreNotFound(err)
	}
	out, err = e.Kubectl(ctx, "get", "pods", "-l", sel, "-o", "json")
	if err != nil {
		return err
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return err
	}
	for _, p := range list.Items {
		ready := false
		for _, c := range p.Status.Conditions {
			ready = ready || (c.Type == "Ready" && c.Status == "True")
		}
		if h := p.Metadata.Labels["controller-revision-hash"]; !ready && h != "" && h != rev {
			if _, err := e.Kubectl(ctx, "delete", "pod", p.Metadata.Name, "--wait=false", "--ignore-not-found"); err != nil {
				return err
			}
		}
	}
	return nil
}
