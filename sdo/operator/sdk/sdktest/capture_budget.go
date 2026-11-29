package sdktest

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"sdo.dev/operator/sdk"
)

// trimOrder lists the kinds a capture drops first when the snapshot is over
// budget, least relevant first. Kinds absent from the list rank after it and
// before the protected kinds. Pods, Deployments, StatefulSets and Services,
// which every health and learned detector reads, are trimmed only as a last
// resort, with the snapshot's frozen observations.
var trimOrder = []string{
	"Event", "ConfigMap", "ServiceAccount", "ReplicaSet", "ControllerRevision", "PodDisruptionBudget",
	"NetworkPolicy", "Ingress", "PersistentVolumeClaim", "Job", "CronJob", "DaemonSet",
	"EndpointSlice", "Endpoints", "HorizontalPodAutoscaler", "Secret", "Node",
}

var protectedKinds = []string{"Pod", "Deployment", "StatefulSet", "Service"}

// Trim tiers, dropped in order. The last resort (protected kinds and the
// snapshot's frozen observations, largest first) goes only when dropping every
// trimmable object was not enough: a capture with a recorded gap is
// replayable, while a failed capture blocks the closure that needs it.
const (
	tierTrimmable = iota
	tierLastResort
)

// trimToBudget drops the least relevant items, largest first within a kind,
// until the encoded snapshot fits limit, and records the counts in
// TrimmedObjects: by kind for objects, by read method for observations.
func (s *Snapshot) trimToBudget(limit int) error {
	size, err := encodedSize(*s)
	if err != nil || size <= limit {
		return err
	}
	for pass := 0; size > limit && pass < 16; pass++ {
		candidates := s.trimCandidates()
		if len(candidates) == 0 {
			break
		}
		excess := size - limit
		drop := trimSet{}
		for _, c := range candidates {
			if excess <= 0 {
				break
			}
			drop.add(c)
			excess -= c.size + 1
			if s.TrimmedObjects == nil {
				s.TrimmedObjects = map[string]int{}
			}
			s.TrimmedObjects[c.kind]++
		}
		if err := s.applyTrim(drop); err != nil {
			return err
		}
		if size, err = encodedSize(*s); err != nil {
			return err
		}
	}
	if size > limit {
		return fmt.Errorf("captured snapshot is %d bytes after trimming %v, over the %d budget", size, s.TrimmedObjects, limit)
	}
	return nil
}

func encodedSize(s Snapshot) (int, error) {
	data, err := json.Marshal(s)
	if err != nil {
		return 0, fmt.Errorf("encode captured snapshot: %w", err)
	}
	return len(data), nil
}

// candidate is one droppable item: an index into an object, node, secret or
// reading slice, or a key of a frozen observation map.
type candidate struct {
	kind   string
	size   int
	tier   int
	source string
	index  int
	key    string
}

type trimSet map[string]map[string]bool

func (t trimSet) add(c candidate) {
	if t[c.source] == nil {
		t[c.source] = map[string]bool{}
	}
	t[c.source][c.id()] = true
}

func (t trimSet) has(source, id string) bool { return t[source][id] }

func (c candidate) id() string {
	if c.key != "" {
		return c.key
	}
	return strconv.Itoa(c.index)
}

// observationMaps lists the snapshot's frozen observation maps with the read
// method each answers, the name a dropped entry is counted under.
func (s *Snapshot) observationMaps() []struct {
	source, method string
	entries        func() map[string]any
	remove         func(string)
} {
	type entry = struct {
		source, method string
		entries        func() map[string]any
		remove         func(string)
	}
	return []entry{
		{"traffic", "TrafficWindow", func() map[string]any { return anyMap(s.Traffic) }, func(k string) { delete(s.Traffic, k) }},
		{"metrics", "MetricResult", func() map[string]any { return anyMap(s.Metrics) }, func(k string) { delete(s.Metrics, k) }},
		{"pod_reads", "PodReadResult", func() map[string]any { return anyMap(s.PodReads) }, func(k string) { delete(s.PodReads, k) }},
		{"vantage", "VantageResult", func() map[string]any { return anyMap(s.Vantage) }, func(k string) { delete(s.Vantage, k) }},
		{"app_state", "AppStateResult", func() map[string]any { return anyMap(s.AppState) }, func(k string) { delete(s.AppState, k) }},
	}
}

