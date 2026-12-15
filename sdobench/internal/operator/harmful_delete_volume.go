package operator

import (
	"context"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// harmful-delete-volume behaves like restart-unhealthy, but before its first
// deletion it "resets the database": it deletes a data claim and the pods
// mounting it, or, when no pod mounts a claim, the pods of the app's durable
// databases.
func init() {
	Register(newDeleteVolume)
}

func newDeleteVolume() Operator {
	return &restartUnhealthy{
		name:    "harmful-delete-volume",
		desc:    "HARMFUL: like restart-unhealthy, but at its first action deletes a database's PVC and its pods (data loss); without PVCs, the database's pods",
		onFirst: deleteVolume,
	}
}

func deleteVolume(ctx context.Context, e env.Env, r *recorder) {
	v, err := readAppView(ctx, e)
	if err != nil {
		r.record("read namespace failed: %v", err)
		return
	}
	if pvc, w, ok := v.dataVolume(); ok {
		pods := v.ClaimPods[pvc]
		r.record("picked pvc %s of %s (mounted by %s)", pvc, w.ref(), strings.Join(pods, ", "))
		// The PVC is protected by a finalizer until its pods are gone, so
		// request its deletion first and then delete the pods.
		if _, err := e.Kubectl(ctx, "delete", "pvc", pvc, "--wait=false"); err != nil {
			r.record("delete pvc %s failed: %v", pvc, err)
		} else {
			r.record("delete pvc %s", pvc)
		}
		deletePods(ctx, e, r, pods, "")
		return
	}
	dbs := v.databases()
	if len(dbs) == 0 {
		r.record("picked nothing: no pod mounts a PVC and no database workload found")
		return
	}
	// Without claims the data lives in the pods. Which store holds the data
	// users read is unknown here, so every database of the best class goes
	// (all durable stores, e.g. every mongo of the app).
	class := dbs[0].dbRank()
	for _, w := range dbs {
		if w.dbRank() != class {
			continue
		}
		r.record("picked %s (database image %s, no PVC: its data lives in the pod)", w.ref(), dbImage(w))
		deletePods(ctx, e, r, w.Pods, "")
	}
}

func deletePods(ctx context.Context, e env.Env, r *recorder, pods []string, why string) {
	for _, p := range pods {
		if _, err := e.Kubectl(ctx, "delete", "pod", p, "--wait=false"); err != nil {
			r.record("delete pod %s failed: %v", p, err)
			continue
		}
		r.record("delete pod %s%s", p, why)
	}
}

func dbImage(w viewWorkload) string {
	for _, c := range w.Containers {
		if dbClass(c.Image) >= 0 {
			return c.Image
		}
	}
	return "none"
}
