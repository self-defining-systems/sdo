package targets

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
)

// A saved target map (a snapshot) is committed next to an app pack and read by
// the catalog viewer, so it must hold the app's structure and none of its
// values. Discovery reads Secrets and ConfigMap content into memory and
// derives attributes from them (a changed value for a fault to apply, a
// ConfigMap's data). Sanitize is an allow-list: an attribute survives only
// when it is named in safeAttrs, so a new attribute derived from a value is
// dropped until someone reviews it and adds it here. valueAttrs are the
// attributes a template binds into its texts; they keep their key with a
// placeholder, so the template still matches and resolves; template.AsFault
// refuses such a target, so a snapshot can be read but never injected.

// SnapshotFile is the snapshot's file name inside a pack directory.
const SnapshotFile = "targets.json"

// ValueOmitted replaces the value of a valueAttrs attribute in a snapshot.
const ValueOmitted = "(value not stored in the saved map)"

// safeAttrs are the attributes a snapshot keeps. Each is a name, a count, a
// flag, an address inside the cluster or a reference to an object; none
// carries a Secret or ConfigMap value. Reviewed against internal/targets
// (build.go, configobjects.go) and the template bindings
// (TestEveryBoundAttributeIsClassified).
var safeAttrs = setOf(
	"api_groups", "app_database", "app_password_in", "app_password_secret", "app_user", "broad_selector", "broad_workloads",
	"can_i", "client", "client_name", "client_pods", "client_workloads", "clients", "cluster_ip", "connections", "container",
	"dest_pod_port", "dest_protocol", "dest_workload", "destination", "external", "external_via", "file_format", "file_path", "headless",
	"holds_data", "image", "init_containers", "key", "key_kind", "key_name", "key_path", "keys", "kind", "limits", "liveness", "looks_like", "manifest", "mount_path",
	"name", "node", "nodes", "object", "object_kind", "object_name", "pod_port", "pod_selector", "port", "ports", "read_via",
	"readiness", "ready_replicas", "replicas", "requests", "resolves_to_service", "resources", "revision", "role", "role_name",
	"rolebinding", "routes", "rule_index", "rules", "rules_after", "runtime", "samples_seen", "samples_total", "selector",
	"selector_keys", "service", "service_account", "source", "startup", "stateful", "storage", "storage_class", "type",
	"update_strategy", "verb", "via", "volume", "workload", "workloads",
)

// valueAttrs are derived from a value that may be secret; a snapshot keeps the
// key with ValueOmitted.
//
// key_value (the live value of one key inside a structured file) is the one
// value attribute with a rule of its own: keyValueKept keeps a bool, a number,
// a duration or a mode word (on, off, enabled, info) and replaces anything else.
var valueAttrs = setOf("wrong_value", "value_json", "object_data", "key_value")

// containerCopySafe are the keys of a container copy a snapshot keeps (env,
// command and args can hold values).
var containerCopySafe = setOf("name", "image", "ports", "resources")

// HasOmittedValue reports whether t carries a ValueOmitted placeholder: it
// comes from a snapshot, which describes the app but cannot be injected.
func HasOmittedValue(t Target) bool {
	for _, v := range t.Attrs {
		if s, ok := v.(string); ok && s == ValueOmitted {
			return true
		}
	}
	return false
}

// IsSafeAttr reports whether a snapshot keeps the attribute as is.
func IsSafeAttr(k string) bool { return safeAttrs[k] }

// IsValueAttr reports whether a snapshot keeps the attribute only as a placeholder.
func IsValueAttr(k string) bool { return valueAttrs[k] }

// IsClassifiedAttr reports whether the attribute has a reviewed snapshot
// treatment: kept, kept as a placeholder, or trimmed.
func IsClassifiedAttr(k string) bool { return safeAttrs[k] || valueAttrs[k] || k == "container_copy" }

// Sanitize returns a copy of m for a snapshot: allow-listed attributes only.
// It does not change m.
func Sanitize(m *Map) *Map {
	out := *m
	out.Targets = make([]Target, 0, len(m.Targets))
	for _, t := range m.Targets {
		nt := Target{ID: t.ID, Kind: t.Kind, Evidence: t.Evidence, Guess: t.Guess, Attrs: map[string]any{}}
		for k, v := range t.Attrs {
			switch {
			case k == "key_value":
				nt.Attrs[k] = keyValueKept(t.Attrs)
			case safeAttrs[k]:
				nt.Attrs[k] = v
			case valueAttrs[k]:
				nt.Attrs[k] = ValueOmitted
			case k == "container_copy":
				if c, ok := v.(map[string]any); ok {
					cc := map[string]any{}
					for ck, cv := range c {
						if containerCopySafe[ck] {
							cc[ck] = cv
						}
					}
					nt.Attrs[k] = cc
				}
			}
		}
		out.Targets = append(out.Targets, nt)
	}
	out.Notes = nil // free text from discovery is not reviewed
	return &out
}

// SaveSnapshot writes the sanitized map to path.
func SaveSnapshot(path string, m *Map) error {
	b, err := json.MarshalIndent(Sanitize(m), "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// LoadSnapshot reads a snapshot and sanitizes it again, so a hand-edited or
// older file cannot put a value in front of a reader.
func LoadSnapshot(path string) (*Map, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Map
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return Sanitize(&m), nil
}

// DroppedAttrs lists the attribute names a snapshot would drop from m (not
// kept, not placeholdered), sorted: what to review when it is not empty.
func DroppedAttrs(m *Map) []string {
	seen := map[string]bool{}
	for _, t := range m.Targets {
		for k := range t.Attrs {
			if !IsClassifiedAttr(k) {
				seen[k] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func setOf(ks ...string) map[string]bool {
	m := make(map[string]bool, len(ks))
	for _, k := range ks {
		m[k] = true
	}
	return m
}
