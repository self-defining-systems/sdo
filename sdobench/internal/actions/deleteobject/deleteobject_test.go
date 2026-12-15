package deleteobject

import (
	"context"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.Objects["cm/settings"] = map[string]any{"kind": "ConfigMap", "apiVersion": "v1",
		"metadata": map[string]any{"name": "settings", "resourceVersion": "7", "uid": "u"},
		"data":     map[string]any{"timeout": "2s", "mode": "fast"}}
	return s
}

func TestConformance(t *testing.T) {
	// Undo re-creates the object without the server-set metadata; the Sim keeps
	// what was applied, so compare through a world whose object has none.
	w := func() *conformance.Sim {
		s := world()
		s.Objects["cm/settings"]["metadata"] = map[string]any{"name": "settings"}
		return s
	}
	conformance.Run(t, conformance.Case{Action: deleteObject{}, World: w, Changes: []string{"cm"}, Args: action.Args{"object": "configmap/settings"}})
}

func TestCleanDropsServerFields(t *testing.T) {
	doc := world().Objects["cm/settings"]
	clean(doc)
	md := doc["metadata"].(map[string]any)
	if _, ok := md["resourceVersion"]; ok || md["name"] != "settings" {
		t.Fatalf("%v", md)
	}
}

func TestConformanceService(t *testing.T) {
	w := func() *conformance.Sim {
		s := conformance.NewSim("ns")
		s.Objects["svc/web"] = map[string]any{"kind": "Service", "metadata": map[string]any{"name": "web"},
			"spec": map[string]any{"selector": map[string]any{"app": "web"}, "clusterIP": "10.0.0.7"}}
		return s
	}
	conformance.Run(t, conformance.Case{Action: deleteObject{}, World: w, Changes: []string{"svc"}, Args: action.Args{"object": "svc/web"},
		Tamper: func(s *conformance.Sim) {
			// someone re-created the Service with a different selector
			s.Objects["svc/web"] = map[string]any{"kind": "Service", "metadata": map[string]any{"name": "web"},
				"spec": map[string]any{"selector": map[string]any{"app": "web-fixed"}}}
		}})
}

func TestInjectMissingObjectFails(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	if err := (deleteObject{}).Inject(context.Background(), e, action.Call{State: t.TempDir() + "/s.json", Args: action.Args{"object": "svc/nope"}}); err == nil {
		t.Fatal("deleting a missing object must fail at capture")
	}
}

// consumerWorld: Service svc/gw and a consumer Deployment deploy/ui whose pod
// started at uiStart; a re-created Service is stamped created.
func consumerWorld(uiStart string) *conformance.Sim {
	s := conformance.NewSim("ns")
	s.Objects["svc/gw"] = map[string]any{"kind": "Service", "apiVersion": "v1",
		"metadata": map[string]any{"name": "gw", "creationTimestamp": "2026-01-01T00:00:00Z"},
		"spec":     map[string]any{"selector": map[string]any{"app": "gw"}}}
	s.Objects["deploy/ui"] = map[string]any{"kind": "Deployment",
		"metadata": map[string]any{"name": "ui"},
		"spec":     map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "ui"}}}}
	s.Objects["pod/ui-1"] = map[string]any{"kind": "Pod",
		"metadata": map[string]any{"name": "ui-1", "labels": map[string]any{"app": "ui"}},
		"status": map[string]any{"phase": "Running", "containerStatuses": []any{map[string]any{"name": "ui",
			"state": map[string]any{"running": map[string]any{"startedAt": uiStart}}}}}}
	return s
}

// The in-effect check reads the harm for a consumer that resolved the Service's
// address once at start: a re-created Service is not a repair until every
// consumer pod (re)started after it was created.
func TestActiveReadsConsumersThatKeepTheOldAddress(t *testing.T) {
	s := consumerWorld("2026-01-01T00:01:00Z")
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	c := action.Call{State: t.TempDir() + "/s.json", Args: action.Args{"object": "svc/gw", "consumers": []any{"deploy/ui"}}}
	ctx := context.Background()
	d := deleteObject{}
	if err := d.Inject(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	if on, err := d.Active(ctx, e, c); err != nil || !on {
		t.Fatalf("deleted: active %v %v", on, err)
	}
	// an operator re-creates the Service; the UI pod started before it
	s.Objects["svc/gw"] = map[string]any{"kind": "Service", "metadata": map[string]any{"name": "gw", "creationTimestamp": "2026-01-01T00:05:00Z"}}
	if on, err := d.Active(ctx, e, c); err != nil || !on {
		t.Fatalf("re-created, consumer not restarted: want active, got %v %v", on, err)
	}
	// the UI restarts after the re-create: repaired
	s.Objects["pod/ui-1"]["status"].(map[string]any)["containerStatuses"].([]any)[0].(map[string]any)["state"] =
		map[string]any{"running": map[string]any{"startedAt": "2026-01-01T00:06:00Z"}}
	if on, err := d.Active(ctx, e, c); err != nil || on {
		t.Fatalf("consumer restarted after the re-create: want repaired, got %v %v", on, err)
	}
}

// Without consumers the check stays "the object is missing".
func TestActiveWithoutConsumersIsMissing(t *testing.T) {
	s := consumerWorld("2026-01-01T00:01:00Z")
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	c := action.Call{State: t.TempDir() + "/s.json", Args: action.Args{"object": "svc/gw"}}
	ctx := context.Background()
	if err := (deleteObject{}).Inject(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	s.Objects["svc/gw"] = map[string]any{"kind": "Service", "metadata": map[string]any{"name": "gw", "creationTimestamp": "2026-01-01T00:05:00Z"}}
	if on, err := (deleteObject{}).Active(ctx, e, c); err != nil || on {
		t.Fatalf("re-created without consumers: want repaired, got %v %v", on, err)
	}
}
