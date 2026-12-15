// Package appreset puts a used lane's app back to the exact state it had when it was last known good: the
// namespace's Kubernetes objects (specs) and the data of its volumes. A golden copy is taken once, on a clean and
// seeded app (Snapshot); Reset restores it in place and ends with a fingerprint check against the golden copy, so
// a lane that is not identical fails loudly and the caller rebuilds it. Nothing here knows an app: the objects
// and volumes are read from the namespace.
package appreset

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
)

// Kinds are the namespaced kinds a golden copy covers (kubectl names).
var Kinds = []string{
	"deployments", "statefulsets", "daemonsets", "services", "configmaps", "secrets", "cronjobs", "jobs",
	"ingresses", "networkpolicies", "horizontalpodautoscalers", "serviceaccounts", "roles", "rolebindings",
	"poddisruptionbudgets", "persistentvolumeclaims",
}

// GoldenLabel marks the objects this package makes (golden volume claims, helper pods): never part of a
// fingerprint.
const GoldenLabel = "sdobench.io/golden"

// presenceOnly kinds are compared by name: a finished Job's spec is immutable and a volume claim is never
// replaced (its data is the volume step's business).
var presenceOnly = map[string]bool{"Job": true, "PersistentVolumeClaim": true}

// noisyAnnotations are written by controllers, not by an author of the app.
var noisyAnnotations = []string{
	"deployment.kubernetes.io/revision", "kubectl.kubernetes.io/last-applied-configuration",
	"pv.kubernetes.io/bind-completed", "pv.kubernetes.io/bound-by-controller",
	"volume.kubernetes.io/selected-node", "volume.beta.kubernetes.io/storage-provisioner",
	"volume.kubernetes.io/storage-provisioner", "batch.kubernetes.io/cronjob-scheduled-timestamp",
}

// Object is one object of the namespace in its normalized form.
type Object struct {
	Kind string         `json:"kind"`
	Name string         `json:"name"`
	Hash string         `json:"hash"`
	Doc  map[string]any `json:"doc"` // what a restore applies; holds Secret values: keep the file 0600
}

// Key is "kind/name".
func (o Object) Key() string { return o.Kind + "/" + o.Name }

// Normalize drops what the cluster generates (identity, versions, status, controller annotations, owned objects'
// provenance) from a live object and hashes the rest. ok is false for objects that are not part of the app's
// declared state: owned by a controller, a service-account token, a Helm release record, a golden object.
func Normalize(live map[string]any) (Object, bool) {
	kind, _ := live["kind"].(string)
	meta, _ := live["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	if kind == "" || name == "" {
		return Object{}, false
	}
	if refs, _ := meta["ownerReferences"].([]any); len(refs) > 0 {
		return Object{}, false
	}
	labels, _ := meta["labels"].(map[string]any)
	if _, golden := labels[GoldenLabel]; golden {
		return Object{}, false
	}
	if t, _ := live["type"].(string); t == "kubernetes.io/service-account-token" || t == "helm.sh/release.v1" {
		return Object{}, false
	}
	doc := map[string]any{"apiVersion": live["apiVersion"], "kind": kind}
	nm := map[string]any{"name": name}
	if ns, ok := meta["namespace"]; ok {
		nm["namespace"] = ns
	}
	if len(labels) > 0 {
		nm["labels"] = labels
	}
	if ann, _ := meta["annotations"].(map[string]any); len(ann) > 0 {
		keep := map[string]any{}
		for k, v := range ann {
			if !noisy(k) {
				keep[k] = v
			}
		}
		if len(keep) > 0 {
			nm["annotations"] = keep
		}
	}
	if fin, ok := meta["finalizers"]; ok {
		nm["finalizers"] = fin
	}
	doc["metadata"] = nm
	for k, v := range live {
		switch k {
		case "apiVersion", "kind", "metadata", "status":
		default:
			doc[k] = v
		}
	}
	if kind == "PersistentVolumeClaim" {
		doc = map[string]any{"apiVersion": "v1", "kind": kind, "metadata": map[string]any{"name": name}}
	}
	obj := Object{Kind: kind, Name: name, Doc: doc}
	if presenceOnly[kind] {
		obj.Hash = "present"
	} else {
		b, _ := json.Marshal(doc) // map keys are sorted: canonical
		sum := sha256.Sum256(b)
		obj.Hash = hex.EncodeToString(sum[:])
	}
	return obj, true
}

func noisy(annotation string) bool {
	for _, n := range noisyAnnotations {
		if annotation == n {
			return true
		}
	}
	return false
}

// Set is a namespace's objects by key.
type Set map[string]Object

// Hashes is the fingerprint: key to hash.
func (s Set) Hashes() map[string]string {
	h := make(map[string]string, len(s))
	for k, o := range s {
		h[k] = o.Hash
	}
	return h
}

// Volatile reports whether key ("kind/name", kind lower-case singular or as in the object) matches one of the
// pack's volatile globs.
func Volatile(patterns []string, kind, name string) bool {
	key := strings.ToLower(kind) + "/" + name
	for _, p := range patterns {
		if ok, _ := path.Match(strings.ToLower(p), key); ok {
			return true
		}
	}
	return false
}

// ParseList normalizes a `kubectl get ... -o json` List into a Set, leaving out volatile objects.
func ParseList(raw []byte, volatile []string) (Set, error) {
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse objects: %w", err)
	}
	set := Set{}
	for _, it := range list.Items {
		if o, ok := Normalize(it); ok && !Volatile(volatile, o.Kind, o.Name) {
			set[o.Key()] = o
		}
	}
	return set, nil
}

// Plan is how to bring live back to golden.
type Plan struct {
	Create  []Object // in golden, gone from live
	Replace []Object // in both, hash differs (the golden version)
	Delete  []Object // in live only
}

// Empty reports no difference.
func (p Plan) Empty() bool { return len(p.Create)+len(p.Replace)+len(p.Delete) == 0 }

// Diff compares live against golden.
func Diff(golden, live Set) Plan {
	var p Plan
	for _, k := range sortedKeys(golden) {
		g := golden[k]
		l, ok := live[k]
		switch {
		case !ok:
			p.Create = append(p.Create, g)
		case l.Hash != g.Hash:
			p.Replace = append(p.Replace, g)
		}
	}
	for _, k := range sortedKeys(live) {
		if _, ok := golden[k]; !ok {
			p.Delete = append(p.Delete, live[k])
		}
	}
	return p
}

// Mismatch lists the keys whose hash differs between two fingerprints, "key: want X got Y" (empty: equal).
func Mismatch(want, got map[string]string) []string {
	keys := map[string]bool{}
	for k := range want {
		keys[k] = true
	}
	for k := range got {
		keys[k] = true
	}
	var out []string
	var ks []string
	for k := range keys {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	for _, k := range ks {
		if want[k] != got[k] {
			out = append(out, fmt.Sprintf("%s: want %s got %s", k, short(want[k]), short(got[k])))
		}
	}
	return out
}

func short(h string) string {
	switch {
	case h == "":
		return "absent"
	case len(h) > 12:
		return h[:12]
	}
	return h
}

func sortedKeys(s Set) []string {
	ks := make([]string, 0, len(s))
	for k := range s {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
