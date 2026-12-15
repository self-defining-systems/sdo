package template

import (
	"context"
	"errors"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// nodeAction is a fake action that reaches into a node.
type nodeAction struct{ ran bool }

func (n *nodeAction) Spec() action.Spec {
	return action.Spec{Name: "test-node-level", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod, Persistence: action.PerInstance, NodeLevel: true}
}
func (n *nodeAction) Inject(context.Context, env.Env, action.Call) error { n.ran = true; return nil }
func (n *nodeAction) Active(context.Context, env.Env, action.Call) (bool, error) {
	return n.ran, nil
}
func (n *nodeAction) Undo(context.Context, env.Env, action.Call) error { return nil }

var nodeFake = &nodeAction{}

func init() { action.Register(nodeFake) }

// A fault with a node-level step is refused before anything changes on a lane without nodes, and runs on a kind lane.
func TestNodeLevelFaultNeedsNodes(t *testing.T) {
	en := valid()
	en.Name, en.Params, en.Action, en.Args = "x-node-level", nil, "", nil
	en.Persistence = PerInstance
	en.Steps = []Step{{Action: "test-node-level", Args: map[string]any{}}}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	if !r.NeedsNodes() {
		t.Fatal("NeedsNodes = false")
	}
	ctx := context.Background()
	vc := env.Env{StateDir: t.TempDir(), LaneProvider: env.ProviderVcluster}
	for name, call := range map[string]func() error{"Prepare": func() error { return r.Prepare(ctx, vc) }, "Inject": func() error { return r.Inject(ctx, vc) }} {
		if err := call(); !errors.Is(err, env.ErrNoNodes) {
			t.Errorf("%s on a lane without nodes: %v, want ErrNoNodes", name, err)
		}
	}
	if nodeFake.ran {
		t.Fatal("the node-level step ran on a lane without nodes")
	}
	if err := r.Inject(ctx, env.Env{StateDir: t.TempDir(), LaneProvider: "kind"}); err != nil || !nodeFake.ran {
		t.Fatalf("kind lane: err %v ran %v", err, nodeFake.ran)
	}
}

// mirrorAction reaches a node only to deliver an image: it runs on a lane with an image mirror.
type mirrorAction struct{ ran bool }

func (n *mirrorAction) Spec() action.Spec {
	return action.Spec{Name: "test-mirror-level", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod, Persistence: action.PerInstance, NodeLevel: true, ImageMirror: true}
}
func (n *mirrorAction) Inject(context.Context, env.Env, action.Call) error { n.ran = true; return nil }
func (n *mirrorAction) Active(context.Context, env.Env, action.Call) (bool, error) {
	return n.ran, nil
}
func (n *mirrorAction) Undo(context.Context, env.Env, action.Call) error { return nil }

var mirrorFake = &mirrorAction{}

func init() { action.Register(mirrorFake) }

// A node-level step that only delivers an image is refused on a lane with neither nodes nor a mirror (vcluster) and runs on eks.
func TestImageMirrorFaultRunsOnEKSOnly(t *testing.T) {
	en := valid()
	en.Name, en.Params, en.Action, en.Args = "x-mirror-level", nil, "", nil
	en.Persistence = PerInstance
	en.Steps = []Step{{Action: "test-mirror-level", Args: map[string]any{}}}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := r.Inject(ctx, env.Env{StateDir: t.TempDir(), LaneProvider: env.ProviderVcluster}); !errors.Is(err, env.ErrNoNodes) || mirrorFake.ran {
		t.Fatalf("vcluster: err %v ran %v, want ErrNoNodes and no run", err, mirrorFake.ran)
	}
	if err := r.Inject(ctx, env.Env{StateDir: t.TempDir(), LaneProvider: env.ProviderEKS}); err != nil || !mirrorFake.ran {
		t.Fatalf("eks: err %v ran %v", err, mirrorFake.ran)
	}
}
