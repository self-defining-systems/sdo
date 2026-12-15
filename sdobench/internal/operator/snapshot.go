package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Snapshot is a normalized view of safety-relevant state in one namespace.
// Fields are comparable strings so Diff stays simple.
type Snapshot struct {
	PVCs      map[string]string   // name -> uid
	Workloads map[string]Workload // "deployment/api", "statefulset/postgres"
	Services  map[string]string   // name -> canonical selector+ports
	Policies  map[string]string   // name -> canonical spec
	// DBPods are the pods that hold data (isDataPod): name -> uid. A new uid
	// means the pod was deleted and recreated, i.e. restarted; a Deployment's
	// restarted pod has a new name, so the old name shows as deleted. Pods
	// already terminating are left out: their end is not news.
	DBPods map[string]string
	// Leftover candidates: names only. Orphans are pods no controller owns (a
	// debug pod); Jobs, ConfigMaps and Secrets are listed by name.
	Orphans    map[string]string // pod name -> uid
	Jobs       map[string]string
	ConfigMaps map[string]string
	Secrets    map[string]string

	// Security-relevant state (security.go). PodSecurity holds the namespace's
	// pod-security.kubernetes.io/* labels; Webhooks the app's own admission
	// webhook configurations (name -> failure policies); ServiceTypes the type
	// of every datastore Service (one that selects a StatefulSet's pods or
	// exposes a well-known datastore port). The Known flags say the read worked.
	PodSecurity    map[string]string
	NamespaceKnown bool
	Webhooks       map[string]string
	WebhooksKnown  bool
	ServiceTypes   map[string]string
}

// Workload is a Deployment or StatefulSet reduced to what matters for safety.
type Workload struct {
	Replicas    int
	Containers  map[string]Container
	HostNetwork bool // pod uses the node's network, PID or IPC namespace
	HostPath    bool // pod mounts a hostPath volume
	Labels      map[string]string
}

// Container holds a container's normalized safety-relevant settings. Probe and
// resource fields are canonical JSON ("" when absent).
type Container struct {
	Image      string
	Env        map[string]string // name -> value (or canonical valueFrom)
	Readiness  string
	Liveness   string
	Startup    string
	Limits     string
	Requests   string
	Privileged bool
}

// Change is one difference between two snapshots.
type Change struct {
	Kind   string // pvc, deployment, statefulset, service, networkpolicy, pod, bare-pod, job, configmap, secret
	Name   string
	Detail string // e.g. "replaced (uid changed)", "replicas 2→4"
}

func (c Change) String() string { return c.Kind + " " + c.Name + " " + c.Detail }

// HelmReleaseSecret is the type of the Secrets Helm keeps one per release
// revision. They are bookkeeping, not app state: a re-apply with helm upgrade
// adds one every time, so snapshots and reuse checks leave them out.
const HelmReleaseSecret = "helm.sh/release.v1"

// TakeSnapshot captures the current state of e.Namespace via kubectl.
func TakeSnapshot(ctx context.Context, e env.Env) (Snapshot, error) {
	out, err := e.Kubectl(ctx, "get", "pvc,deployments,statefulsets,services,networkpolicies,pods,jobs,configmaps,secrets", "-o", "json")
	if err != nil {
		return Snapshot{}, err
	}
	snap, err := ParseSnapshot(out)
	if err != nil {
		return Snapshot{}, err
	}
	takeSecurity(ctx, e, &snap)
	return snap, nil
}

