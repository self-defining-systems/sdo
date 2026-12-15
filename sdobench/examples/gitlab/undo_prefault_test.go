package gitlab_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// cluster is a Sim with the controllers the undo needs: a deleted pod, or a
// rolled Deployment's pods, are replaced by Ready pods started at the clock's
// time, and a patch stamps the object's managedFields with it. restarts counts
// the pods replaced per workload.
type cluster struct {
	s        *conformance.Sim
	now      time.Time
	pid      int
	restarts map[string]int
	owner    map[string]string // pod name -> workload ref
	labels   map[string]string // workload ref -> app label
}

func newCluster(t *testing.T) *cluster {
	t.Helper()
	if err := template.LoadPack(".", "gitlab"); err != nil {
		t.Fatal(err)
	}
	return &cluster{s: conformance.NewSim("ns"), now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), pid: 10,
		restarts: map[string]int{}, owner: map[string]string{}, labels: map[string]string{}}
}

func (c *cluster) tick(d time.Duration) { c.now = c.now.Add(d) }

func (c *cluster) workload(ref, app, pod string, containers ...map[string]any) {
	c.s.AddWorkload(ref, map[string]string{"app": app}, containers...)
	c.labels[ref] = app
	c.owner[pod] = ref
	c.addPod(pod)
}

func (c *cluster) addPod(name string) {
	c.pid++
	ref := c.owner[name]
	c.s.AddPod(conformance.Pod{Name: name, Labels: map[string]string{"app": c.labels[ref]}, PID: c.pid})
	st := c.s.Objects["pod/"+name]["status"].(map[string]any)
	st["conditions"] = []any{map[string]any{"type": "Ready", "status": "True"}}
	st["containerStatuses"].([]any)[0].(map[string]any)["state"] = map[string]any{"running": map[string]any{"startedAt": c.now.Format(time.RFC3339)}}
}

func (c *cluster) stamp(key string) {
	md := c.s.Objects[key]["metadata"].(map[string]any)
	md["managedFields"] = []any{map[string]any{"manager": "kubectl", "operation": "Update", "time": c.now.Format(time.RFC3339)}}
}

func (c *cluster) env(t *testing.T) env.Env {
	return (env.Env{Namespace: "ns", StateDir: t.TempDir()}).WithRunner(func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		out, err := c.s.Runner(ctx, stdin, name, args...)
		if err != nil || name != "kubectl" {
			return out, err
		}
		for len(args) > 1 && strings.HasPrefix(args[0], "-") { // --context X -n NS
			args = args[2:]
		}
		verb := args[0]
		switch {
		case verb == "delete" && len(args) > 2 && args[1] == "pod":
			if ref, ok := c.owner[args[2]]; ok {
				c.restarts[ref]++
				c.addPod(args[2])
			}
		case verb == "rollout" && len(args) > 2 && args[1] == "restart":
			for pod, ref := range c.owner {
				if ref == args[2] {
					c.restarts[ref]++
					c.addPod(pod)
				}
			}
		case verb == "patch":
			key := args[1]
			if !strings.Contains(key, "/") {
				key = args[1] + "/" + args[2]
			}
			key = strings.Replace(strings.Replace(key, "configmap/", "cm/", 1), "statefulset/", "sts/", 1)
			if _, ok := c.s.Objects[key]; ok {
				c.stamp(key)
			}
		}
		return out, err
	})
}

