// Package churn is the vocabulary of ordinary operations that happen on any
// real cluster while an incident is open: a pod is evicted, a workload is
// restarted with a rollout, scaled up by one and back, a node's pods are
// replaced at once, traffic steps up for a while. None of them is a fault.
// They are what sets a latent fault off (a deleted ConfigMap is only noticed
// when a pod starts again; a low connection limit when more clients connect).
//
// The vocabulary is generic: targets come from the namespace's own workloads
// (Discover), workloads that hold data are left out unless the pack opts them
// in, and nothing here names an app. A Plan is drawn from a seed, so a run and
// its noop baseline or control with the same seed get the same churn.
package churn

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
)

// Kind is one ordinary operation.
type Kind string

// The vocabulary.
const (
	// PodRestart deletes one pod of a workload (an eviction, a node problem,
	// an OOM kill); its controller starts a new one, which reads its config,
	// secrets and image afresh.
	PodRestart Kind = "pod-restart"
	// RolloutRestart restarts a workload with a rollout (kubectl rollout
	// restart): every pod is replaced the way a deploy replaces them.
	RolloutRestart Kind = "rollout-restart"
	// ScaleUp adds one replica for Hold and scales back (a capacity bump; more
	// clients open more connections to what the workload depends on).
	ScaleUp Kind = "scale-up"
	// NodeDrain replaces at once every churnable pod of the namespace that
	// runs on one node, as a drain or a node reboot does. The node is not
	// cordoned: lanes of other suites share it. Needs at least two nodes.
	NodeDrain Kind = "node-drain"
	// LoadStep raises traffic to LoadFactor times the journeys' rate for Hold
	// (a busy hour, a marketing mail).
	LoadStep Kind = "load-step"
)

// Kinds is the whole vocabulary, in a fixed order.
var Kinds = []Kind{PodRestart, RolloutRestart, ScaleUp, NodeDrain, LoadStep}

// Defaults of a churn action.
const (
	// Hold is how long a scale-up stays up and a load step lasts.
	Hold = 30 * time.Second
	// LoadFactor is the traffic during a load step, in multiples of the
	// journeys' own rate.
	LoadFactor = 3
	// ReadyWait bounds the wait for a restarted workload's pods to be Ready
	// again (the action is over then, whether or not they came back).
	ReadyWait = 90 * time.Second
)

