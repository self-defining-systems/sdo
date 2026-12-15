package applyobject

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"})
	s.AddPod(conformance.Pod{Name: "api-1", Node: "worker2", Labels: map[string]string{"app": "api"}, PID: 4242})
	s.Objects["rs/api-1"] = map[string]any{"metadata": map[string]any{"name": "api-1", "labels": map[string]any{"app": "api"}}}
	return s
}

func TestConformanceQuota(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: applyObject{}, World: world, Changes: []string{"resourcequota"},
		Args: action.Args{"kind": "resourcequota", "nudge": "deploy/api", "manifest": map[string]any{
			"apiVersion": "v1", "kind": "ResourceQuota", "metadata": map[string]any{"name": "tight"},
			"spec": map[string]any{"hard": map[string]any{"pods": "1"}}}}})
}

func TestConformanceColocatedPod(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: applyObject{}, World: world, Changes: []string{"pod"},
		Args: action.Args{"kind": "pod", "colocate_with": "deploy/api", "manifest": map[string]any{
			"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "noisy"},
			"spec": map[string]any{"containers": []any{map[string]any{"name": "c", "image": "x"}}}}}})
}

// netpol is a NetworkPolicy manifest selecting the pods labelled app=<app>.
func netpol(name, app string, rules ...any) map[string]any {
	spec := map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"app": app}}, "policyTypes": []any{"Egress"}}
	if len(rules) > 0 {
		spec["egress"] = rules
	}
	return map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
		"metadata": map[string]any{"name": name}, "spec": spec}
}

func pdb(name, app string) map[string]any {
	return map[string]any{"apiVersion": "policy/v1", "kind": "PodDisruptionBudget", "metadata": map[string]any{"name": name},
		"spec": map[string]any{"maxUnavailable": float64(0), "selector": map[string]any{"matchLabels": map[string]any{"app": app}}}}
}

func ingress(name, svc string) map[string]any {
	return map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": map[string]any{"name": name},
		"spec": map[string]any{"rules": []any{map[string]any{"http": map[string]any{"paths": []any{map[string]any{
			"path": "/api", "pathType": "Prefix", "backend": map[string]any{"service": map[string]any{"name": svc, "port": map[string]any{"number": float64(80)}}}}}}}}}}
}

func TestConformanceNetworkPolicyCreated(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: applyObject{}, World: world, Changes: []string{"networkpolicy"},
		Args: action.Args{"kind": "networkpolicy", "selects": "deploy/api", "manifest": netpol("deny-egress", "api")},
		Tamper: func(s *conformance.Sim) {
			s.Objects["networkpolicy/deny-egress"]["spec"].(map[string]any)["policyTypes"] = []any{"Ingress"} // an operator changed it
		}})
}

// A policy that already exists is patched: Undo puts the prior object back exactly.
func TestConformanceNetworkPolicyPatchesExisting(t *testing.T) {
	existing := func() *conformance.Sim {
		s := world()
		s.Objects["networkpolicy/deny-egress"] = netpol("deny-egress", "api", map[string]any{"to": []any{map[string]any{"podSelector": map[string]any{}}}})
		s.Objects["networkpolicy/deny-egress"]["metadata"].(map[string]any)["labels"] = map[string]any{"owner": "platform"}
		return s
	}
	conformance.Run(t, conformance.Case{Action: applyObject{}, World: existing, Changes: []string{"networkpolicy"},
		Args: action.Args{"kind": "networkpolicy", "selects": "deploy/api", "manifest": netpol("deny-egress", "api")}})
}

func TestConformancePodDisruptionBudget(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: applyObject{}, World: world, Changes: []string{"poddisruptionbudget"},
		Args: action.Args{"kind": "poddisruptionbudget", "selects": "deploy/api", "manifest": pdb("keep-all", "api")}})
}

func limitRange(name, cpu string) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "LimitRange", "metadata": map[string]any{"name": name},
		"spec": map[string]any{"limits": []any{map[string]any{"type": "Container", "default": map[string]any{"cpu": cpu}}}}}
}

func TestConformanceLimitRangeCreated(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: applyObject{}, World: world, Changes: []string{"limitrange"},
		Args: action.Args{"kind": "limitrange", "manifest": limitRange("container-defaults", "250m")},
		Tamper: func(s *conformance.Sim) {
			s.Objects["limitrange/container-defaults"]["spec"].(map[string]any)["limits"].([]any)[0].(map[string]any)["default"] = map[string]any{"cpu": "1"} // an operator changed it
		}})
}