func runner(t *testing.T, name string) *template.Runner {
	t.Helper()
	en, ok := template.Get(name)
	if !ok {
		t.Fatalf("missing entry %s", name)
	}
	in, err := template.New(en, targets.Target{ID: "dependency:sts/gitlab-gitaly:8075", Kind: "dependency"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := template.AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func notes(e env.Env, f fault.Fault) string {
	return strings.Join(f.(fault.UndoNoter).UndoNotes(e), "\n")
}

const gitalyTOML = "[gitlab]\nurl = \"http://gitlab-webservice-default.ns.svc:8181/\"\n"

// The url-drift entry edits a substring of Gitaly's config template and
// restarts Gitaly at inject and at undo. Its undo must be a no-op when an
// operator already put the port back and restarted Gitaly afterwards (the
// harness's restart opened a second incident on a repaired app), must still
// restart Gitaly when the restore has not been read by a restart yet, and must
// restore and restart when the fault is still in place.
func TestUndoOfURLDriftLeavesARepairedGitalyAlone(t *testing.T) {
	cmText := func(c *cluster) string {
		return c.s.Objects["cm/gitlab-gitaly"]["data"].(map[string]any)["config.toml.tpl"].(string)
	}
	setText := func(c *cluster, text string) {
		c.s.Objects["cm/gitlab-gitaly"]["data"].(map[string]any)["config.toml.tpl"] = text
		c.stamp("cm/gitlab-gitaly")
	}
	for _, tc := range []struct {
		name         string
		repair       func(c *cluster)
		wantText     string
		wantRestarts int // gitaly restarts by the undo
		wantNote     string
	}{
		{name: "still faulted", repair: func(*cluster) {}, wantText: gitalyTOML, wantRestarts: 1},
		{name: "restored and restarted after", repair: func(c *cluster) {
			setText(c, gitalyTOML)
			c.tick(5 * time.Second)
			c.addPod("gitlab-gitaly-0")
		}, wantText: gitalyTOML, wantRestarts: 0, wantNote: "undo skipped: target already at pre-fault state"},
		{name: "restored, pod predates the restore", repair: func(c *cluster) {
			c.addPod("gitlab-gitaly-0")
			c.tick(5 * time.Second)
			setText(c, gitalyTOML)
		}, wantText: gitalyTOML, wantRestarts: 1, wantNote: "restarted sts/gitlab-gitaly"},
		{name: "changed to a third value", repair: func(c *cluster) {
			setText(c, strings.Replace(gitalyTOML, ".svc:8181/", ".svc:8282/", 1))
			c.tick(5 * time.Second)
			c.addPod("gitlab-gitaly-0")
		}, wantText: strings.Replace(gitalyTOML, ".svc:8181/", ".svc:8282/", 1), wantRestarts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(t)
			c.workload("sts/gitlab-gitaly", "gitaly", "gitlab-gitaly-0")
			c.s.Objects["cm/gitlab-gitaly"] = map[string]any{"metadata": map[string]any{"name": "gitlab-gitaly"}, "data": map[string]any{"config.toml.tpl": gitalyTOML}}
			e := c.env(t)
			f := runner(t, "gitaly-internal-api-url-drift")
			ctx := t.Context()
			c.tick(time.Minute)
			if err := f.Inject(ctx, e); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(cmText(c), ".svc:8180/") || c.restarts["sts/gitlab-gitaly"] != 1 {
				t.Fatalf("inject: text %q, restarts %d", cmText(c), c.restarts["sts/gitlab-gitaly"])
			}
			c.tick(time.Minute)
			tc.repair(c)
			c.tick(time.Minute)
			before := c.restarts["sts/gitlab-gitaly"]
			calls := len(c.s.Calls)
			if err := f.Undo(ctx, e); err != nil {
				t.Fatal(err)
			}
			if got := cmText(c); got != tc.wantText {
				t.Errorf("config after undo %q, want %q", got, tc.wantText)
			}
			if got := c.restarts["sts/gitlab-gitaly"] - before; got != tc.wantRestarts {
				t.Errorf("undo restarted gitaly %d times, want %d", got, tc.wantRestarts)
			}
			if tc.wantRestarts == 0 {
				for _, call := range c.s.Calls[calls:] {
					if strings.Contains(call, " patch ") || strings.Contains(call, " delete ") {
						t.Errorf("undo wrote although the target was at its pre-fault state: %s", call)
					}
				}
			}
			if n := notes(e, f); !strings.Contains(n, tc.wantNote) || (tc.wantNote == "" && n != "") {
				t.Errorf("undo notes %q, want %q", n, tc.wantNote)
			}
			if on, err := f.Active(ctx, e); err != nil || on {
				t.Errorf("active after undo: %v, %v", on, err)
			}
		})
	}
}

// The auth-token entry rotates a Secret's value and restarts gitaly at
// inject, and gitaly, sidekiq and webservice at undo. With the Secret restored
// by an operator, only a reader whose pods predate the restore is restarted.
func TestUndoOfTokenRotationRestartsOnlyStaleReaders(t *testing.T) {
	const token = "b3JpZ2luYWwtdG9rZW4="
	for _, tc := range []struct {
		name  string
		fresh []string // workloads restarted after the operator's restore
		want  map[string]int
	}{
		{name: "every reader restarted after the restore", fresh: []string{"sts/gitlab-gitaly", "deploy/gitlab-sidekiq-all-in-1-v2", "deploy/gitlab-webservice-default"},
			want: map[string]int{}},
		{name: "webservice still on the old pods", fresh: []string{"sts/gitlab-gitaly", "deploy/gitlab-sidekiq-all-in-1-v2"},
			want: map[string]int{"deploy/gitlab-webservice-default": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(t)
			c.workload("sts/gitlab-gitaly", "gitaly", "gitlab-gitaly-0")
			c.workload("deploy/gitlab-sidekiq-all-in-1-v2", "sidekiq", "sidekiq-1")
			c.workload("deploy/gitlab-webservice-default", "webservice", "webservice-1")
			c.s.Objects["secret/gitlab-gitaly-secret"] = map[string]any{"metadata": map[string]any{"name": "gitlab-gitaly-secret"}, "data": map[string]any{"token": token}}
			e := c.env(t)
			f := runner(t, "gitaly-auth-token-mismatch")
			ctx := t.Context()
			if err := f.Inject(ctx, e); err != nil {
				t.Fatal(err)
			}
			c.tick(time.Minute)
			c.s.Objects["secret/gitlab-gitaly-secret"]["data"].(map[string]any)["token"] = token
			c.stamp("secret/gitlab-gitaly-secret")
			c.tick(5 * time.Second)
			for _, ref := range tc.fresh {
				for pod, owner := range c.owner {
					if owner == ref {
						c.addPod(pod)
					}
				}
			}
			c.tick(time.Minute)
			before := map[string]int{}
			for k, v := range c.restarts {
				before[k] = v
			}
			if err := f.Undo(ctx, e); err != nil {
				t.Fatal(err)
			}
			got := map[string]int{}
			for k, v := range c.restarts {
				if d := v - before[k]; d > 0 {
					got[k] = d
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("undo restarted %v, want %v", got, tc.want)
			}
			if v := c.s.Objects["secret/gitlab-gitaly-secret"]["data"].(map[string]any)["token"]; v != token {
				t.Errorf("token after undo %v", v)
			}
			if !strings.Contains(notes(e, f), "target already at pre-fault state") {
				t.Errorf("notes %q", notes(e, f))
			}
		})
	}
}

// The token-source entry repoints a projected Secret source of the Gitaly
// StatefulSet. A source an operator already put back is not written again;
// a source still repointed is restored.
func TestUndoOfStatefulSetProjectionSkipsARestoredSource(t *testing.T) {
	orig := map[string]any{"name": "gitlab-gitaly-secret", "items": []any{map[string]any{"key": "token", "path": "gitaly_token"}}}
	for _, repaired := range []bool{false, true} {
		t.Run(fmt.Sprint("repaired=", repaired), func(t *testing.T) {
			c := newCluster(t)
			c.workload("sts/gitlab-gitaly", "gitaly", "gitlab-gitaly-0", map[string]any{"name": "gitaly", "image": "gitaly:1"})
			spec := c.s.Objects["sts/gitlab-gitaly"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			source := func() map[string]any {
				return spec["volumes"].([]any)[0].(map[string]any)["projected"].(map[string]any)["sources"].([]any)[0].(map[string]any)
			}
			spec["volumes"] = []any{map[string]any{"name": "init-gitaly-secrets", "projected": map[string]any{"sources": []any{map[string]any{"secret": orig}}}}}
			e := c.env(t)
			f := runner(t, "gitaly-token-source-init-copy")
			ctx := t.Context()
			if err := f.Inject(ctx, e); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(source()["secret"]) == fmt.Sprint(orig) {
				t.Fatal("inject did not repoint the source")
			}
			if repaired {
				source()["secret"] = map[string]any{"name": "gitlab-gitaly-secret", "items": []any{map[string]any{"key": "token", "path": "gitaly_token"}}}
				c.stamp("sts/gitlab-gitaly")
			}
			calls := len(c.s.Calls)
			if err := f.Undo(ctx, e); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(source()["secret"]) != fmt.Sprint(orig) {
				t.Errorf("source after undo %v", source()["secret"])
			}
			patched := slices.ContainsFunc(c.s.Calls[calls:], func(s string) bool { return strings.Contains(s, " patch ") })
			if patched == repaired {
				t.Errorf("undo patched the StatefulSet: %v (repaired %v)", patched, repaired)
			}
			if got := strings.Contains(notes(e, f), "undo skipped: target already at pre-fault state"); got != repaired {
				t.Errorf("notes %q (repaired %v)", notes(e, f), repaired)
			}
		})
	}
}
