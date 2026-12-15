package targets

import (
	"reflect"
	"testing"
)

func podWith(name string, labels map[string]string) pod {
	p := pod{}
	p.Metadata.Name, p.Metadata.Labels = name, labels
	return p
}

func wl(kind, name string, sel map[string]string) workload {
	w := workload{Kind: kind}
	w.Metadata.Name = name
	w.Spec.Selector.MatchLabels = sel
	return w
}

func svcWith(sel map[string]string) service {
	var s service
	s.Spec.Selector = sel
	return s
}

func TestBroadSelectorFindsSharedLabelOfOtherWorkloads(t *testing.T) {
	d := &discoverer{snap: &snapshot{
		Pods: []pod{
			podWith("a-1", map[string]string{"app": "a", "part-of": "shop", "pod-template-hash": "x"}),
			podWith("b-1", map[string]string{"app": "b", "part-of": "shop", "pod-template-hash": "x"}),
			podWith("c-1", map[string]string{"app": "c", "pod-template-hash": "x"}),
		},
		Workloads: []workload{wl("Deployment", "a", map[string]string{"app": "a"}), wl("Deployment", "b", map[string]string{"app": "b"}), wl("Deployment", "c", map[string]string{"app": "c"})},
	}}
	sel, others := d.broadSelector(svcWith(map[string]string{"app": "a"}))
	if !reflect.DeepEqual(sel, map[string]string{"part-of": "shop"}) || !reflect.DeepEqual(others, []string{"deploy/b"}) {
		t.Fatalf("got %v %v (pod-template-hash must not count, c does not share part-of)", sel, others)
	}
}

func TestBroadSelectorAbsentWhenNothingIsShared(t *testing.T) {
	d := &discoverer{snap: &snapshot{
		Pods:      []pod{podWith("a-1", map[string]string{"app": "a"}), podWith("b-1", map[string]string{"app": "b"})},
		Workloads: []workload{wl("Deployment", "a", map[string]string{"app": "a"}), wl("Deployment", "b", map[string]string{"app": "b"})},
	}}
	if sel, _ := d.broadSelector(svcWith(map[string]string{"app": "a"})); sel != nil {
		t.Fatalf("got %v", sel)
	}
}

func TestNormalizeRuntime(t *testing.T) {
	for in, want := range map[string]string{"go\n": "go", "python3.11\n": "python", "java\n": "java", "node": "node", "": "", "a b": "", "sh: error": ""} {
		if got := normalizeRuntime(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}

func TestUpdateStrategyDefaultsToRolling(t *testing.T) {
	w := workload{}
	if w.updateStrategy() != "RollingUpdate" {
		t.Fatal(w.updateStrategy())
	}
	w.Spec.Strategy.Type = "Recreate"
	if w.updateStrategy() != "Recreate" {
		t.Fatal(w.updateStrategy())
	}
}
