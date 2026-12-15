package patchfield

import (
	"context"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.Objects["svc/web"] = map[string]any{"metadata": map[string]any{"name": "web"}, "spec": map[string]any{"selector": map[string]any{"app": "web", "tier": "front"}}}
	s.AddWorkload("deploy/api", map[string]string{"app": "api"}, map[string]any{"name": "api", "image": "x:1",
		"env": []any{map[string]any{"name": "A", "value": "1"}, map[string]any{"name": "DB_TIMEOUT", "value": "2s"}}})
	return s
}

func TestConformanceAppendToSelector(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: world,
		Args: action.Args{"object": "svc/web", "path": []any{"spec", "selector", "app"}, "op": "append", "value": "-v2"},
		Tamper: func(s *conformance.Sim) {
			s.Objects["svc/web"]["spec"].(map[string]any)["selector"].(map[string]any)["app"] = "web-fixed"
		}})
}

func TestConformanceEnvValueBySelector(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: world,
		Args: action.Args{"object": "deploy/api", "path": "/spec/template/spec/containers/name=api/env/name=DB_TIMEOUT/value", "value": "2ms", "wait_rollout": true}})
}

func TestConformanceNudgeAfterUndo(t *testing.T) {
	w := func() *conformance.Sim {
		s := world()
		s.Objects["rs/api-1"] = map[string]any{"metadata": map[string]any{"name": "api-1", "labels": map[string]any{"app": "api"}}}
		return s
	}
	conformance.Run(t, conformance.Case{Action: patchField{}, World: w,
		Args: action.Args{"object": "svc/web", "path": "/spec/selector/tier", "op": "remove", "nudge": "deploy/api"}})
}

func TestConformanceRemove(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: world,
		Args: action.Args{"object": "svc/web", "path": "/spec/selector/tier", "op": "remove"}})
}

func TestConformanceAppendItemShadowsEnv(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: world,
		Args: action.Args{"object": "deploy/api", "path": "/spec/template/spec/containers/name=api/env", "op": "append-item",
			"value": map[string]any{"name": "DB_TIMEOUT", "value": "1ms"}}})
}

func TestConformanceAppendItemToList(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: world,
		Args: action.Args{"object": "deploy/api", "path": "/spec/template/spec/containers/name=api/env", "op": "append-item",
			"value": map[string]any{"name": "GOGC", "value": "1"}}})
}

func TestConformanceAppendItemToAbsentField(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: world,
		Args: action.Args{"object": "deploy/api", "path": "/spec/template/spec/initContainers", "op": "append-item",
			"value": map[string]any{"name": "wait", "image": "x:1"}}})
}

func probeWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"}, map[string]any{"name": "api", "image": "x:1",
		"livenessProbe": map[string]any{"httpGet": map[string]any{"path": "/h", "port": 8080}, "periodSeconds": 10, "timeoutSeconds": 3}})
	return s
}

func TestConformanceMergeKeepsOtherKeys(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: probeWorld,
		Args: action.Args{"object": "deploy/api", "path": "/spec/template/spec/containers/name=api/livenessProbe", "op": "merge",
			// failureThreshold is absent before the fault: Undo must remove it again
			"value": map[string]any{"periodSeconds": 1, "timeoutSeconds": 1, "failureThreshold": 1}},
		Tamper: func(s *conformance.Sim) {
			c := s.Objects["deploy/api"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
			c["livenessProbe"] = map[string]any{"tcpSocket": map[string]any{"port": 80}}
		}})
}

// A merge into an absent object (a pod template without annotations) sets
// it whole, and Undo removes it again.
func TestConformanceMergeIntoAbsentObject(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: world,
		Args: action.Args{"object": "deploy/api", "path": "/spec/template/metadata/annotations", "op": "merge",
			"value": map[string]any{"kubectl.kubernetes.io/restartedAt": "2026-01-01T00:00:00Z"}}})
}

func TestMergeNeedsObject(t *testing.T) {
	s := probeWorld()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	err := patchField{}.Inject(context.Background(), e, action.Call{State: t.TempDir() + "/s.json", Args: action.Args{
		"object": "deploy/api", "path": "/spec/replicas", "op": "merge", "value": "x"}})
	if err == nil {
		t.Fatal("merge of a string must fail")
	}
}

func TestPointer(t *testing.T) {
	p, err := Pointer([]any{"spec", "selector", "app.kubernetes.io/name"})
	if err != nil || p != "/spec/selector/app.kubernetes.io~1name" {
		t.Fatalf("%q %v", p, err)
	}
}