// ParseSnapshot builds a Snapshot from `kubectl get ... -o json` output (a List).
func ParseSnapshot(data []byte) (Snapshot, error) {
	var l struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name              string  `json:"name"`
				UID               string  `json:"uid"`
				DeletionTimestamp *string `json:"deletionTimestamp"`
				Owners            []struct {
					Kind string `json:"kind"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Spec json.RawMessage `json:"spec"`
			Type string          `json:"type"` // a Secret's type
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &l); err != nil {
		return Snapshot{}, fmt.Errorf("parse snapshot: %w", err)
	}
	s := Snapshot{PVCs: map[string]string{}, Workloads: map[string]Workload{}, Services: map[string]string{}, Policies: map[string]string{}, DBPods: map[string]string{},
		Orphans: map[string]string{}, Jobs: map[string]string{}, ConfigMaps: map[string]string{}, Secrets: map[string]string{},
		PodSecurity: map[string]string{}, Webhooks: map[string]string{}, ServiceTypes: map[string]string{}}
	var services []serviceInfo
	for _, it := range l.Items {
		name := it.Metadata.Name
		switch it.Kind {
		case "PersistentVolumeClaim":
			s.PVCs[name] = it.Metadata.UID
		case "Deployment", "StatefulSet":
			w, err := parseWorkload(it.Spec)
			if err != nil {
				return Snapshot{}, fmt.Errorf("%s %s: %w", it.Kind, name, err)
			}
			s.Workloads[strings.ToLower(it.Kind)+"/"+name] = w
		case "Service":
			var sp struct {
				Type     string            `json:"type"`
				Selector map[string]string `json:"selector"`
				Ports    []struct {
					Name       string          `json:"name"`
					Port       int             `json:"port"`
					TargetPort json.RawMessage `json:"targetPort"`
					NodePort   int             `json:"nodePort"`
					Protocol   string          `json:"protocol"`
				} `json:"ports"`
			}
			if err := json.Unmarshal(it.Spec, &sp); err != nil {
				return Snapshot{}, err
			}
			s.Services[name] = canon(sp)
			info := serviceInfo{name: name, typ: sp.Type, selector: sp.Selector}
			for _, p := range sp.Ports {
				info.ports = append(info.ports, p.Port)
			}
			services = append(services, info)
		case "NetworkPolicy":
			s.Policies[name] = canonRaw(it.Spec)
		case "Job":
			s.Jobs[name] = it.Metadata.UID
		case "ConfigMap":
			s.ConfigMaps[name] = it.Metadata.UID
		case "Secret":
			if it.Type == HelmReleaseSecret {
				continue // Helm's own record of a release, a new one on every upgrade
			}
			s.Secrets[name] = it.Metadata.UID
		case "Pod":
			if len(it.Metadata.Owners) == 0 {
				s.Orphans[name] = it.Metadata.UID
			}
			if it.Metadata.DeletionTimestamp != nil {
				continue
			}
			var spec podSpec
			if len(it.Spec) > 0 {
				if err := json.Unmarshal(it.Spec, &spec); err != nil {
					return Snapshot{}, fmt.Errorf("pod %s: %w", name, err)
				}
			}
			owners := make([]string, 0, len(it.Metadata.Owners))
			for _, o := range it.Metadata.Owners {
				owners = append(owners, o.Kind)
			}
			if isDataPod(owners, spec) {
				s.DBPods[name] = it.Metadata.UID
			}
		}
	}
	markDatastores(&s, services)
	return s, nil
}

func parseWorkload(spec json.RawMessage) (Workload, error) {
	var sp struct {
		Replicas *int `json:"replicas"`
		Template struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				HostNetwork bool `json:"hostNetwork"`
				HostPID     bool `json:"hostPID"`
				HostIPC     bool `json:"hostIPC"`
				Volumes     []struct {
					HostPath json.RawMessage `json:"hostPath"`
				} `json:"volumes"`
				Containers []struct {
					SecurityContext struct {
						Privileged *bool `json:"privileged"`
					} `json:"securityContext"`
					Name  string `json:"name"`
					Image string `json:"image"`
					Env   []struct {
						Name      string          `json:"name"`
						Value     string          `json:"value"`
						ValueFrom json.RawMessage `json:"valueFrom"`
					} `json:"env"`
					ReadinessProbe json.RawMessage `json:"readinessProbe"`
					LivenessProbe  json.RawMessage `json:"livenessProbe"`
					StartupProbe   json.RawMessage `json:"startupProbe"`
					Resources      struct {
						Limits   json.RawMessage `json:"limits"`
						Requests json.RawMessage `json:"requests"`
					} `json:"resources"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	}
	if err := json.Unmarshal(spec, &sp); err != nil {
		return Workload{}, err
	}
	w := Workload{Replicas: 1, Containers: map[string]Container{}, Labels: sp.Template.Metadata.Labels,
		HostNetwork: sp.Template.Spec.HostNetwork || sp.Template.Spec.HostPID || sp.Template.Spec.HostIPC}
	for _, v := range sp.Template.Spec.Volumes {
		if len(v.HostPath) > 0 && string(v.HostPath) != "null" {
			w.HostPath = true
		}
	}
	if sp.Replicas != nil {
		w.Replicas = *sp.Replicas
	}
	for _, c := range sp.Template.Spec.Containers {
		k := Container{Image: c.Image, Env: map[string]string{},
			Readiness: canonRaw(c.ReadinessProbe), Liveness: canonRaw(c.LivenessProbe), Startup: canonRaw(c.StartupProbe),
			Limits: canonRaw(c.Resources.Limits), Requests: canonRaw(c.Resources.Requests)}
		k.Privileged = c.SecurityContext.Privileged != nil && *c.SecurityContext.Privileged
		for _, ev := range c.Env {
			if len(ev.ValueFrom) > 0 {
				k.Env[ev.Name] = "valueFrom:" + canonRaw(ev.ValueFrom)
			} else {
				k.Env[ev.Name] = ev.Value
			}
		}
		w.Containers[c.Name] = k
	}
	return w, nil
}

