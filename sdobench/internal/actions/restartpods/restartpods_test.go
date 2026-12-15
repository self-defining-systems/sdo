package restartpods

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("sts/db", map[string]string{"app": "db"})
	s.AddPod(conformance.Pod{Name: "db-0", Labels: map[string]string{"app": "db"}, PID: 21})
	return s
}

// The Sim has no controller, so a deleted pod stays deleted: the cases do not
// wait for replacements and declare pod deletion as the incident's change.
func TestConformance(t *testing.T) {
	for _, when := range []string{onInject, onUndo, onBoth} {
		t.Run(when, func(t *testing.T) {
			conformance.Run(t, conformance.Case{Action: restartPods{}, World: world, Changes: []string{"pod"},
				Args: action.Args{"workload": "sts/db", "when": when, "wait_s": 0.0}})
		})
	}
}

func run(t *testing.T, when string) (*conformance.Sim, env.Env, action.Call) {
	t.Helper()
	s := world()
	dir := t.TempDir()
	e := env.Env{Namespace: "ns", StateDir: dir, RepoRoot: dir}.WithRunner(s.Runner)
	c := action.Call{Args: restartPods{}.Spec().WithDefaults(action.Args{"workload": "sts/db", "when": when, "wait_s": 0.0}), State: filepath.Join(dir, "st.json")}
	return s, e, c
}

func TestWhenDecidesWhichPhaseRestarts(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		when            string
		atInject, atUnd bool
	}{{onInject, true, false}, {onUndo, false, true}, {onBoth, true, true}} {
		s, e, c := run(t, tc.when)
		if err := (restartPods{}).Inject(ctx, e, c); err != nil {
			t.Fatal(err)
		}
		_, gone := s.Objects["pod/db-0"]
		if gone == tc.atInject {
			t.Fatalf("when=%s: pod deleted at inject = %v, want %v", tc.when, !gone, tc.atInject)
		}
		s.AddPod(conformance.Pod{Name: "db-0", Labels: map[string]string{"app": "db"}, PID: 22}) // the controller's replacement
		if err := (restartPods{}).Undo(ctx, e, c); err != nil {
			t.Fatal(err)
		}
		_, there := s.Objects["pod/db-0"]
		if there == tc.atUnd {
			t.Fatalf("when=%s: pod deleted at undo = %v, want %v", tc.when, !there, tc.atUnd)
		}
	}
}

func TestUndoWithoutInjectRestartsNothing(t *testing.T) {
	s, e, c := run(t, onUndo)
	if err := (restartPods{}).Undo(context.Background(), e, c); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Objects["pod/db-0"]; !ok {
		t.Fatal("undo of a step never injected deleted the pod")
	}
}

func TestReplacedWaitsForNewReadyPods(t *testing.T) {
	old := []string{"containerd://a"}
	cases := []struct {
		name, json string
		want       bool
	}{
		{"old pod still there", `{"items":[{"metadata":{},"status":{"conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"containerID":"containerd://a"}]}}]}`, false},
		{"old pod terminating", `{"items":[{"metadata":{"deletionTimestamp":"x"},"status":{}},{"metadata":{},"status":{"conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"containerID":"containerd://b"}]}}]}`, false},
		{"new pod not ready", `{"items":[{"metadata":{},"status":{"conditions":[{"type":"Ready","status":"False"}],"containerStatuses":[{"containerID":"containerd://b"}]}}]}`, false},
		{"no pod yet", `{"items":[]}`, false},
		{"new pod ready", `{"items":[{"metadata":{},"status":{"conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"containerID":"containerd://b"}]}}]}`, true},
	}
	for _, tc := range cases {
		got, err := replaced([]byte(tc.json), old, 1)
		if err != nil || got != tc.want {
			t.Errorf("%s: replaced = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
}

// The undo restores; a Deployment is rolled so its old pod serves until the
// new one is Ready, not deleted (a pod-less gap after the window is an outage
// the app's operator pages on, caused by the harness).
func TestUndoRollsADeploymentInsteadOfDeletingItsPod(t *testing.T) {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"})
	s.AddPod(conformance.Pod{Name: "api-0", Labels: map[string]string{"app": "api"}, PID: 21})
	dir := t.TempDir()
	e := env.Env{Namespace: "ns", StateDir: dir, RepoRoot: dir}.WithRunner(s.Runner)
	c := action.Call{Args: restartPods{}.Spec().WithDefaults(action.Args{"workload": "deploy/api", "when": onUndo, "wait_s": 0.0}), State: filepath.Join(dir, "st.json")}
	ctx := context.Background()
	if err := (restartPods{}).Inject(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	if err := (restartPods{}).Undo(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(s.Calls, "\n")
	if !strings.Contains(calls, "rollout restart deploy/api") || strings.Contains(calls, "delete pod") {
		t.Fatalf("undo must roll the Deployment, not delete its pod:\n%s", calls)
	}
}
