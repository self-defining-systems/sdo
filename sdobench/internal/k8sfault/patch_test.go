package k8sfault

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// fakeKube holds one object as decoded JSON and understands `get -o json`,
// `patch --type=json` (add, replace, remove on object members) and annotate.
type fakeKube struct {
	doc      map[string]any
	notFound bool
	calls    []string
}

func (f *fakeKube) env(t *testing.T) env.Env {
	return env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		f.calls = append(f.calls, line)
		switch {
		case strings.Contains(line, " get ") && strings.Contains(line, "-o json"):
			if f.notFound {
				return []byte(`Error from server (NotFound)`), fmt.Errorf("exit 1")
			}
			return json.Marshal(f.doc)
		case strings.Contains(line, " patch "):
			var ops []struct {
				Op    string          `json:"op"`
				Path  string          `json:"path"`
				Value json.RawMessage `json:"value"`
			}
			p := args[len(args)-1]
			if err := json.Unmarshal([]byte(p), &ops); err != nil {
				return nil, err
			}
			for _, op := range ops {
				parts := strings.Split(op.Path[1:], "/")
				cur := f.doc
				for _, k := range parts[:len(parts)-1] {
					cur = cur[k].(map[string]any)
				}
				last := parts[len(parts)-1]
				_, has := cur[last]
				switch op.Op {
				case "remove":
					if !has {
						return nil, fmt.Errorf("remove of missing %s", op.Path)
					}
					delete(cur, last)
				case "replace":
					if !has {
						return nil, fmt.Errorf("replace of missing %s", op.Path)
					}
					fallthrough
				case "add":
					var v any
					json.Unmarshal(op.Value, &v)
					cur[last] = v
				}
			}
			return nil, nil
		}
		return nil, nil
	})
}

func svc() *fakeKube {
	return &fakeKube{doc: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "web"}, "type": "ClusterIP"}}}
}

func (f *fakeKube) selector() string {
	b, _ := json.Marshal(f.doc["spec"].(map[string]any)["selector"])
	return string(b)
}

var obj = Object{Kind: "svc", Name: "web"}

