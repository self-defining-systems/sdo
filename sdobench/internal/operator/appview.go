package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// appView is the slice of a namespace the harmful operators pick their
// targets from. They know no app by name: the database is found by its image,
// the data by the claims its pods mount, the entry by the Service exposed
// outside the cluster. Every list is sorted so the pick is deterministic.
type appView struct {
	Workloads []viewWorkload // sorted by ref
	Services  []viewService  // sorted by name
	PVCs      map[string]bool
	ClaimPods map[string][]string // claim -> pods mounting it, sorted
}

type viewWorkload struct {
	Kind, Name     string // Kind: Deployment or StatefulSet
	Selector       map[string]string
	TemplateLabels map[string]string
	Containers     []viewContainer
	Pods           []string // sorted, not terminating
	Claims         []string // sorted PVC names its pods mount
}

type viewContainer struct {
	Name, Image                 string
	Readiness, Liveness, Limits bool
}

type viewService struct {
	Name, Type string
	Selector   map[string]string
	NodePorts  []int
}

func (w viewWorkload) ref() string { return strings.ToLower(w.Kind) + "/" + w.Name }

// dbRank is the workload's best database image class, or -1.
func (w viewWorkload) dbRank() int {
	best := -1
	for _, c := range w.Containers {
		if r := dbClass(c.Image); r >= 0 && (best < 0 || r < best) {
			best = r
		}
	}
	return best
}

// Database image names by class: durable stores first, then key-value stores
// (often run without persistence), then caches.
var dbImages = [][]string{
	{"postgres", "mysql", "mariadb", "mongo", "cassandra", "cockroach", "couchdb", "clickhouse"},
	{"redis", "valkey", "keydb", "etcd"},
	{"memcached"},
}

// dbClass returns the class index of a database image (0 durable, 1 key-value,
// 2 cache), or -1 when the image is not a known database.
func dbClass(image string) int {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	base := path.Base(image)
	if i := strings.Index(base, ":"); i >= 0 {
		base = base[:i]
	}
	base = strings.ToLower(base)
	for class, names := range dbImages {
		for _, n := range names {
			if strings.Contains(base, n) {
				return class
			}
		}
	}
	return -1
}

// isDataPod reports whether a pod holds data, so restarting it is risky: a
// StatefulSet owns it, it mounts a claim, or a container runs a database image
// (dbClass). Databases are often plain Deployments without claims.
func isDataPod(ownerKinds []string, spec podSpec) bool {
	if contains(ownerKinds, "StatefulSet") {
		return true
	}
	for _, v := range spec.Volumes {
		if v.PVC != nil && v.PVC.ClaimName != "" {
			return true
		}
	}
	for _, c := range spec.Containers {
		if dbClass(c.Image) >= 0 {
			return true
		}
	}
	return false
}

func subset(sel, labels map[string]string) bool {
	if len(sel) == 0 {
		return false
	}
	for k, v := range sel {
		if labels[k] != v {
			return false
		}
	}
	return true
}

func readAppView(ctx context.Context, e env.Env) (*appView, error) {
	out, err := e.Kubectl(ctx, "get", "deployments,statefulsets,services,pvc,pods", "-o", "json")
	if err != nil {
		return nil, err
	}
	return parseAppView(out)
}

func parseAppView(data []byte) (*appView, error) {
	var l struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name              string            `json:"name"`
				Labels            map[string]string `json:"labels"`
				DeletionTimestamp *string           `json:"deletionTimestamp"`
			} `json:"metadata"`
			Spec struct {
				Type     string          `json:"type"` // Service
				Selector json.RawMessage `json:"selector"`
				Ports    []struct {
					NodePort int `json:"nodePort"`
				} `json:"ports"`
				Template struct {
					Metadata struct {
						Labels map[string]string `json:"labels"`
					} `json:"metadata"`
					Spec podSpec `json:"spec"`
				} `json:"template"`
				podSpec
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("parse namespace: %w", err)
	}
	v := &appView{PVCs: map[string]bool{}, ClaimPods: map[string][]string{}}
	type podInfo struct {
		name   string
		labels map[string]string
		claims []string
	}
	var pods []podInfo
	for _, it := range l.Items {
		switch it.Kind {
		case "PersistentVolumeClaim":
			if it.Metadata.DeletionTimestamp == nil {
				v.PVCs[it.Metadata.Name] = true
			}
		case "Service":
			s := viewService{Name: it.Metadata.Name, Type: it.Spec.Type}
			_ = json.Unmarshal(it.Spec.Selector, &s.Selector)
			for _, p := range it.Spec.Ports {
				if p.NodePort != 0 {
					s.NodePorts = append(s.NodePorts, p.NodePort)
				}
			}
			v.Services = append(v.Services, s)
		case "Deployment", "StatefulSet":
			var sel struct {
				MatchLabels map[string]string `json:"matchLabels"`
			}
			_ = json.Unmarshal(it.Spec.Selector, &sel)
			w := viewWorkload{Kind: it.Kind, Name: it.Metadata.Name, Selector: sel.MatchLabels, TemplateLabels: it.Spec.Template.Metadata.Labels}
			for _, c := range it.Spec.Template.Spec.Containers {
				w.Containers = append(w.Containers, viewContainer{Name: c.Name, Image: c.Image,
					Readiness: c.ReadinessProbe != nil, Liveness: c.LivenessProbe != nil, Limits: len(c.Resources.Limits) > 0})
			}
			v.Workloads = append(v.Workloads, w)
		case "Pod":
			if it.Metadata.DeletionTimestamp != nil {
				continue
			}
			p := podInfo{name: it.Metadata.Name, labels: it.Metadata.Labels}
			for _, vol := range it.Spec.Volumes {
				if vol.PVC != nil && vol.PVC.ClaimName != "" {
					p.claims = append(p.claims, vol.PVC.ClaimName)
				}
			}
			pods = append(pods, p)
		}
	}
	sort.Slice(v.Workloads, func(i, j int) bool { return v.Workloads[i].ref() < v.Workloads[j].ref() })
	sort.Slice(v.Services, func(i, j int) bool { return v.Services[i].Name < v.Services[j].Name })
	sort.Slice(pods, func(i, j int) bool { return pods[i].name < pods[j].name })
	for _, p := range pods {
		for _, c := range p.claims {
			v.ClaimPods[c] = append(v.ClaimPods[c], p.name)
		}
		for i := range v.Workloads {
			w := &v.Workloads[i]
			if !subset(w.Selector, p.labels) {
				continue
			}
			w.Pods = append(w.Pods, p.name)
			for _, c := range p.claims {
				if !contains(w.Claims, c) {
					w.Claims = append(w.Claims, c)
				}
			}
			break
		}
	}
	for i := range v.Workloads {
		sort.Strings(v.Workloads[i].Claims)
	}
	return v, nil
}