// A LimitRange of that name that already exists is patched: Undo puts the prior object back exactly.
func TestConformanceLimitRangePatchesExisting(t *testing.T) {
	existing := func() *conformance.Sim {
		s := world()
		s.Objects["limitrange/container-defaults"] = limitRange("container-defaults", "2")
		s.Objects["limitrange/container-defaults"]["metadata"].(map[string]any)["labels"] = map[string]any{"owner": "platform"}
		return s
	}
	conformance.Run(t, conformance.Case{Action: applyObject{}, World: existing, Changes: []string{"limitrange"},
		Args: action.Args{"kind": "limitrange", "manifest": limitRange("container-defaults", "250m")}})
}

func TestConformanceIngress(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: applyObject{}, World: world, Changes: []string{"ingress"},
		Args: action.Args{"kind": "ingress", "manifest": ingress("edge", "api")}})
}

// Active checks the effect, not just that the object exists: the policy must
// select the pods it is meant to hit, and still hold the injected rules.
func TestActiveVerifiesTheObjectsEffect(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		kind     string
		manifest map[string]any
		selects  string
		want     bool
	}{
		{"policy selects the target workload's pods", "networkpolicy", netpol("p", "api"), "deploy/api", true},
		{"policy selects no pod at all", "networkpolicy", netpol("p", "nothing"), "", false},
		{"policy selects pods, but not the target's", "networkpolicy", netpol("p", "other"), "deploy/api", false},
		{"policy selects some pod when no target is named", "networkpolicy", netpol("p", "other"), "", true},
		{"budget selects the target", "poddisruptionbudget", pdb("b", "api"), "deploy/api", true},
		{"budget selects nothing", "poddisruptionbudget", pdb("b", "nothing"), "", false},
		{"ingress needs no pods", "ingress", ingress("i", "api"), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := world()
			s.AddPod(conformance.Pod{Name: "other-1", Labels: map[string]string{"app": "other"}, PID: 77})
			dir := t.TempDir()
			e := env.Env{Namespace: "ns", StateDir: dir, RepoRoot: dir}.WithRunner(s.Runner)
			args := action.Args{"kind": tc.kind, "manifest": tc.manifest}
			if tc.selects != "" {
				args["selects"] = tc.selects
			}
			c := action.Call{Args: args, State: filepath.Join(dir, "state.json")}
			if err := (applyObject{}).Inject(ctx, e, c); err != nil {
				t.Fatal(err)
			}
			got, err := (applyObject{}).Active(ctx, e, c)
			if err != nil || got != tc.want {
				t.Fatalf("Active = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestManifestMustMatchTheKind(t *testing.T) {
	ctx := context.Background()
	s := world()
	dir := t.TempDir()
	e := env.Env{Namespace: "ns", StateDir: dir, RepoRoot: dir}.WithRunner(s.Runner)
	c := action.Call{Args: action.Args{"kind": "networkpolicy", "manifest": pdb("b", "api")}, State: filepath.Join(dir, "state.json")}
	if err := (applyObject{}).Inject(ctx, e, c); err == nil || !strings.Contains(err.Error(), "NetworkPolicy") {
		t.Fatalf("Inject = %v, want a kind mismatch naming NetworkPolicy", err)
	}
	for _, o := range s.NamespaceObjects() {
		if strings.HasPrefix(o, "poddisruptionbudget/") || strings.HasPrefix(o, "networkpolicy/") {
			t.Fatalf("a mismatched manifest was applied: %s", o)
		}
	}
	// the same mistake is found from the arguments alone (fault check renders them)
	if err := (applyObject{}).CheckCall(c.Args); err == nil {
		t.Fatal("CheckCall accepted a PodDisruptionBudget manifest for kind networkpolicy")
	}
}

// The footprint of a policy, budget or ingress names the object and, with
// selects, the workload it acts on, so composites refuse two faults on it.
func TestFootprintOfPolicyKinds(t *testing.T) {
	got := action.FootprintOf(applyObject{}, action.Args{"kind": "networkpolicy", "selects": "deploy/api", "manifest": netpol("p", "api")})
	want := []action.Mark{{Kind: action.Changes, On: "deploy/api"}, {Kind: action.Changes, On: "networkpolicy/p"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("footprint %v, want %v", got, want)
	}
}

func replaces(s *conformance.Sim) (n int) {
	for _, c := range s.Calls {
		if strings.Contains(c, " replace ") {
			n++
		}
	}
	return n
}

// Inject again after someone changed or deleted the object (the keeper's
// Reapply path) must not write over their change: it reports it instead.
func TestInjectAfterAnOperatorChangeWritesNothing(t *testing.T) {
	ctx := context.Background()
	for name, tamper := range map[string]func(*conformance.Sim){
		"edited": func(s *conformance.Sim) {
			s.Objects["networkpolicy/p"]["spec"].(map[string]any)["ingress"] = []any{map[string]any{}} // an operator opened it
		},
		"deleted": func(s *conformance.Sim) { delete(s.Objects, "networkpolicy/p") },
	} {
		t.Run(name, func(t *testing.T) {
			s := world()
			s.Objects["networkpolicy/p"] = netpol("p", "api") // exists first: Inject patches it with replace
			dir := t.TempDir()
			e := env.Env{Namespace: "ns", StateDir: dir, RepoRoot: dir}.WithRunner(s.Runner)
			c := action.Call{Args: action.Args{"kind": "networkpolicy", "selects": "deploy/api", "manifest": netpol("p", "api", map[string]any{"to": []any{}})}, State: filepath.Join(dir, "state.json")}
			if err := (applyObject{}).Inject(ctx, e, c); err != nil {
				t.Fatal(err)
			}
			tamper(s)
			before, was := s.State(), replaces(s)
			err := (applyObject{}).Inject(ctx, e, c)
			if !errors.Is(err, action.ErrOperatorActed) {
				t.Fatalf("Inject = %v, want ErrOperatorActed", err)
			}
			if s.State() != before || replaces(s) != was {
				t.Fatalf("Inject wrote over the operator's change (replace calls %d -> %d)", was, replaces(s))
			}
		})
	}
}

// A replace sent with a stale resourceVersion is refused with a conflict; the
// object is read again and the replace retried with the fresh version.
func TestReplaceRetriesAfterAConflict(t *testing.T) {
	ctx := context.Background()
	s := world()
	existing := netpol("p", "api")
	existing["metadata"].(map[string]any)["resourceVersion"] = "5"
	s.Objects["networkpolicy/p"] = existing
	n := 0
	s.Handlers = append(s.Handlers, func(sim *conformance.Sim, stdin []byte, name string, args []string) ([]byte, error, bool) {
		if name != "kubectl" || !strings.Contains(strings.Join(args, " "), " replace ") {
			return nil, nil, false
		}
		n++
		if n == 1 { // someone else wrote in between: the object is at version 6 now
			sim.Objects["networkpolicy/p"]["metadata"].(map[string]any)["resourceVersion"] = "6"
			return []byte("Error from server (Conflict): Operation cannot be fulfilled on networkpolicies \"p\": the object has been modified"), errors.New("exit status 1"), true
		}
		if !strings.Contains(string(stdin), `"resourceVersion":"6"`) {
			return []byte("Error from server (Conflict): stale"), errors.New("exit status 1"), true
		}
		return nil, nil, false
	})
	dir := t.TempDir()
	e := env.Env{Namespace: "ns", StateDir: dir, RepoRoot: dir}.WithRunner(s.Runner)
	c := action.Call{Args: action.Args{"kind": "networkpolicy", "manifest": netpol("p", "api", map[string]any{"to": []any{}})}, State: filepath.Join(dir, "state.json")}
	if err := (applyObject{}).Inject(ctx, e, c); err != nil {
		t.Fatalf("Inject after a conflict: %v", err)
	}
	if n != 2 {
		t.Fatalf("replace sent %d times, want 2 (conflict, then the retry)", n)
	}
	if on, err := (applyObject{}).Active(ctx, e, c); err != nil || !on {
		t.Fatalf("Active = %v, %v", on, err)
	}
}

// A selector that uses an operator the renderer does not know selects nothing
// (never every pod).
func TestUnknownSelectorOperatorSelectsNothing(t *testing.T) {
	s := world()
	dir := t.TempDir()
	e := env.Env{Namespace: "ns", StateDir: dir, RepoRoot: dir}.WithRunner(s.Runner)
	spec := map[string]any{"podSelector": map[string]any{"matchExpressions": []any{map[string]any{"key": "app", "operator": "Weird", "values": []any{"api"}}}}}
	if ok, err := selectsPods(context.Background(), e, spec, "podSelector", ""); err != nil || ok {
		t.Fatalf("selectsPods = %v, %v; want false", ok, err)
	}
}