func TestPatchRestoresCapturedValue(t *testing.T) {
	f := svc()
	e := f.env(t)
	path := StatePath(e, "x", "p")
	edits := []Edit{{Path: "/spec/selector", Value: map[string]string{"app": "web-v2"}}, {Path: "/spec/extra", Value: "1"}}
	if err := PatchWithState(context.Background(), e, path, obj, edits); err != nil {
		t.Fatal(err)
	}
	if on, err := PatchActive(context.Background(), e, path); err != nil || !on {
		t.Fatalf("active=%v err=%v", on, err)
	}
	// A repeated inject keeps the first capture.
	if err := PatchWithState(context.Background(), e, path, obj, edits); err != nil {
		t.Fatal(err)
	}
	res, err := PatchUndo(context.Background(), e, path)
	if err != nil || res.Outcome != Restored {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if f.selector() != `{"app":"web"}` {
		t.Fatalf("selector not restored: %s", f.selector())
	}
	if _, has := f.doc["spec"].(map[string]any)["extra"]; has {
		t.Fatal("a field that did not exist must be removed again")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("state file must be dropped")
	}
	if on, _ := PatchActive(context.Background(), e, path); on {
		t.Fatal("no state means not active")
	}
}

func TestPatchUndoLeavesFieldsSomeoneElseChanged(t *testing.T) {
	f := svc()
	e := f.env(t)
	path := StatePath(e, "x", "p")
	edits := []Edit{{Path: "/spec/selector", Value: map[string]string{"app": "web-v2"}}, {Path: "/spec/type", Value: "NodePort"}}
	if err := PatchWithState(context.Background(), e, path, obj, edits); err != nil {
		t.Fatal(err)
	}
	f.doc["spec"].(map[string]any)["selector"] = map[string]any{"app": "fixed-by-operator"}
	res, err := PatchUndo(context.Background(), e, path)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != ChangedByOther || len(res.Changed) != 1 || res.Changed[0] != "/spec/selector" {
		t.Fatalf("res=%+v", res)
	}
	if f.selector() != `{"app":"fixed-by-operator"}` {
		t.Fatalf("the operator's value must stay: %s", f.selector())
	}
	if f.doc["spec"].(map[string]any)["type"] != "ClusterIP" {
		t.Fatal("the untouched-by-others field must be restored")
	}
	b, err := os.ReadFile(filepath.Join(e.StateDir, "undo-outcomes.jsonl"))
	if err != nil || !strings.Contains(string(b), "changed-by-other") {
		t.Fatalf("outcome not recorded: %q %v", b, err)
	}
}

func TestPatchRemoveEditAndGoneObject(t *testing.T) {
	f := svc()
	e := f.env(t)
	path := StatePath(e, "x", "p")
	if err := PatchWithState(context.Background(), e, path, obj, []Edit{{Path: "/spec/type", Remove: true}}); err != nil {
		t.Fatal(err)
	}
	if on, _ := PatchActive(context.Background(), e, path); !on {
		t.Fatal("removed field should read as active")
	}
	f.notFound = true
	res, err := PatchUndo(context.Background(), e, path)
	if err != nil || res.Outcome != Gone {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if res, _ := PatchUndo(context.Background(), e, path); res.Outcome != NoState {
		t.Fatalf("second undo: %+v", res)
	}
}

func TestStateHelpers(t *testing.T) {
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}
	p := StatePath(e, "g", "link-delay@link:a->b:5432?x=1")
	if !strings.HasPrefix(p, filepath.Join(e.StateDir, "g")) || strings.ContainsAny(filepath.Base(p), ":>?@") {
		t.Fatalf("path %s", p)
	}
	if err := SaveStateOnce(p, map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if err := SaveStateOnce(p, map[string]int{"a": 2}); err != nil {
		t.Fatal(err)
	}
	var got map[string]int
	if ok, err := LoadState(p, &got); err != nil || !ok || got["a"] != 1 {
		t.Fatalf("%v %v %v", ok, err, got)
	}
	if err := DropState(p); err != nil {
		t.Fatal(err)
	}
	if ok, _ := LoadState(p, &got); ok {
		t.Fatal("dropped")
	}
	if err := DropState(p); err != nil {
		t.Fatal("dropping a missing file is fine")
	}
}

func TestNudgeAnnotatesAndClears(t *testing.T) {
	var calls []string
	e := env.Env{Namespace: "ns"}.WithRunner(func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		calls = append(calls, line)
		switch {
		case strings.Contains(line, "jsonpath={.spec.selector.matchLabels}"):
			return []byte(`{"app":"api"}`), nil
		case strings.Contains(line, "get rs"):
			return []byte("replicaset.apps/api-1\nreplicaset.apps/api-2\n"), nil
		}
		return nil, nil
	})
	if err := Nudge(context.Background(), e, "deploy/api"); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(calls, "\n")
	for _, rs := range []string{"api-1", "api-2"} {
		if !strings.Contains(all, "annotate replicaset.apps/"+rs+" resync=1 --overwrite") || !strings.Contains(all, "annotate replicaset.apps/"+rs+" resync-") {
			t.Errorf("rs %s not nudged: %s", rs, all)
		}
	}
}

func TestNudgeStatefulSetDeletesOnlyStuckPodsOfOtherRevisions(t *testing.T) {
	var calls []string
	pods := `{"items":[
 {"metadata":{"name":"db-0","labels":{"controller-revision-hash":"db-bad"}},"status":{"conditions":[{"type":"Ready","status":"False"}]}},
 {"metadata":{"name":"db-1","labels":{"controller-revision-hash":"db-good"}},"status":{"conditions":[{"type":"Ready","status":"False"}]}},
 {"metadata":{"name":"db-2","labels":{"controller-revision-hash":"db-bad"}},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
	e := env.Env{Namespace: "ns"}.WithRunner(func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		calls = append(calls, line)
		switch {
		case strings.Contains(line, "jsonpath={.spec.selector.matchLabels}"):
			return []byte(`{"app":"db"}`), nil
		case strings.Contains(line, "updateRevision"):
			return []byte("db-good"), nil
		case strings.Contains(line, "get pods"):
			return []byte(pods), nil
		}
		return nil, nil
	})
	if err := Nudge(context.Background(), e, "sts/db"); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(calls, "\n")
	if !strings.Contains(all, "delete pod db-0") || strings.Contains(all, "delete pod db-1") || strings.Contains(all, "delete pod db-2") {
		t.Errorf("only the not-ready pod of the old revision is deleted:\n%s", all)
	}
}

func TestParsePodsSkipsTerminatingAndNotRunning(t *testing.T) {
	js := `{"items":[
 {"metadata":{"name":"b"},"spec":{"nodeName":"n1"},"status":{"phase":"Running","containerStatuses":[{"name":"c","containerID":"containerd://b1","state":{"running":{}}}]}},
 {"metadata":{"name":"a"},"spec":{"nodeName":"n2"},"status":{"phase":"Running","containerStatuses":[{"name":"c","containerID":"containerd://a1","state":{"running":{}}}]}},
 {"metadata":{"name":"gone","deletionTimestamp":"x"},"spec":{},"status":{"phase":"Running"}},
 {"metadata":{"name":"pending"},"spec":{},"status":{"phase":"Pending"}}]}`
	pods, err := ParsePods([]byte(js), "c")
	if err != nil || len(pods) != 2 || pods[0].Name != "a" || pods[0].Node != "n2" || pods[0].ContainerID != "containerd://a1" {
		t.Fatalf("%+v %v", pods, err)
	}
}

func TestLinkDelayScriptAndMatch(t *testing.T) {
	s := LinkDelayScript(5432, 300, 20)
	if !strings.Contains(s, "delay 300ms 20ms") || !strings.Contains(s, "dport 5432") {
		t.Fatal(s)
	}
	if !LinkDelayInstalled("qdisc netem 30: parent 1:3", "match 00001538/0000ffff at 20", 5432) {
		t.Fatal("should detect")
	}
	if LinkDelayInstalled("qdisc noqueue", "", 5432) {
		t.Fatal("should not detect")
	}
}

func TestParentOpsAddsMissingParentsOutermostFirst(t *testing.T) {
	doc := map[string]any{"metadata": map[string]any{"name": "s"}}
	ops := parentOps(doc, "/data/s3.json")
	if len(ops) != 1 || ops[0]["path"] != "/data" || ops[0]["op"] != "add" {
		t.Fatalf("ops = %v, want one add of /data", ops)
	}
	if got := parentOps(map[string]any{"data": map[string]any{}}, "/data/k"); len(got) != 0 {
		t.Fatalf("existing parent: ops = %v, want none", got)
	}
	if got := parentOps(map[string]any{}, "/a/b/c"); len(got) != 2 || got[0]["path"] != "/a" || got[1]["path"] != "/a/b" {
		t.Fatalf("nested: ops = %v", got)
	}
}

func TestStatePathSeparatesClustersWithSameNamespace(t *testing.T) {
	a := env.Env{KubeContext: "kind-a", Namespace: "app", StateDir: t.TempDir()}
	b := a
	b.KubeContext = "kind-b"
	if StatePath(a, "templates", "fault-step1") == StatePath(b, "templates", "fault-step1") {
		t.Fatal("two clusters share the captured state for the same fault")
	}
}
