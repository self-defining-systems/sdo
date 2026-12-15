package appreset

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// Volume is a claim of the namespace with what it takes to copy it while nothing uses it.
type Volume struct {
	Claim        string   `json:"claim"`
	Size         string   `json:"size"`          // storage request
	StorageClass string   `json:"storage_class"` // "" for the cluster default
	AccessModes  []string `json:"access_modes"`
	Image        string   `json:"image"`  // an image of a pod that mounted it (has a shell and cp)
	Owners       []string `json:"owners"` // "kind/name" of the workloads whose pods mount it
	TreeHash     string   `json:"tree_hash,omitempty"`
}

// VolumeFile is the golden tar of a claim inside the golden directory.
func VolumeFile(claim string) string { return filepath.Join("volumes", claim+".tar") }

// FindVolumes reads PVCs, pods and ReplicaSets (kubectl JSON) and returns the namespace's own claims (not
// golden ones) with the workloads that mount them. Claims no pod mounts get no owners and no image: a copy of
// them is refused by the caller.
func FindVolumes(pvcs, pods, replicasets []byte) ([]Volume, error) {
	var pvcList, podList, rsList struct {
		Items []map[string]any `json:"items"`
	}
	for raw, into := range map[*[]byte]*struct {
		Items []map[string]any `json:"items"`
	}{&pvcs: &pvcList, &pods: &podList, &replicasets: &rsList} {
		if err := json.Unmarshal(*raw, into); err != nil {
			return nil, fmt.Errorf("parse volumes: %w", err)
		}
	}
	rsOwner := map[string]string{}
	for _, rs := range rsList.Items {
		if o := ownerOf(rs); o != "" {
			rsOwner[str(rs, "metadata", "name")] = o
		}
	}
	byClaim := map[string]*Volume{}
	var order []string
	for _, p := range pvcList.Items {
		name := str(p, "metadata", "name")
		if isGolden(p) {
			continue
		}
		v := &Volume{Claim: name, Size: str(p, "spec", "resources", "requests", "storage"),
			StorageClass: str(p, "spec", "storageClassName")}
		if modes, ok := get(p, "spec", "accessModes").([]any); ok {
			for _, m := range modes {
				v.AccessModes = append(v.AccessModes, fmt.Sprint(m))
			}
		}
		byClaim[name] = v
		order = append(order, name)
	}
	for _, pod := range podList.Items {
		if isGolden(pod) {
			continue
		}
		owner := ownerOf(pod)
		if strings.HasPrefix(owner, "replicaset/") {
			if o, ok := rsOwner[strings.TrimPrefix(owner, "replicaset/")]; ok {
				owner = o
			}
		}
		vols, _ := get(pod, "spec", "volumes").([]any)
		for _, raw := range vols {
			claim := str(raw.(map[string]any), "persistentVolumeClaim", "claimName")
			v := byClaim[claim]
			if v == nil {
				continue
			}
			if v.Image == "" {
				if cs, _ := get(pod, "spec", "containers").([]any); len(cs) > 0 {
					v.Image = str(cs[0].(map[string]any), "image")
				}
			}
			if owner != "" && !contains(v.Owners, owner) {
				v.Owners = append(v.Owners, owner)
			}
		}
	}
	sort.Strings(order)
	out := make([]Volume, 0, len(order))
	for _, n := range order {
		sort.Strings(byClaim[n].Owners)
		out = append(out, *byClaim[n])
	}
	return out, nil
}

// Quiesce returns the workloads to scale to zero before the volumes are copied.
func Quiesce(vols []Volume) []string {
	var out []string
	for _, v := range vols {
		for _, o := range v.Owners {
			if !contains(out, o) {
				out = append(out, o)
			}
		}
	}
	sort.Strings(out)
	return out
}

// MountedBy returns the claims that the given pods (kubectl JSON list) still mount.
func MountedBy(pods []byte, claims map[string]bool) ([]string, error) {
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(pods, &list); err != nil {
		return nil, err
	}
	var out []string
	for _, p := range list.Items {
		if isGolden(p) {
			continue
		}
		vols, _ := get(p, "spec", "volumes").([]any)
		for _, raw := range vols {
			if c := str(raw.(map[string]any), "persistentVolumeClaim", "claimName"); claims[c] {
				out = append(out, str(p, "metadata", "name"))
				break
			}
		}
	}
	return out, nil
}

// Scripts run in a helper pod as root, by `kubectl exec`. They use only what a minimal image has (sh, find, stat,
// sha256sum, tar).
const (
	// TreeScript prints a digest of the files, modes and owners under /live.
	TreeScript = `cd /live && { find . -type f -exec sha256sum {} + ; find . -exec stat -c '%n %a %u:%g %F' {} + ; } | LC_ALL=C sort | sha256sum | cut -d' ' -f1`
	// DumpScript writes /live as a tar stream.
	DumpScript = `cd /live && tar $(tar --numeric-owner -cf /dev/null /dev/null 2>/dev/null && echo --numeric-owner) -cf - .`
	// LoadScript replaces the content of /live by the tar stream on stdin.
	LoadScript = `set -e; find /live -mindepth 1 -maxdepth 1 -exec rm -rf {} + ; cd /live && tar $(tar --numeric-owner -cf /dev/null /dev/null 2>/dev/null && echo --numeric-owner) -xpf - ; sync`
)

// HelperPod is the manifest of a helper pod for a volume: the claim mounted at /live, root, idle until exec'd,
// with the image of a pod that used the volume.
func HelperPod(name string, v Volume) map[string]any {
	return map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": name, "labels": map[string]any{GoldenLabel: "helper"}},
		"spec": map[string]any{
			"restartPolicy": "Never", "terminationGracePeriodSeconds": 0,
			"securityContext": map[string]any{"runAsUser": 0},
			"containers": []any{map[string]any{
				"name": "copy", "image": v.Image, "imagePullPolicy": "IfNotPresent",
				"command":      []any{"sh", "-c", "sleep 3600"},
				"volumeMounts": []any{map[string]any{"name": "live", "mountPath": "/live"}},
			}},
			"volumes": []any{map[string]any{"name": "live", "persistentVolumeClaim": map[string]any{"claimName": v.Claim}}},
		},
	}
}

// ParseTree reads the digest a TreeScript printed.
func ParseTree(out string) (string, error) {
	f := strings.Fields(out)
	if len(f) == 0 || len(f[len(f)-1]) != 64 {
		return "", fmt.Errorf("no tree digest in helper output: %q", tail(out))
	}
	return f[len(f)-1], nil
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		return s[len(s)-300:]
	}
	return s
}

func ownerOf(obj map[string]any) string {
	refs, _ := get(obj, "metadata", "ownerReferences").([]any)
	for _, r := range refs {
		m := r.(map[string]any)
		return strings.ToLower(fmt.Sprint(m["kind"])) + "/" + fmt.Sprint(m["name"])
	}
	return ""
}

func get(obj map[string]any, path ...string) any {
	var cur any = obj
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[p]
	}
	return cur
}

func str(obj map[string]any, path ...string) string {
	s, _ := get(obj, path...).(string)
	return s
}

func contains(s []string, x string) bool {
	for _, y := range s {
		if y == x {
			return true
		}
	}
	return false
}

func isGolden(obj map[string]any) bool {
	labels, _ := get(obj, "metadata", "labels").(map[string]any)
	_, ok := labels[GoldenLabel]
	return ok
}