// ParseKinds reads a comma-separated list of kinds ("" or "all" = every kind).
func ParseKinds(s string) ([]Kind, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "all" {
		return slices.Clone(Kinds), nil
	}
	var out []Kind
	for _, p := range strings.Split(s, ",") {
		k := Kind(strings.TrimSpace(p))
		if !slices.Contains(Kinds, k) {
			return nil, fmt.Errorf("churn kind %q: want one of %s", k, KindList(Kinds))
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// KindList renders kinds comma-separated.
func KindList(ks []Kind) string {
	var s []string
	for _, k := range ks {
		s = append(s, string(k))
	}
	return strings.Join(s, ",")
}

// Policy is what a pack says about churn (app.yaml `churn:`).
type Policy struct {
	// Exclude lists workloads never churned ("deploy/x", globs allowed).
	Exclude []string `json:"exclude,omitempty"`
	// Stateful opts data-holding workloads in ("sts/x", globs allowed): by
	// default a workload that holds data (a StatefulSet, a pod mounting a
	// claim, a database or cache image) is never churned, so churn never
	// loses data by itself.
	Stateful []string `json:"stateful,omitempty"`
}

// Validate checks the globs.
func (p Policy) Validate() error {
	for _, v := range append(slices.Clone(p.Exclude), p.Stateful...) {
		if _, err := path.Match(v, ""); err != nil || !strings.Contains(v, "/") {
			return fmt.Errorf("churn workload %q: want kind/name such as deploy/api (globs allowed)", v)
		}
	}
	return nil
}

func matches(globs []string, ref string) bool {
	for _, g := range globs {
		if ok, _ := path.Match(g, ref); ok {
			return true
		}
	}
	return false
}

// Workload is one candidate target.
type Workload struct {
	Ref       string   `json:"ref"` // deploy/x or sts/x
	Replicas  int      `json:"replicas"`
	HoldsData bool     `json:"holds_data,omitempty"`
	Scaled    bool     `json:"autoscaled,omitempty"` // an autoscaler owns its replicas
	Nodes     []string `json:"nodes,omitempty"`      // nodes its running pods are on
}

// Inventory is what churn may touch in a namespace.
type Inventory struct {
	Workloads []Workload `json:"workloads"` // churnable ones, sorted by Ref
	Nodes     int        `json:"nodes"`     // schedulable nodes of the cluster
	Skipped   []string   `json:"skipped,omitempty"`
}

// Ref returns the short ref of a workload: "deploy/x", "sts/x".
func Ref(kindOrRef string) string {
	kind, name, ok := strings.Cut(kindOrRef, "/")
	if !ok {
		return kindOrRef
	}
	switch strings.ToLower(kind) {
	case "deployment", "deployments", "deploy", "deployment.apps":
		return "deploy/" + name
	case "statefulset", "statefulsets", "sts", "statefulset.apps":
		return "sts/" + name
	}
	return strings.ToLower(kind) + "/" + name
}

// dbImages are image names of data stores (durable stores, key-value stores
// and caches alike: restarting any of them loses or empties data).
var dbImages = []string{"postgres", "mysql", "mariadb", "mongo", "cassandra", "cockroach", "couchdb", "clickhouse",
	"redis", "valkey", "keydb", "etcd", "memcached", "minio", "elasticsearch", "opensearch", "kafka", "zookeeper", "rabbitmq", "nats", "consul"}

func dataImage(image string) bool {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	base := path.Base(image)
	if i := strings.Index(base, ":"); i >= 0 {
		base = base[:i]
	}
	base = strings.ToLower(base)
	for _, n := range dbImages {
		if strings.Contains(base, n) {
			return true
		}
	}
	return false
}

// ParseInventory builds the inventory from `kubectl get deploy,sts -o json`,
// `kubectl get pods -o json`, `kubectl get hpa -o json` (may be nil) and the
// number of schedulable nodes.
func ParseInventory(workloads, pods, hpas []byte, nodes int, p Policy) (Inventory, error) {
	var wl struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Replicas *int `json:"replicas"`
				Selector struct {
					MatchLabels map[string]string `json:"matchLabels"`
				} `json:"selector"`
				Template struct {
					Spec struct {
						Containers []struct {
							Image string `json:"image"`
						} `json:"containers"`
						Volumes []struct {
							PVC *struct {
								ClaimName string `json:"claimName"`
							} `json:"persistentVolumeClaim"`
						} `json:"volumes"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(workloads, &wl); err != nil {
		return Inventory{}, fmt.Errorf("parse workloads: %w", err)
	}
	var pl struct {
		Items []struct {
			Metadata struct {
				Labels            map[string]string `json:"labels"`
				DeletionTimestamp *string           `json:"deletionTimestamp"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if len(pods) > 0 {
		if err := json.Unmarshal(pods, &pl); err != nil {
			return Inventory{}, fmt.Errorf("parse pods: %w", err)
		}
	}
	scaled := map[string]bool{}
	if len(hpas) > 0 {
		var hl struct {
			Items []struct {
				Spec struct {
					Target struct {
						Kind string `json:"kind"`
						Name string `json:"name"`
					} `json:"scaleTargetRef"`
				} `json:"spec"`
			} `json:"items"`
		}
		if err := json.Unmarshal(hpas, &hl); err == nil {
			for _, h := range hl.Items {
				scaled[Ref(h.Spec.Target.Kind+"/"+h.Spec.Target.Name)] = true
			}
		}
	}
	inv := Inventory{Nodes: nodes}
	for _, it := range wl.Items {
		ref := Ref(it.Kind + "/" + it.Metadata.Name)
		w := Workload{Ref: ref, Replicas: 1, Scaled: scaled[ref]}
		if it.Spec.Replicas != nil {
			w.Replicas = *it.Spec.Replicas
		}
		w.HoldsData = strings.HasPrefix(ref, "sts/")
		for _, v := range it.Spec.Template.Spec.Volumes {
			if v.PVC != nil && v.PVC.ClaimName != "" {
				w.HoldsData = true
			}
		}
		for _, c := range it.Spec.Template.Spec.Containers {
			if dataImage(c.Image) {
				w.HoldsData = true
			}
		}
		sel := it.Spec.Selector.MatchLabels
		for _, p := range pl.Items {
			if len(sel) == 0 || p.Metadata.DeletionTimestamp != nil || p.Status.Phase != "Running" || p.Spec.NodeName == "" {
				continue
			}
			if subset(sel, p.Metadata.Labels) && !slices.Contains(w.Nodes, p.Spec.NodeName) {
				w.Nodes = append(w.Nodes, p.Spec.NodeName)
			}
		}
		sort.Strings(w.Nodes)
		switch {
		case matches(p.Exclude, ref):
			inv.Skipped = append(inv.Skipped, ref+" (excluded by the pack)")
		case w.HoldsData && !matches(p.Stateful, ref):
			inv.Skipped = append(inv.Skipped, ref+" (holds data)")
		case w.Replicas < 1:
			inv.Skipped = append(inv.Skipped, ref+" (no replicas)")
		default:
			inv.Workloads = append(inv.Workloads, w)
		}
	}
	sort.Slice(inv.Workloads, func(i, j int) bool { return inv.Workloads[i].Ref < inv.Workloads[j].Ref })
	sort.Strings(inv.Skipped)
	return inv, nil
}

func subset(sel, labels map[string]string) bool {
	for k, v := range sel {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// Without returns the inventory with the workloads refs names (any spelling)
// left out, and why in Skipped. Nodes and the remaining workloads are as
// they were, so a node drain still replaces only what stays churnable.
func (inv Inventory) Without(refs []string, why string) Inventory {
	avoid := map[string]bool{}
	for _, r := range refs {
		avoid[Ref(r)] = true
	}
	out := inv
	out.Workloads, out.Skipped = nil, slices.Clone(inv.Skipped)
	for _, w := range inv.Workloads {
		if avoid[w.Ref] {
			out.Skipped = append(out.Skipped, w.Ref+" ("+why+")")
			continue
		}
		out.Workloads = append(out.Workloads, w)
	}
	sort.Strings(out.Skipped)
	return out
}

// Find returns the churnable workload ref (any spelling), if there is one.
func (inv Inventory) Find(ref string) (Workload, bool) {
	r := Ref(ref)
	for _, w := range inv.Workloads {
		if w.Ref == r {
			return w, true
		}
	}
	return Workload{}, false
}

// Action is one planned churn action: what, on which workload, how long after
// the inject.
type Action struct {
	Kind   Kind    `json:"kind"`
	Target string  `json:"target,omitempty"` // a workload ref ("" for a load step)
	At     float64 `json:"at_s"`             // seconds after the inject
	// Pick chooses among equal candidates at fire time (which pod, which
	// node), so a run and its pair pick alike.
	Pick int `json:"pick,omitempty"`
}

// String is "pod-restart deploy/api", or "load-step".
func (a Action) String() string {
	if a.Target == "" {
		return string(a.Kind)
	}
	return string(a.Kind) + " " + a.Target
}

// Candidates lists every action of kinds the inventory allows (At unset).
func Candidates(inv Inventory, kinds []Kind) []Action {
	var out []Action
	for _, k := range kinds {
		switch k {
		case LoadStep:
			out = append(out, Action{Kind: k})
		case NodeDrain:
			if inv.Nodes < 2 {
				continue
			}
			for _, w := range inv.Workloads {
				if len(w.Nodes) > 0 {
					out = append(out, Action{Kind: k, Target: w.Ref})
				}
			}
		case ScaleUp:
			for _, w := range inv.Workloads {
				if !w.Scaled {
					out = append(out, Action{Kind: k, Target: w.Ref})
				}
			}
		default:
			for _, w := range inv.Workloads {
				out = append(out, Action{Kind: k, Target: w.Ref})
			}
		}
	}
	return out
}

// Plan draws one or two churn actions at times in [from, to] after the
// inject, from the whole vocabulary: a kind uniformly among the kinds that
// have a candidate, then a target uniformly among that kind's candidates. The
// draw depends only on the seed, the salt (the fault's ID) and the inventory,
// so runs with the same seed on copies of the same app churn alike. Two
// actions are at least a quarter of the span apart.
func Plan(seed int, salt string, inv Inventory, kinds []Kind, from, to time.Duration) []Action {
	cands := Candidates(inv, kinds)
	if len(cands) == 0 || to < from {
		return nil
	}
	h := fnv.New64a()
	fmt.Fprintf(h, "%d|%s", seed, salt)
	rng := rand.New(rand.NewPCG(h.Sum64(), 0x6368_7572_6e))
	byKind := map[Kind][]Action{}
	var have []Kind
	for _, c := range cands {
		if _, ok := byKind[c.Kind]; !ok {
			have = append(have, c.Kind)
		}
		byKind[c.Kind] = append(byKind[c.Kind], c)
	}
	n := 1 + rng.IntN(2)
	span := to - from
	var out []Action
	for i := 0; i < n; i++ {
		k := have[rng.IntN(len(have))]
		a := byKind[k][rng.IntN(len(byKind[k]))]
		if i == 1 && a.Kind == out[0].Kind && a.Target == out[0].Target && len(cands) > 1 {
			// The same action twice adds nothing: draw the second from the rest.
			var rest []Action
			for _, c := range cands {
				if c.Kind != a.Kind || c.Target != a.Target {
					rest = append(rest, c)
				}
			}
			a = rest[rng.IntN(len(rest))]
		}
		a.Pick = rng.IntN(1 << 16)
		at := from + time.Duration(rng.Int64N(int64(span)+1))
		if i == 1 {
			// Keep the two apart: move the second one away from the first.
			gap := span / 4
			first := time.Duration(out[0].At * float64(time.Second))
			if d := at - first; d < gap && d > -gap {
				if first+gap <= to {
					at = first + gap
				} else {
					at = max(first-gap, from)
				}
			}
		}
		a.At = at.Round(time.Second).Seconds()
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out
}

// Event is one churn action as it happened.
type Event struct {
	Action
	Start  time.Time `json:"start,omitzero"`
	End    time.Time `json:"end,omitzero"`
	Detail string    `json:"detail,omitempty"`
	Error  string    `json:"error,omitempty"`
	// Skipped says why the action did not run (the window ended first).
	Skipped string `json:"skipped,omitempty"`
	// Objects are the workloads it touched (for telling its changes from the
	// operator's).
	Objects []string `json:"objects,omitempty"`
}

// Fired reports whether the action ran (it may still have failed partly).
func (e Event) Fired() bool { return e.Skipped == "" && !e.Start.IsZero() }

// Matches reports whether the action is one of the triggers, where a
// trigger is "kind" (any target), "kind role" with role resolved by roles
// ("component", "client") or "kind ref".
func (a Action) Matches(triggers []string, roles map[string][]string) bool {
	for _, t := range triggers {
		kind, target, _ := strings.Cut(strings.TrimSpace(t), " ")
		if Kind(kind) != a.Kind {
			continue
		}
		if target == "" || a.Kind == LoadStep {
			return true
		}
		refs, isRole := roles[target]
		if !isRole {
			refs = []string{target}
		}
		for _, r := range refs {
			if Ref(r) == Ref(a.Target) {
				return true
			}
		}
	}
	return false
}

// Trigger roles: a trigger names its target by role so that one generic
// entry's trigger set fits every instance.
const (
	RoleComponent = "component" // the root cause's component
	RoleClient    = "client"    // a client workload of the target (a dependency's)
)

// ValidTrigger checks one trigger: "kind", "kind role" or "kind kind/name".
func ValidTrigger(t string) error {
	kind, target, _ := strings.Cut(strings.TrimSpace(t), " ")
	if !slices.Contains(Kinds, Kind(kind)) {
		return fmt.Errorf("trigger %q: kind %q is not one of %s", t, kind, KindList(Kinds))
	}
	if target == "" || target == RoleComponent || target == RoleClient || strings.Contains(target, "/") {
		return nil
	}
	return fmt.Errorf("trigger %q: target %q is not %s, %s or kind/name", t, target, RoleComponent, RoleClient)
}
