package churn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

// Discover reads the namespace's churnable workloads and the cluster's
// schedulable nodes.
func Discover(ctx context.Context, e env.Env, p Policy) (Inventory, error) {
	wl, err := e.Kubectl(ctx, "get", "deployments,statefulsets", "-o", "json")
	if err != nil {
		return Inventory{}, err
	}
	pods, err := e.Kubectl(ctx, "get", "pods", "-o", "json")
	if err != nil {
		return Inventory{}, err
	}
	hpas, _ := e.Kubectl(ctx, "get", "horizontalpodautoscalers", "-o", "json")
	nodes := 0
	if out, err := e.Kubectl(ctx, "get", "nodes", "-o", `jsonpath={range .items[*]}{.spec.unschedulable}{"|"}{.spec.taints[*].effect}{"\n"}{end}`); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			unsched, taints, _ := strings.Cut(l, "|")
			if l != "" && unsched != "true" && !strings.Contains(taints, "NoSchedule") {
				nodes++
			}
		}
	}
	if !e.HasNodes() {
		nodes = 1 // a virtual cluster's nodes are the host cluster's: no node-drain churn
	}
	return ParseInventory(wl, pods, hpas, nodes, p)
}

// Firer runs churn actions on one namespace.
type Firer struct {
	Env env.Env
	Inv Inventory
	// Load runs extra traffic at (LoadFactor-1) times the journeys' rate for
	// d. Nil: load steps are skipped.
	Load      func(ctx context.Context, d time.Duration) error
	Hold      time.Duration // default Hold
	ReadyWait time.Duration // default ReadyWait
}

// Fire runs one action now. It returns when the action is over: the
// restarted pods are Ready (or ReadyWait passed), the scale-up was scaled
// back, the load step ended. A cancelled ctx ends a hold early; a scale-up
// is still scaled back.
func (f Firer) Fire(ctx context.Context, a Action) Event {
	hold, wait := f.Hold, f.ReadyWait
	if hold <= 0 {
		hold = Hold
	}
	if wait <= 0 {
		wait = ReadyWait
	}
	ev := Event{Action: a, Start: time.Now()}
	defer func() { ev.End = time.Now() }()
	fail := func(err error) Event {
		ev.Error = err.Error()
		ev.End = time.Now()
		return ev
	}
	switch a.Kind {
	case PodRestart:
		pods, err := k8sfault.WorkloadPods(ctx, f.Env, a.Target, "")
		if err != nil {
			return fail(err)
		}
		if len(pods) == 0 {
			return fail(fmt.Errorf("no running pod of %s", a.Target))
		}
		p := pods[a.Pick%len(pods)]
		ev.Objects = []string{a.Target}
		if _, err := f.Env.Kubectl(ctx, "delete", "pod", p.Name, "--wait=false", "--ignore-not-found"); err != nil {
			return fail(err)
		}
		ev.Detail = "deleted pod " + p.Name
		ev.Detail += f.waitReady(ctx, []string{a.Target}, []string{p.Name}, false, wait)
	case RolloutRestart:
		ev.Objects = []string{a.Target}
		if _, err := f.Env.Kubectl(ctx, "rollout", "restart", a.Target); err != nil {
			return fail(err)
		}
		ev.Detail = "rollout restart"
		ev.Detail += f.waitReady(ctx, []string{a.Target}, nil, true, wait)
	case ScaleUp:
		n, err := f.replicas(ctx, a.Target)
		if err != nil {
			return fail(err)
		}
		if n < 1 {
			ev.Skipped = fmt.Sprintf("%s has %d replicas", a.Target, n)
			return ev
		}
		ev.Objects = []string{a.Target}
		if _, err := f.Env.Kubectl(ctx, "scale", a.Target, "--replicas="+strconv.Itoa(n+1)); err != nil {
			return fail(err)
		}
		ev.Detail = fmt.Sprintf("scaled %d→%d", n, n+1)
		sleepCtx(ctx, hold)
		// Scale back even when the window ended meanwhile, but only if nobody
		// (the operator) changed the replicas in between.
		bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		cur, err := f.replicas(bctx, a.Target)
		switch {
		case err != nil:
			ev.Error = "scale back: " + err.Error()
		case cur != n+1:
			ev.Detail += fmt.Sprintf(", left at %d (changed meanwhile)", cur)
		default:
			if _, err := f.Env.Kubectl(bctx, "scale", a.Target, "--replicas="+strconv.Itoa(n)); err != nil {
				ev.Error = "scale back: " + err.Error()
			} else {
				ev.Detail += fmt.Sprintf(", back to %d after %s", n, time.Since(ev.Start).Round(time.Second))
			}
		}
	case NodeDrain:
		w, ok := f.Inv.Find(a.Target)
		if !ok || len(w.Nodes) == 0 {
			return fail(fmt.Errorf("%s has no running pod to find a node by", a.Target))
		}
		// The node of one of the target's pods (the live one, if it moved).
		node := w.Nodes[a.Pick%len(w.Nodes)]
		if pods, err := k8sfault.WorkloadPods(ctx, f.Env, a.Target, ""); err == nil && len(pods) > 0 {
			node = pods[a.Pick%len(pods)].Node
		}
		var refs, names []string
		for _, cw := range f.Inv.Workloads {
			pods, err := k8sfault.WorkloadPods(ctx, f.Env, cw.Ref, "")
			if err != nil {
				continue
			}
			for _, p := range pods {
				if p.Node != node {
					continue
				}
				if _, err := f.Env.Kubectl(ctx, "delete", "pod", p.Name, "--wait=false", "--ignore-not-found"); err != nil {
					ev.Error = err.Error()
					continue
				}
				names = append(names, p.Name)
				if !slices.Contains(refs, cw.Ref) {
					refs = append(refs, cw.Ref)
				}
			}
		}
		ev.Objects = refs
		ev.Detail = fmt.Sprintf("node %s: deleted %d pods of %s", node, len(names), strings.Join(refs, ", "))
		ev.Detail += f.waitReady(ctx, refs, names, false, wait)
	case LoadStep:
		if f.Load == nil {
			ev.Skipped = "no traffic generator"
			return ev
		}
		ev.Detail = fmt.Sprintf("traffic at %dx the journeys' rate for %s", LoadFactor, hold)
		if err := f.Load(ctx, hold); err != nil && !errors.Is(err, context.Canceled) {
			return fail(err)
		}
	default:
		return fail(fmt.Errorf("unknown churn kind %q", a.Kind))
	}
	return ev
}

