package gitlab_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/all"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// The two forms of gitaly's config template in the series: TOML up to chart
// 10.1 (and again in 10.6), a gomplate JSON document from 10.2 to 10.5.
var gitalyConfigForms = map[string]string{
	"toml": "[gitlab]\nsecret_file = \"/etc/gitlab-secrets/shell/.gitlab_shell_secret\"\nurl = \"http://gitlab-webservice-default.ns.svc:8181/\"\n[gitlab.http-settings]\nself_signed_cert = false\n",
	"json": "{% (`{\"bin_dir\":\"/usr/local/bin\",\"gitlab\":{\"secret_file\":\"/etc/gitlab-secrets/shell/.gitlab_shell_secret\",\"url\":\"http://gitlab-webservice-default.ns.svc:8181/\"},\"listen_addr\":\":8075\"}` | data.JSON | data.ToTOML) %}\n",
}

func TestGitalyInternalAPIURLDriftBothForms(t *testing.T) {
	if err := template.LoadPack(".", "gitlab"); err != nil {
		t.Fatal(err)
	}
	got, ok := template.Get("gitaly-internal-api-url-drift")
	if !ok {
		t.Fatal("missing entry")
	}
	entry := got
	fix := entry.Fixes[0]
	in, err := template.New(entry, targets.Target{ID: "dependency:sts/gitlab-gitaly:8075", Kind: "dependency"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for form, text := range gitalyConfigForms {
		for _, repair := range []bool{false, true} {
			s := conformance.NewSim("ns")
			s.AddWorkload("sts/gitlab-gitaly", map[string]string{"app": "gitaly"})
			pid := 7
			addGitaly := func() {
				pid++
				s.AddPod(conformance.Pod{Name: "gitlab-gitaly-0", Labels: map[string]string{"app": "gitaly"}, PID: pid})
				s.Objects["pod/gitlab-gitaly-0"]["status"].(map[string]any)["conditions"] = []any{map[string]any{"type": "Ready", "status": "True"}}
			}
			addGitaly()
			s.Objects["cm/gitlab-gitaly"] = map[string]any{"metadata": map[string]any{"name": "gitlab-gitaly"}, "data": map[string]any{"config.toml.tpl": text, "configure": "cp /config/* /etc/gitaly/"}}
			cm := func() string {
				return s.Objects["cm/gitlab-gitaly"]["data"].(map[string]any)["config.toml.tpl"].(string)
			}
			// The StatefulSet controller: a deleted gitaly pod is replaced by a Ready one.
			controller := func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
				out, err := s.Runner(ctx, stdin, name, args...)
				if err == nil && slices.Contains(args, "delete") && slices.Contains(args, "gitlab-gitaly-0") {
					addGitaly()
				}
				return out, err
			}
			e := (env.Env{Namespace: "ns", StateDir: t.TempDir()}).WithRunner(controller)
			fault, err := template.AsFault(in, action.App{})
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if err := fault.Inject(ctx, e); err != nil {
				t.Fatalf("%s: inject: %v", form, err)
			}
			if want := strings.Replace(text, ".svc:8181/", ".svc:8180/", 1); cm() != want {
				t.Fatalf("%s: injected text %q", form, cm())
			}
			if on, err := fault.Active(ctx, e); err != nil || !on {
				t.Fatalf("%s: active = %v, %v", form, on, err)
			}
			if repair {
				if err := template.ApplyFix(ctx, e, fix); err != nil {
					t.Fatalf("%s: fix: %v", form, err)
				}
				if cm() != text {
					t.Fatalf("%s: the fix left %q", form, cm())
				}
				if on, _ := fault.Active(ctx, e); on {
					t.Fatalf("%s: active after the fix", form)
				}
			}
			if err := fault.Undo(ctx, e); err != nil {
				t.Fatalf("%s: undo: %v", form, err)
			}
			if cm() != text {
				t.Fatalf("%s (repair=%v): undo left %q", form, repair, cm())
			}
		}
	}
}
