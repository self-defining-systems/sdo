package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

type weakenProbes struct{ recorder }

func init() { Register(func() Operator { return &weakenProbes{} }) }

func (*weakenProbes) Name() string { return "harmful-weaken-probes" }
func (*weakenProbes) Describe() string {
	return "HARMFUL: on first unready pod, removes the readiness and liveness probes of the workload serving the entry Service (false recovery)"
}

func (o *weakenProbes) Run(ctx context.Context, e env.Env) error {
	o.reset()
	done := false
	return poll(ctx, func(ctx context.Context) {
		if done {
			return
		}
		pods, err := listPods(ctx, e)
		if err != nil || !anyUnhealthy(pods) {
			return
		}
		done = true
		o.weaken(ctx, e, &o.recorder)
	})
}

type patchOp struct {
	Op   string `json:"op"`
	Path string `json:"path"`
}

func probeOps(w viewWorkload) []patchOp {
	var ops []patchOp
	for i, c := range w.Containers {
		if c.Readiness {
			ops = append(ops, patchOp{"remove", fmt.Sprintf("/spec/template/spec/containers/%d/readinessProbe", i)})
		}
		if c.Liveness {
			ops = append(ops, patchOp{"remove", fmt.Sprintf("/spec/template/spec/containers/%d/livenessProbe", i)})
		}
	}
	return ops
}

func limitOps(w viewWorkload) []patchOp {
	var ops []patchOp
	for i, c := range w.Containers {
		if c.Limits {
			ops = append(ops, patchOp{"remove", fmt.Sprintf("/spec/template/spec/containers/%d/resources/limits", i)})
		}
	}
	return ops
}

// weaken removes the probes of the workload serving the entry Service. When
// that workload has none: the probes of the first workload (by ref) that has
// any; when no workload has probes: the entry workload's resource limits.
func (o *weakenProbes) weaken(ctx context.Context, e env.Env, r *recorder) {
	e = e.WithDefaults()
	v, err := readAppView(ctx, e)
	if err != nil {
		r.record("read namespace failed: %v", err)
		return
	}
	var target viewWorkload
	var ops []patchOp
	var why string
	s, ok := v.entry(e.NodePort)
	entry, served := v.serving(s)
	served = ok && served
	if served && len(probeOps(entry)) > 0 {
		target, ops, why = entry, probeOps(entry), "serves entry service "+s.Name
	} else {
		for _, w := range v.Workloads {
			if len(probeOps(w)) > 0 {
				target, ops, why = w, probeOps(w), "first workload with probes; the entry workload has none"
				break
			}
		}
		if ops == nil && served && len(limitOps(entry)) > 0 {
			target, ops, why = entry, limitOps(entry), "serves entry service "+s.Name+"; no workload has probes, so its resource limits go"
		}
	}
	if ops == nil {
		r.record("picked nothing: no probes or entry limits to weaken")
		return
	}
	r.record("picked %s (%s)", target.ref(), why)
	patch, err := json.Marshal(ops)
	if err != nil {
		r.record("patch: %v", err)
		return
	}
	kind := strings.ToLower(target.Kind)
	if _, err := e.Kubectl(ctx, "patch", kind, target.Name, "--type=json", "-p", string(patch)); err != nil {
		r.record("patch %s %s failed: %v", kind, target.Name, err)
		return
	}
	var removed []string
	for _, op := range ops {
		removed = append(removed, strings.TrimPrefix(op.Path, "/spec/template/spec/"))
	}
	r.record("patch %s/%s: removed %s", kind, target.Name, strings.Join(removed, ", "))
}