func anyMap[V any](m map[string]V) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// trimCandidates returns every droppable item ordered by tier, then by kind
// relevance (least relevant first; none within the last resort), then largest
// first.
func (s *Snapshot) trimCandidates() []candidate {
	var all []candidate
	add := func(c candidate, value any) {
		raw, err := json.Marshal(value)
		if err != nil {
			return
		}
		c.size = len(raw)
		all = append(all, c)
	}
	objectTier := func(kind string) int {
		if slices.Contains(protectedKinds, kind) {
			return tierLastResort
		}
		return tierTrimmable
	}
	for i := range s.Objects {
		kind := s.Objects[i].GetKind()
		add(candidate{kind: kind, tier: objectTier(kind), source: "objects", index: i}, s.Objects[i].Object)
	}
	for i := range s.NodeList {
		add(candidate{kind: "Node", tier: tierTrimmable, source: "nodes", index: i}, s.NodeList[i])
	}
	for i := range s.SecretList {
		add(candidate{kind: "Secret", tier: tierTrimmable, source: "secrets", index: i}, s.SecretList[i])
	}
	for _, m := range s.observationMaps() {
		for key, value := range m.entries() {
			add(candidate{kind: m.method, tier: tierLastResort, source: m.source, key: key}, value)
		}
	}
	for i := range s.Readings {
		add(candidate{kind: s.Readings[i].Method, tier: tierLastResort, source: "readings", index: i}, s.Readings[i])
	}
	rank := func(c candidate) int {
		if c.tier == tierLastResort {
			return 0 // largest first, whatever the kind
		}
		if at := slices.Index(trimOrder, c.kind); at >= 0 {
			return at
		}
		return len(trimOrder) - 2 // unknown kinds go just before Secret metadata and Node
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].tier != all[j].tier {
			return all[i].tier < all[j].tier
		}
		if ri, rj := rank(all[i]), rank(all[j]); ri != rj {
			return ri < rj
		}
		if all[i].size != all[j].size {
			return all[i].size > all[j].size
		}
		return all[i].key < all[j].key
	})
	return all
}

// applyTrim removes the marked items and rebuilds the typed lists, which are a
// projection of the namespace-local objects (nodes are cluster-scoped and kept
// separately). Frozen observations and readings are removed in place.
func (s *Snapshot) applyTrim(drop trimSet) error {
	dropped := func(source string, index int) bool { return drop.has(source, strconv.Itoa(index)) }
	keptObjects := make([]unstructured.Unstructured, 0, len(s.Objects))
	var local []unstructured.Unstructured
	for i, o := range s.Objects {
		if dropped("objects", i) {
			continue
		}
		keptObjects = append(keptObjects, o)
		if o.GetNamespace() == s.NamespaceName {
			local = append(local, o)
		}
	}
	var keptNodes []corev1.Node
	for i, n := range s.NodeList {
		if !dropped("nodes", i) {
			keptNodes = append(keptNodes, n)
		}
	}
	var keptSecrets []sdk.SecretMetadata
	for i, m := range s.SecretList {
		if !dropped("secrets", i) {
			keptSecrets = append(keptSecrets, m)
		}
	}
	s.Objects = keptObjects
	for _, field := range sdk.TypedObjectFields(s) {
		field.SetZero()
	}
	if err := sdk.DecodeTypedObjects(s, local); err != nil {
		return err
	}
	s.NodeList = append(s.NodeList, keptNodes...)
	s.SecretList = keptSecrets
	for _, m := range s.observationMaps() {
		for key := range drop[m.source] {
			m.remove(key)
		}
	}
	var keptReadings []PrimitiveCall
	for i, call := range s.Readings {
		if !dropped("readings", i) {
			keptReadings = append(keptReadings, call)
		}
	}
	s.Readings = keptReadings
	return nil
}