// TestClusterConformance runs against a real namespace (SDOBENCH_CONFORMANCE_NS).
func TestClusterConformance(t *testing.T) {
	conformance.RunCluster(t, conformance.ClusterCase{Action: patchField{},
		Args: action.Args{"object": "cm/settings", "path": "/data/timeout", "value": "1ms"},
		Setup: func(ctx context.Context, e env.Env) error {
			_, err := e.Kubectl(ctx, "create", "configmap", "settings", "--from-literal=timeout=2s")
			return err
		},
		Observe: func(ctx context.Context, e env.Env) (string, error) {
			out, err := e.Kubectl(ctx, "get", "cm", "settings", "-o", "jsonpath={.data}")
			return strings.TrimSpace(string(out)), err
		}})
}

const envPath = "/spec/template/spec/containers/name=api/env"

func envOf(s *conformance.Sim) []any {
	c := s.Objects["deploy/api"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	l, _ := c["env"].([]any)
	return l
}

func appendEnv(t *testing.T, e env.Env, state, name, value string) {
	t.Helper()
	err := patchField{}.Inject(context.Background(), e, action.Call{State: state, Args: action.Args{
		"object": "deploy/api", "path": envPath, "op": "append-item", "value": map[string]any{"name": name, "value": value}}})
	if err != nil {
		t.Fatal(err)
	}
}

// Two append-item steps on one list: each step reads active while its own item
// is in the list, whatever a later step added after it (it used to compare the
// whole list each step wrote), and undoing last first restores the list.
func TestAppendItemStepsReadActiveByTheirOwnItem(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	st1, st2 := t.TempDir()+"/s1.json", t.TempDir()+"/s2.json"
	c1 := action.Call{State: st1, Args: action.Args{"object": "deploy/api", "path": envPath, "op": "append-item", "value": map[string]any{"name": "HTTP_PROXY", "value": "http://p:3128"}}}
	c2 := action.Call{State: st2, Args: action.Args{"object": "deploy/api", "path": envPath, "op": "append-item", "value": map[string]any{"name": "HTTPS_PROXY", "value": "http://p:3128"}}}
	ctx := context.Background()
	for _, c := range []action.Call{c1, c2} {
		if err := (patchField{}).Inject(ctx, e, c); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []action.Call{c1, c2} {
		if on, err := (patchField{}).Active(ctx, e, c); err != nil || !on {
			t.Errorf("step %d: active=%v err=%v; both appended items are in the list", i+1, on, err)
		}
	}
	// the first item removed by someone: step 1 reads inactive, step 2 still active
	list := envOf(s)
	var kept []any
	for _, it := range list {
		if it.(map[string]any)["name"] != "HTTP_PROXY" {
			kept = append(kept, it)
		}
	}
	c := s.Objects["deploy/api"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	c["env"] = kept
	if on, _ := (patchField{}).Active(ctx, e, c1); on {
		t.Error("step 1 reads active after its item was removed")
	}
	if on, _ := (patchField{}).Active(ctx, e, c2); !on {
		t.Error("step 2 reads inactive though its item is in the list")
	}
}

func TestAppendItemUndoLastFirstRestores(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	ctx := context.Background()
	before := len(envOf(s))
	st1, st2 := t.TempDir()+"/s1.json", t.TempDir()+"/s2.json"
	appendEnv(t, e, st1, "HTTP_PROXY", "x")
	appendEnv(t, e, st2, "HTTPS_PROXY", "x")
	for _, st := range []string{st2, st1} {
		if err := (patchField{}).Undo(ctx, e, action.Call{State: st, Args: action.Args{"object": "deploy/api", "path": envPath, "op": "append-item"}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(envOf(s)); got != before {
		t.Fatalf("env has %d entries after undoing both steps, want %d", got, before)
	}
}

// For op set, the latest step on a field owns it: the template runner asks the
// action whether a later step supersedes an earlier one.
func TestSetStepsOnOnePathSupersede(t *testing.T) {
	set := func(path string, v any) action.Args {
		return action.Args{"object": "deploy/api", "path": path, "op": "set", "value": v}
	}
	p := patchField{}
	var sup action.Superseder = p
	if !sup.SupersededBy(set("/spec/replicas", 2), set("/spec/replicas", 3)) {
		t.Error("a later set on the same path must supersede")
	}
	if sup.SupersededBy(set("/spec/replicas", 2), set("/spec/minReadySeconds", 3)) {
		t.Error("another path does not supersede")
	}
	other := set("/spec/replicas", 3)
	other["object"] = "deploy/web"
	if sup.SupersededBy(set("/spec/replicas", 2), other) {
		t.Error("another object does not supersede")
	}
	ai := action.Args{"object": "deploy/api", "path": "/spec/replicas", "op": "append-item", "value": 1}
	if sup.SupersededBy(ai, set("/spec/replicas", 3)) {
		t.Error("an append-item step reads its own item; nothing supersedes it")
	}
}

// A quoted "{{param.n}}" binds to a number, but env values (and annotation,
// label and ConfigMap values) are strings in the API: the patch writes a string.
func TestNumbersForStringFieldsAreWrittenAsStrings(t *testing.T) {
	cases := map[string]action.Args{
		"env value path": {"object": "deploy/api", "path": envPath + "/name=DB_TIMEOUT/value", "value": 16.0},
		"env item":       {"object": "deploy/api", "path": envPath, "op": "append-item", "value": map[string]any{"name": "MAX", "value": 16.0}},
		"env list":       {"object": "deploy/api", "path": envPath, "value": []any{map[string]any{"name": "MAX", "value": 16.0}, map[string]any{"name": "ON", "value": true}}},
	}
	for name, args := range cases {
		s := world()
		e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
		if err := (patchField{}).Inject(context.Background(), e, action.Call{State: t.TempDir() + "/s.json", Args: args}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		found := false
		for _, it := range envOf(s) {
			m := it.(map[string]any)
			if v, ok := m["value"]; ok {
				if _, isStr := v.(string); !isStr {
					t.Errorf("%s: env %v value is %T, want a string", name, m["name"], v)
				}
				if m["name"] == "MAX" || m["name"] == "DB_TIMEOUT" {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("%s: the injected variable is missing: %v", name, envOf(s))
		}
	}
}

func TestNonStringFieldsKeepTheirType(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	if err := (patchField{}).Inject(context.Background(), e, action.Call{State: t.TempDir() + "/s.json", Args: action.Args{
		"object": "deploy/api", "path": "/spec/replicas", "value": 3.0}}); err != nil {
		t.Fatal(err)
	}
	if got := s.Objects["deploy/api"]["spec"].(map[string]any)["replicas"]; got != 3.0 {
		t.Fatalf("replicas = %#v, want the number 3", got)
	}
}

func setEnvList(t *testing.T, e env.Env, state string, items ...any) action.Call {
	t.Helper()
	c := action.Call{State: state, Args: action.Args{"object": "deploy/api", "path": envPath, "op": "set", "value": items}}
	if err := (patchField{}).Inject(context.Background(), e, c); err != nil {
		t.Fatal(err)
	}
	return c
}

// A set of a list followed by an append-item to it: the set is read by its own
// value (the live list starts with it), the append-item by its own element, and
// neither supersedes the other. When the operator removes what the set wrote,
// the set reads inactive even though the appended element is still there.
func TestSetThenAppendItemEachReadByItsOwnValue(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	ctx := context.Background()
	set := setEnvList(t, e, t.TempDir()+"/s1.json",
		map[string]any{"name": "A", "value": "1"}, map[string]any{"name": "B", "value": "2"})
	app := action.Call{State: t.TempDir() + "/s2.json", Args: action.Args{"object": "deploy/api", "path": envPath, "op": "append-item", "value": map[string]any{"name": "C", "value": "3"}}}
	if err := (patchField{}).Inject(ctx, e, app); err != nil {
		t.Fatal(err)
	}
	if (patchField{}).SupersededBy(set.Args, app.Args) || (patchField{}).SupersededBy(app.Args, set.Args) {
		t.Fatal("a set and an append-item on one list do not supersede each other")
	}
	for name, c := range map[string]action.Call{"set": set, "append-item": app} {
		if on, err := (patchField{}).Active(ctx, e, c); err != nil || !on {
			t.Errorf("%s: active=%v err=%v", name, on, err)
		}
	}
	// the operator removes A and B: only C is left
	c := s.Objects["deploy/api"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	c["env"] = []any{map[string]any{"name": "C", "value": "3"}}
	if on, _ := (patchField{}).Active(ctx, e, set); on {
		t.Error("the set reads active after the operator removed what it wrote")
	}
	if on, _ := (patchField{}).Active(ctx, e, app); !on {
		t.Error("the append-item lost its element")
	}
}

func TestOwnershipFollowsOverlapOfPathsAndObjectSpelling(t *testing.T) {
	set := func(object, path string) action.Args {
		return action.Args{"object": object, "path": path, "op": "set", "value": "x"}
	}
	p := patchField{}
	cases := []struct {
		name           string
		earlier, later action.Args
		want           bool
	}{
		{"same path", set("deploy/api", "/spec/replicas"), set("deploy/api", "/spec/replicas"), true},
		{"deploy and deployment", set("deploy/api", "/spec/replicas"), set("Deployment/api", "/spec/replicas"), true},
		{"later edit inside the path", set("deploy/api", envPath), set("deploy/api", envPath+"/name=A/value"), true},
		{"later set of the parent", set("deploy/api", envPath+"/name=A/value"), set("deploy/api", envPath), true},
		{"sibling paths", set("deploy/api", "/spec/replicas"), set("deploy/api", "/spec/replicasX"), false},
		{"other object", set("deploy/api", "/spec/replicas"), set("deploy/web", "/spec/replicas"), false},
		{"other kind of object", set("deploy/api", "/spec/replicas"), set("sts/api", "/spec/replicas"), false},
	}
	for _, c := range cases {
		if got := p.SupersededBy(c.earlier, c.later); got != c.want {
			t.Errorf("%s: SupersededBy = %v, want %v", c.name, got, c.want)
		}
	}
	rm := set("deploy/api", "/spec/replicas")
	rm["op"] = "remove"
	if !p.SupersededBy(set("deploy/api", "/spec/replicas"), rm) {
		t.Error("a later remove of the path owns it")
	}
	merge := set("deploy/api", "/spec/replicas")
	merge["op"] = "merge"
	if p.SupersededBy(set("deploy/api", "/spec/replicas"), merge) || p.SupersededBy(merge, set("deploy/api", "/spec/replicas")) {
		t.Error("merge steps are read by their own keys")
	}
}

func TestStringCoercionIgnoresTheCaseOfTheKindAndCoversStringData(t *testing.T) {
	obj := func(kind string) k8sfault.Object { return k8sfault.Object{Kind: kind, Name: "x"} }
	for _, k := range []string{"cm", "ConfigMap", "configmaps"} {
		if got := stringFields(obj(k), []string{"data", "timeout"}, 16.0); got != "16" {
			t.Errorf("%s data: %#v", k, got)
		}
	}
	if got := stringFields(obj("Secret"), []string{"stringData", "pin"}, 7.0); got != "7" {
		t.Errorf("secret stringData: %#v", got)
	}
	if got := stringFields(obj("Secret"), []string{"data", "pin"}, 7.0); got != 7.0 {
		t.Errorf("secret data is base64 text the caller writes: %#v", got)
	}
	if got := stringFields(obj("ConfigMap"), []string{"binaryData", "x"}, 7.0); got != 7.0 {
		t.Errorf("binaryData: %#v", got)
	}
}

// `{{param.n|text}}` already binds to a string (internal/template): the coercion leaves a string alone
// (no second conversion), and a bare binding that bound to a number still reaches the API as a string.
func TestStringCoercionAndTheTextBindingAgree(t *testing.T) {
	obj := k8sfault.Object{Kind: "deploy", Name: "api"}
	segs := []string{"spec", "template", "spec", "containers", "name=api", "env", "name=MAX", "value"}
	if got := stringFields(obj, segs, "16"); got != "16" {
		t.Errorf("a string (from |text) changed: %#v", got)
	}
	if got := stringFields(obj, segs, 16.0); got != "16" {
		t.Errorf("a bare numeric binding: %#v", got)
	}
}

const gitalyTOML = "[gitlab]\nsecret_file = \"/etc/gitlab-secrets/shell/.gitlab_shell_secret\"\nurl = \"http://gitlab-webservice-default.ns.svc:8181/\"\n"

func configWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.Objects["cm/gitaly"] = map[string]any{"metadata": map[string]any{"name": "gitaly"}, "data": map[string]any{"config.toml.tpl": gitalyTOML}}
	return s
}

func cmText(s *conformance.Sim) string {
	return s.Objects["cm/gitaly"]["data"].(map[string]any)["config.toml.tpl"].(string)
}

func setCMText(s *conformance.Sim, v string) {
	s.Objects["cm/gitaly"]["data"].(map[string]any)["config.toml.tpl"] = v
}

var replaceArgs = action.Args{"object": "cm/gitaly", "path": "/data/config.toml.tpl", "op": "replace", "find": ".svc:8181/", "value": ".svc:8180/"}

func TestConformanceReplaceSubstring(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: configWorld, Args: replaceArgs,
		Tamper: func(s *conformance.Sim) { setCMText(s, gitalyTOML+"# restored by hand\n") }})
}

// Undo puts the old substring back in the live text and keeps every other
// edit of that text; once the new substring is gone (an operator fixed it)
// it writes nothing.
func TestReplaceUndoKeepsOtherEdits(t *testing.T) {
	ctx := context.Background()
	s := configWorld()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	c := action.Call{State: t.TempDir() + "/s.json", Args: replaceArgs}
	if err := (patchField{}).Inject(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cmText(s), ".svc:8180/") || strings.Contains(cmText(s), ".svc:8181/") {
		t.Fatalf("inject: %q", cmText(s))
	}
	setCMText(s, "# header added by someone\n"+cmText(s))
	if on, err := (patchField{}).Active(ctx, e, c); err != nil || !on {
		t.Fatalf("active after an unrelated edit = %v, %v", on, err)
	}
	if err := (patchField{}).Undo(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	if want := "# header added by someone\n" + gitalyTOML; cmText(s) != want {
		t.Fatalf("undo: %q, want %q", cmText(s), want)
	}

	s = configWorld()
	e = env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	c.State = t.TempDir() + "/s.json"
	if err := (patchField{}).Inject(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	fixed := strings.Replace(cmText(s), ".svc:8180/", ".svc:9000/", 1)
	setCMText(s, fixed)
	if on, _ := (patchField{}).Active(ctx, e, c); on {
		t.Fatal("active after the operator replaced the new substring")
	}
	if err := (patchField{}).Undo(ctx, e, c); err != nil || cmText(s) != fixed {
		t.Fatalf("undo wrote over the operator's fix: %v %q", err, cmText(s))
	}
}

func TestReplaceRefusesAmbiguousText(t *testing.T) {
	for name, text := range map[string]string{
		"absent":  "url = \"http://x:8080/\"\n",
		"twice":   gitalyTOML + "url2 = \"http://y.svc:8181/\"\n",
		"present": gitalyTOML + "# .svc:8180/\n",
	} {
		s := configWorld()
		setCMText(s, text)
		e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
		err := (patchField{}).Inject(context.Background(), e, action.Call{State: t.TempDir() + "/s.json", Args: replaceArgs})
		if err == nil || cmText(s) != text {
			t.Fatalf("%s: inject = %v, text %q", name, err, cmText(s))
		}
	}
}

func volumeWorld(itemPath string) func() *conformance.Sim {
	return func() *conformance.Sim {
		s := conformance.NewSim("ns")
		s.AddWorkload("sts/gitaly", map[string]string{"app": "gitaly"}, map[string]any{"name": "gitaly", "image": "x:1"})
		ps := s.Objects["sts/gitaly"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		ps["volumes"] = []any{
			map[string]any{"name": "gitaly-config"},
			map[string]any{"name": "secrets", "projected": map[string]any{"sources": []any{map[string]any{"secret": map[string]any{
				"name": "token-secret", "items": []any{map[string]any{"key": "token", "path": itemPath}}}}}}},
		}
		return s
	}
}

var requireArgs = action.Args{"object": "sts/gitaly", "path": "/spec/template/spec/volumes/name=secrets/projected/sources/0/secret",
	"value":   map[string]any{"name": "other-secret", "items": []any{map[string]any{"key": "password", "path": "gitaly_token"}}},
	"require": map[string]any{"/spec/template/spec/volumes/name=secrets/projected/sources/0/secret/items/0/path": "gitaly_token"}}

func TestConformanceRequireHolds(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchField{}, World: volumeWorld("gitaly_token"), Args: requireArgs})
}

// An entry written for one form of an object writes nothing on another form.
func TestRequireRefusesOtherForm(t *testing.T) {
	s := volumeWorld("gitaly/gitaly_token")()
	before := s.State()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	st := t.TempDir() + "/s.json"
	err := (patchField{}).Inject(context.Background(), e, action.Call{State: st, Args: requireArgs})
	if err == nil || !strings.Contains(err.Error(), "require") || s.State() != before || k8sfault.HasState(st) {
		t.Fatalf("inject on the other form = %v (changed: %v)", err, s.State() != before)
	}
	gone := action.Args{}
	for k, v := range requireArgs {
		gone[k] = v
	}
	gone["require"] = map[string]any{"/spec/template/spec/volumes/name=init-secrets/projected": map[string]any{}}
	if err := (patchField{}).Inject(context.Background(), e, action.Call{State: st, Args: gone}); err == nil || s.State() != before {
		t.Fatalf("inject with a missing element = %v", err)
	}
}