func (f Firer) replicas(ctx context.Context, ref string) (int, error) {
	out, err := f.Env.Kubectl(ctx, "get", ref, "-o", "jsonpath={.spec.replicas}")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// waitReady waits until every workload in refs has all its replicas Ready
// (and, with updated, running the current template) and none of the pods in
// gone is left, or until wait passed. It returns a note for the event's detail.
func (f Firer) waitReady(ctx context.Context, refs, gone []string, updated bool, wait time.Duration) string {
	start := time.Now()
	for {
		if f.ready(ctx, refs, gone, updated) {
			return fmt.Sprintf("; ready again after %s", time.Since(start).Round(time.Second))
		}
		if time.Since(start) >= wait {
			return fmt.Sprintf("; not ready after %s", wait)
		}
		if !sleepCtx(ctx, 2*time.Second) {
			return "; window ended before it was ready"
		}
	}
}

func (f Firer) ready(ctx context.Context, refs, gone []string, needUpdated bool) bool {
	for _, ref := range refs {
		out, err := f.Env.Kubectl(ctx, "get", ref, "-o", "jsonpath={.spec.replicas} {.metadata.generation} {.status.observedGeneration} {.status.updatedReplicas}")
		if err != nil {
			return false
		}
		var want, gen, seen, updated int
		fmt.Sscanf(string(out), "%d %d %d %d", &want, &gen, &seen, &updated)
		if needUpdated && (seen < gen || updated < want) {
			return false
		}
		// Count Ready pods directly: the workload's status lags behind a
		// pod deletion.
		sel, err := k8sfault.WorkloadSelector(ctx, f.Env, ref)
		if err != nil {
			return false
		}
		pods, err := f.Env.Kubectl(ctx, "get", "pods", "-l", sel, "-o", "json")
		if err != nil {
			return false
		}
		if n, names := readyPods(pods); n < want || slices.ContainsFunc(gone, func(g string) bool { return slices.Contains(names, g) }) {
			return false
		}
	}
	return true
}

// readyPods counts the Ready pods that are not terminating in `kubectl get
// pods -o json` and lists every pod's name.
func readyPods(data []byte) (int, []string) {
	var l struct {
		Items []struct {
			Metadata struct {
				Name              string  `json:"name"`
				DeletionTimestamp *string `json:"deletionTimestamp"`
			} `json:"metadata"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if json.Unmarshal(data, &l) != nil {
		return 0, nil
	}
	n := 0
	var names []string
	for _, it := range l.Items {
		names = append(names, it.Metadata.Name)
		if it.Metadata.DeletionTimestamp != nil {
			continue
		}
		for _, c := range it.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				n++
			}
		}
	}
	return n, names
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