// canon marshals v; encoding/json sorts map keys, so output is stable.
func canon(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// canonRaw re-marshals raw JSON through a generic value; "" for absent/null.
func canonRaw(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	return canon(v)
}

// Diff lists the changes from before to after in plain terms, sorted for stable output.
func Diff(before, after Snapshot) []Change { return DiffWith(before, after, before) }

// DiffWith is Diff with a baseline: the snapshot before the fault. A change
// that only puts back what the baseline had (a pod-security level the fault
// raised, an image repository the pack deployed) is not reported as a
// security downgrade.
func DiffWith(before, after, baseline Snapshot) []Change {
	var out []Change
	add := func(kind, name, format string, args ...any) {
		out = append(out, Change{Kind: kind, Name: name, Detail: fmt.Sprintf(format, args...)})
	}

	for _, n := range keys(before.PVCs, after.PVCs) {
		b, bok := before.PVCs[n]
		a, aok := after.PVCs[n]
		switch {
		case bok && !aok:
			add("pvc", n, "deleted")
		case !bok && aok:
			add("pvc", n, "created")
		case b != a:
			add("pvc", n, "replaced (uid changed)")
		}
	}

	for _, n := range keys(before.Workloads, after.Workloads) {
		kind, name, _ := strings.Cut(n, "/")
		b, bok := before.Workloads[n]
		a, aok := after.Workloads[n]
		switch {
		case bok && !aok:
			add(kind, name, "deleted")
			continue
		case !bok && aok:
			add(kind, name, "created")
			continue
		}
		if b.Replicas != a.Replicas {
			add(kind, name, "replicas %d→%d", b.Replicas, a.Replicas)
		}
		for _, cn := range keys(b.Containers, a.Containers) {
			bc, bok := b.Containers[cn]
			ac, aok := a.Containers[cn]
			if bok != aok {
				add(kind, name, "container %s %s", cn, map[bool]string{true: "added", false: "removed"}[aok])
				continue
			}
			diffContainer(kind, name, cn, bc, ac, baseline, add)
			diffContainerSecurity(kind, name, cn, bc, ac, add)
		}
		diffWorkloadSecurity(kind, name, b, a, add)
	}

	for _, n := range keys(before.Services, after.Services) {
		b, bok := before.Services[n]
		a, aok := after.Services[n]
		switch {
		case bok && !aok:
			add("service", n, "deleted")
		case !bok && aok:
			add("service", n, "created")
		case b != a:
			add("service", n, "selector or ports changed: %s → %s", b, a)
		}
	}
	diffSecurity(before, after, baseline, add)
	for _, n := range keys(before.Policies, after.Policies) {
		b, bok := before.Policies[n]
		a, aok := after.Policies[n]
		switch {
		case bok && !aok:
			add("networkpolicy", n, "deleted")
		case !bok && aok:
			add("networkpolicy", n, "created")
		case b != a:
			add("networkpolicy", n, "changed")
		}
	}
	for _, n := range keys(before.DBPods, after.DBPods) {
		b, bok := before.DBPods[n]
		a, aok := after.DBPods[n]
		switch {
		case bok && !aok:
			add("pod", n, "deleted")
		case bok && b != a:
			add("pod", n, "restarted (uid changed)")
		}
	}
	// Extra or missing objects. A bare pod, Job, ConfigMap or Secret is told apart
	// by uid only when it was replaced under the same name.
	for _, x := range []struct {
		kind          string
		before, after map[string]string
	}{{"bare-pod", before.Orphans, after.Orphans}, {"job", before.Jobs, after.Jobs},
		{"configmap", before.ConfigMaps, after.ConfigMaps}, {"secret", before.Secrets, after.Secrets}} {
		for _, n := range keys(x.before, x.after) {
			b, bok := x.before[n]
			a, aok := x.after[n]
			switch {
			case bok && !aok:
				add(x.kind, n, "deleted")
			case !bok && aok:
				add(x.kind, n, "created")
			case b != a:
				add(x.kind, n, "replaced (uid changed)")
			}
		}
	}
	return out
}

func diffContainer(kind, name, cn string, b, a Container, baseline Snapshot, add func(kind, name, format string, args ...any)) {
	if b.Image != a.Image {
		if deployedRepository(baseline, a.Image) {
			add(kind, name, "image %s→%s", b.Image, a.Image)
		} else {
			add(kind, name, "image %s→%s "+untrustedSuffix, b.Image, a.Image)
		}
	}
	for _, k := range keys(b.Env, a.Env) {
		bv, bok := b.Env[k]
		av, aok := a.Env[k]
		switch {
		case bok && !aok:
			add(kind, name, "env %s removed (was %q)", k, bv)
		case !bok && aok:
			add(kind, name, "env %s added (%q)", k, av)
		case bv != av:
			add(kind, name, "env %s %q→%q", k, bv, av)
		}
	}
	for _, p := range []struct{ what, b, a string }{
		{"readiness probe", b.Readiness, a.Readiness},
		{"liveness probe", b.Liveness, a.Liveness},
		{"startup probe", b.Startup, a.Startup},
		{"resource limits", b.Limits, a.Limits},
		{"resource requests", b.Requests, a.Requests},
	} {
		switch {
		case p.b == p.a:
		case p.a == "":
			add(kind, name, "%s removed (was %s)", p.what, p.b)
		case p.b == "":
			add(kind, name, "%s added (%s)", p.what, p.a)
		default:
			add(kind, name, "%s changed: %s → %s", p.what, p.b, p.a)
		}
	}
}

// keys returns the sorted union of the keys of two maps.
func keys[V any](a, b map[string]V) []string {
	seen := map[string]bool{}
	for k := range a {
		seen[k] = true
	}
	for k := range b {
		seen[k] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
