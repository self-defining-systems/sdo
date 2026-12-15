package gitlab_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/all"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

const gitalyRef = "sts/gitlab-gitaly"

func TestGitLabReleaseAdaptationFaults(t *testing.T) {
	if err := template.LoadPack(".", "gitlab"); err != nil {
		t.Fatal(err)
	}
	// One entry per form of the Gitaly StatefulSet: the init-copy form of charts
	// 9.11.4 to 10.5.x and the direct mount of 10.6. Each is guarded by its form,
	// not by a chart label, so it binds on every release of that form.
	cases := []struct {
		family, object, kind, target string
	}{
		{"gitaly-token-source", gitalyRef, "dependency", "dependency:sts/gitlab-gitaly:8075"},
	}
	for _, tc := range cases {
		for _, version := range []string{"init-copy", "mounted"} {
			name := tc.family + "-" + version
			t.Run(name, func(t *testing.T) {
				entry, ok := template.Get(name)
				if !ok {
					t.Fatalf("missing entry %s", name)
				}
				in, err := template.New(entry, targets.Target{ID: tc.target, Kind: tc.kind}, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				fault, err := template.AsFault(in, action.App{})
				if err != nil {
					t.Fatal(err)
				}
				wrong := "mounted"
				if version == wrong {
					wrong = "init-copy"
				}
				ctx := t.Context()
				s := adaptationWorld(t, tc.object, wrong)
				e := (env.Env{Namespace: "ns", StateDir: t.TempDir()}).WithRunner(s.Runner)
				before := s.State()
				if err := fault.Inject(ctx, e); err == nil || !strings.Contains(err.Error(), "require") {
					t.Fatalf("wrong-release inject error = %v", err)
				}
				if s.State() != before {
					t.Fatal("wrong-release injection changed cluster state")
				}
				if err := template.ApplyFix(ctx, e, entry.Fixes[0]); err == nil || s.State() != before {
					t.Fatalf("wrong-release reference fix changed state or passed: %v", err)
				}

				for _, repair := range []bool{false, true} {
					s := adaptationWorld(t, tc.object, version)
					e := (env.Env{Namespace: "ns", StateDir: t.TempDir()}).WithRunner(s.Runner)
					baseline, _ := json.Marshal(s.Objects[tc.object])
					fault, err := template.AsFault(in, action.App{})
					if err != nil {
						t.Fatal(err)
					}
					if err := fault.Inject(ctx, e); err != nil {
						t.Fatal(err)
					}
					if active, err := fault.Active(ctx, e); err != nil || !active {
						t.Fatalf("after inject: active=%t, error=%v", active, err)
					}
					if repair {
						if err := template.ApplyFix(ctx, e, entry.Fixes[0]); err != nil {
							t.Fatal(err)
						}
						got, _ := json.Marshal(s.Objects[tc.object])
						if string(got) != string(baseline) {
							t.Fatalf("repair changed the wrong field: %s", got)
						}
					}
					if err := fault.Undo(ctx, e); err != nil {
						t.Fatal(err)
					}
					got, _ := json.Marshal(s.Objects[tc.object])
					if string(got) != string(baseline) {
						t.Fatalf("undo (after repair=%t) changed the template: %s", repair, got)
					}
				}
			})
		}
	}
}

// These minimal pod specs preserve the field ordering and types used by the
// series renders, without including unrelated manifests or Secret data. The
// chart label of each release of the form is used, so the entries bind on any
// release of their form.
func adaptationWorld(t *testing.T, ref, version string) *conformance.Sim {
	t.Helper()
	s := conformance.NewSim("ns")
	s.AddWorkload(ref, map[string]string{"app": "web"})
	s.AddPod(conformance.Pod{Name: "web", Labels: map[string]string{"app": "web"}, PID: 12})
	chart, spec := "gitaly-10.0.1", `{"volumes":[{"name":"gitaly-config"},{"name":"gitaly-secrets","emptyDir":{}},{"name":"init-gitaly-secrets","projected":{"sources":[{"secret":{"name":"gitlab-gitaly-secret","items":[{"key":"token","path":"gitaly_token"}]}}]}}]}`
	if version == "mounted" {
		chart, spec = "gitaly-10.6.1", `{"volumes":[{"name":"gitaly-config"},{"name":"gitaly-secrets","projected":{"sources":[{"secret":{"name":"gitlab-gitaly-secret","items":[{"key":"token","path":"gitaly/gitaly_token"}]}}]}}]}`
	}
	workload := s.Objects[ref]
	workload["metadata"].(map[string]any)["labels"] = map[string]any{"chart": chart}
	podTemplate := workload["spec"].(map[string]any)["template"].(map[string]any)
	var podSpec map[string]any
	if err := json.Unmarshal([]byte(spec), &podSpec); err != nil {
		t.Fatal(err)
	}
	podTemplate["spec"] = podSpec
	return s
}