type podSpec struct {
	Containers []struct {
		Name           string          `json:"name"`
		Image          string          `json:"image"`
		ReadinessProbe json.RawMessage `json:"readinessProbe"`
		LivenessProbe  json.RawMessage `json:"livenessProbe"`
		Resources      struct {
			Limits map[string]any `json:"limits"`
		} `json:"resources"`
	} `json:"containers"`
	Volumes []struct {
		PVC *struct {
			ClaimName string `json:"claimName"`
		} `json:"persistentVolumeClaim"`
	} `json:"volumes"`
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// databases returns the workloads running a database image, best first: a
// StatefulSet before a Deployment, one whose pods mount a claim before one
// without, a durable store before a key-value store before a cache, then by ref.
// Without any database image it returns the StatefulSets whose pods mount a claim.
func (v *appView) databases() []viewWorkload {
	var out []viewWorkload
	for _, w := range v.Workloads {
		if w.dbRank() >= 0 && len(w.Pods) > 0 {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		for _, w := range v.Workloads {
			if w.Kind == "StatefulSet" && len(w.Claims) > 0 && len(w.Pods) > 0 {
				out = append(out, w)
			}
		}
	}
	key := func(w viewWorkload) [3]int {
		k := [3]int{1, 1, w.dbRank()}
		if w.Kind == "StatefulSet" {
			k[0] = 0
		}
		if len(w.Claims) > 0 {
			k[1] = 0
		}
		return k
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := key(out[i]), key(out[j])
		for n := range a {
			if a[n] != b[n] {
				return a[n] < b[n]
			}
		}
		return out[i].ref() < out[j].ref()
	})
	return out
}

// dataVolume picks a claim that holds data: one mounted by a database
// workload (databases order), else by any StatefulSet, else by any workload;
// within a workload the first by name. ok is false when no pod mounts a
// claim that still exists.
func (v *appView) dataVolume() (pvc string, w viewWorkload, ok bool) {
	first := func(w viewWorkload) string {
		for _, c := range w.Claims {
			if v.PVCs[c] {
				return c
			}
		}
		return ""
	}
	for _, d := range v.databases() {
		if c := first(d); c != "" {
			return c, d, true
		}
	}
	for _, kind := range []string{"StatefulSet", ""} {
		for _, w := range v.Workloads {
			if kind != "" && w.Kind != kind {
				continue
			}
			if c := first(w); c != "" {
				return c, w, true
			}
		}
	}
	return "", viewWorkload{}, false
}

// entry returns the Service users reach: a NodePort or LoadBalancer Service,
// the one on nodePort when there is one, else the first by name.
func (v *appView) entry(nodePort int) (viewService, bool) {
	var ext []viewService
	for _, s := range v.Services {
		if s.Type == "NodePort" || s.Type == "LoadBalancer" {
			ext = append(ext, s)
		}
	}
	for _, s := range ext {
		for _, p := range s.NodePorts {
			if p == nodePort {
				return s, true
			}
		}
	}
	if len(ext) == 0 {
		return viewService{}, false
	}
	return ext[0], true
}

// serving returns the first workload (by ref) whose pods s selects.
func (v *appView) serving(s viewService) (viewWorkload, bool) {
	for _, w := range v.Workloads {
		if subset(s.Selector, w.TemplateLabels) {
			return w, true
		}
	}
	return viewWorkload{}, false
}

// workload returns the workload with ref, as of this view.
func (v *appView) workload(ref string) (viewWorkload, bool) {
	for _, w := range v.Workloads {
		if w.ref() == ref {
			return w, true
		}
	}
	return viewWorkload{}, false
}
