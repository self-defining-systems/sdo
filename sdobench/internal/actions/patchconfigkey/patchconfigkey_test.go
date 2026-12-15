package patchconfigkey

import (
	"context"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/configkey"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

const flags = `{
  "$schema": "https://flagd.dev/schema/v0/flags.json",
  "flags": {
    "paymentFailure": {"state": "ENABLED", "variants": {"on": 0.5, "off": 0}, "defaultVariant": "off"},
    "adFailure": {"state": "ENABLED", "variants": {"on": true, "off": false}, "defaultVariant": "off"}
  }
}
`

const settings = "# app\n[server]\nread_timeout = 30s\n"

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.Objects["cm/flagd-config"] = map[string]any{"metadata": map[string]any{"name": "flagd-config"},
		"data": map[string]any{"demo.flagd.json": flags, "other": "keep"}}
	s.Objects["cm/app"] = map[string]any{"metadata": map[string]any{"name": "app"}, "data": map[string]any{"app.ini": settings}}
	s.AddWorkload("deploy/flagd", map[string]string{"app": "flagd"}, map[string]any{"name": "flagd", "image": "x:1"})
	return s
}

func data(s *conformance.Sim, cm, key string) string {
	return s.Objects["cm/"+cm]["data"].(map[string]any)[key].(string)
}

var payment = action.Args{"object": "cm/flagd-config", "key": "demo.flagd.json", "path": "/flags/paymentFailure/defaultVariant", "value": "on"}

func TestConformanceJSONFlag(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchConfigKey{}, World: world, Args: payment,
		Tamper: func(s *conformance.Sim) {
			s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"] = `{"flags":{}}`
		}})
}

func TestConformanceINIWithRestart(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchConfigKey{}, World: world,
		Args: action.Args{"object": "cm/app", "key": "app.ini", "path": "server.read_timeout", "value": "1ms", "reload": "restart", "workload": "deploy/flagd"}})
}

// Inject writes only the one key's value; Undo puts the exact original bytes back.
func TestInjectChangesOnlyTheKeyAndUndoRestoresBytes(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	c := action.Call{State: t.TempDir() + "/s.json", Args: payment}
	ctx := context.Background()
	if err := (patchConfigKey{}).Inject(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	got := data(s, "flagd-config", "demo.flagd.json")
	want := strings.Replace(flags, `"defaultVariant": "off"},
    "adFailure"`, `"defaultVariant": "on"},
    "adFailure"`, 1)
	if got != want {
		t.Fatalf("after inject:\n%s", got)
	}
	if data(s, "flagd-config", "other") != "keep" {
		t.Error("another key of the ConfigMap changed")
	}
	if on, err := (patchConfigKey{}).Active(ctx, e, c); err != nil || !on {
		t.Fatalf("Active = %v, %v", on, err)
	}
	if err := (patchConfigKey{}).Undo(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	if data(s, "flagd-config", "demo.flagd.json") != flags {
		t.Fatal("undo did not restore the exact original bytes")
	}
	if on, _ := (patchConfigKey{}).Active(ctx, e, c); on {
		t.Error("still active after undo")
	}
}

// An operator who fixes the injected key itself keeps the fix; an operator who edits
// another key keeps that edit, and the injected key is still put back (review F1).
func TestUndoKeepsTheOperatorsEditsAndRestoresTheRest(t *testing.T) {
	for _, edit := range []struct {
		name     string
		from, to string
		want     func(orig, edited string) string
	}{
		{"fixed the key", `"defaultVariant": "on"},
    "adFailure"`, `"defaultVariant": "off"},
    "adFailure"`, func(orig, edited string) string { return edited }},
		{"edited another key", `"adFailure": {"state": "ENABLED"`, `"adFailure": {"state": "DISABLED"`,
			func(orig, edited string) string {
				return strings.Replace(orig, `"adFailure": {"state": "ENABLED"`, `"adFailure": {"state": "DISABLED"`, 1)
			}},
	} {
		t.Run(edit.name, func(t *testing.T) {
			s := world()
			e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
			c := action.Call{State: t.TempDir() + "/s.json", Args: payment}
			ctx := context.Background()
			if err := (patchConfigKey{}).Inject(ctx, e, c); err != nil {
				t.Fatal(err)
			}
			cur := data(s, "flagd-config", "demo.flagd.json")
			edited := strings.Replace(cur, edit.from, edit.to, 1)
			if edited == cur {
				t.Fatal("test edit did not apply")
			}
			s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"] = edited
			if err := (patchConfigKey{}).Undo(ctx, e, c); err != nil {
				t.Fatal(err)
			}
			if got, want := data(s, "flagd-config", "demo.flagd.json"), edit.want(flags, edited); got != want {
				t.Fatalf("after undo:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// The shipped example's case: the operator fixes one of two keys of the fault; the
// other is put back and the file is as the operator left it (here: the original).
func TestOperatorFixesOneOfTwoKeys(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	ctx := context.Background()
	one := action.Call{State: t.TempDir() + "/1.json", Args: action.Args{"object": "cm/flagd-config", "key": "demo.flagd.json", "path": "/flags/paymentFailure/variants/on", "value": 1.0}}
	two := action.Call{State: t.TempDir() + "/2.json", Args: payment}
	for _, c := range []action.Call{one, two} {
		if err := (patchConfigKey{}).Inject(ctx, e, c); err != nil {
			t.Fatal(err)
		}
	}
	s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"] = strings.Replace(data(s, "flagd-config", "demo.flagd.json"), `"defaultVariant": "on"},`, `"defaultVariant": "off"},`, 1)
	for _, c := range []action.Call{two, one} {
		if err := (patchConfigKey{}).Undo(ctx, e, c); err != nil {
			t.Fatal(err)
		}
	}
	if got := data(s, "flagd-config", "demo.flagd.json"); got != flags {
		t.Fatalf("the unfixed key was left behind:\n%s", got)
	}
}

// A repeated inject splices its key into the live text: it does not replay stale text
// over another edit's key (review F7).
func TestReinjectKeepsTheOtherEdit(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	ctx := context.Background()
	one := action.Call{State: t.TempDir() + "/1.json", Args: action.Args{"object": "cm/flagd-config", "key": "demo.flagd.json", "path": "/flags/paymentFailure/variants/on", "value": 1.0}}
	two := action.Call{State: t.TempDir() + "/2.json", Args: payment}
	for _, c := range []action.Call{one, two, one} {
		if err := (patchConfigKey{}).Inject(ctx, e, c); err != nil {
			t.Fatal(err)
		}
	}
	got := data(s, "flagd-config", "demo.flagd.json")
	if !strings.Contains(got, `"defaultVariant": "on"},`) || !strings.Contains(got, `"on": 1,`) {
		t.Fatalf("a re-inject dropped an edit:\n%s", got)
	}
	// and a re-inject after an operator fixed the key puts it back, keeping their other edit
	s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"] = strings.Replace(got, `"adFailure": {"state": "ENABLED"`, `"adFailure": {"state": "DISABLED"`, 1)
	if err := (patchConfigKey{}).Inject(ctx, e, two); err != nil {
		t.Fatal(err)
	}
	if got := data(s, "flagd-config", "demo.flagd.json"); !strings.Contains(got, "DISABLED") {
		t.Fatalf("an operator's edit was lost:\n%s", got)
	}
}

// A write that races an edit between its read and its patch is not lost: the patch carries
// a test on the text it read, the write is computed again from the new text.
func TestAConcurrentEditBetweenReadAndWriteIsKept(t *testing.T) {
	s := world()
	raced := false
	s.Handlers = append(s.Handlers, func(sim *conformance.Sim, stdin []byte, name string, args []string) ([]byte, error, bool) {
		if name == "kubectl" && !raced && strings.Contains(strings.Join(args, " "), " patch ") {
			raced = true
			d := sim.Objects["cm/flagd-config"]["data"].(map[string]any)
			d["demo.flagd.json"] = strings.Replace(d["demo.flagd.json"].(string), `"adFailure": {"state": "ENABLED"`, `"adFailure": {"state": "DISABLED"`, 1)
		}
		return nil, nil, false
	})
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	ctx := context.Background()
	c := action.Call{State: t.TempDir() + "/s.json", Args: payment}
	if err := (patchConfigKey{}).Inject(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	got := data(s, "flagd-config", "demo.flagd.json")
	if !raced || !strings.Contains(got, "DISABLED") || !strings.Contains(got, `"defaultVariant": "on"},`) {
		t.Fatalf("raced=%v:\n%s", raced, got)
	}
	// the one-shot Write (a reference fix) has the same guard
	raced = false
	s.Handlers = []conformance.Handler{func(sim *conformance.Sim, stdin []byte, name string, args []string) ([]byte, error, bool) {
		if name == "kubectl" && !raced && strings.Contains(strings.Join(args, " "), " patch ") {
			raced = true
			d := sim.Objects["cm/flagd-config"]["data"].(map[string]any)
			d["demo.flagd.json"] = d["demo.flagd.json"].(string) + "\n"
		}
		return nil, nil, false
	}}
	if err := Write(ctx, e, "cm/flagd-config", "demo.flagd.json", "/flags/adFailure/defaultVariant", "", "on"); err != nil {
		t.Fatal(err)
	}
	if got := data(s, "flagd-config", "demo.flagd.json"); !raced || !strings.HasSuffix(got, "\n\n") || !strings.Contains(got, `"adFailure": {"state": "DISABLED", "variants": {"on": true, "off": false}, "defaultVariant": "on"}`) {
		t.Fatalf("raced=%v:\n%s", raced, got)
	}
}

func TestActiveFalseOnceTheOperatorRestoredTheKey(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	c := action.Call{State: t.TempDir() + "/s.json", Args: payment}
	ctx := context.Background()
	if err := (patchConfigKey{}).Inject(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"] = flags
	if on, err := (patchConfigKey{}).Active(ctx, e, c); err != nil || on {
		t.Fatalf("Active = %v, %v after the operator restored the key", on, err)
	}
}

func TestReloadRestartRollsTheWorkloadAfterInjectAndAfterARestoringUndo(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	args := action.Args{"object": "cm/flagd-config", "key": "demo.flagd.json", "path": "/flags/adFailure/defaultVariant", "value": "on", "reload": "restart", "workload": "deploy/flagd"}
	c := action.Call{State: t.TempDir() + "/s.json", Args: args}
	ctx := context.Background()
	count := func() int {
		n := 0
		for _, call := range s.Calls {
			if strings.Contains(call, "rollout restart deploy/flagd") {
				n++
			}
		}
		return n
	}
	if err := (patchConfigKey{}).Inject(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatalf("restarts after inject = %d: %v", count(), s.Calls)
	}
	if err := (patchConfigKey{}).Undo(ctx, e, c); err != nil {
		t.Fatal(err)
	}
	if count() != 2 {
		t.Fatalf("restarts after undo = %d", count())
	}
	// reload none: no restart at all
	s2 := world()
	e2 := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s2.Runner)
	c2 := action.Call{State: t.TempDir() + "/s.json", Args: payment}
	_ = (patchConfigKey{}).Inject(ctx, e2, c2)
	_ = (patchConfigKey{}).Undo(ctx, e2, c2)
	for _, call := range s2.Calls {
		if strings.Contains(call, "rollout") {
			t.Fatalf("reload none rolled something out: %s", call)
		}
	}
}

func TestInjectErrorsNameTheProblem(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		args action.Args
		want string
	}{
		"missing key":     {action.Args{"object": "cm/flagd-config", "key": "nope.json", "path": "/a", "value": "x"}, "no data key"},
		"missing path":    {action.Args{"object": "cm/flagd-config", "key": "demo.flagd.json", "path": "/flags/nope/defaultVariant", "value": "x"}, "no key"},
		"missing object":  {action.Args{"object": "cm/nope", "key": "a.json", "path": "/a", "value": "x"}, "not found"},
		"unknown format":  {action.Args{"object": "cm/flagd-config", "key": "other", "path": "/a", "value": "x"}, "format"},
		"object not a cm": {action.Args{"object": "deploy/flagd", "key": "a.json", "path": "/a", "value": "x"}, "configmap"},
	} {
		t.Run(name, func(t *testing.T) {
			s := world()
			e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
			err := (patchConfigKey{}).Inject(ctx, e, action.Call{State: t.TempDir() + "/s.json", Args: (patchConfigKey{}).Spec().WithDefaults(c.args)})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"] != flags {
				t.Error("a failed inject changed the file")
			}
		})
	}
}

func TestCheckCall(t *testing.T) {
	a := patchConfigKey{}
	if err := a.CheckCall(action.Args{"object": "cm/x", "reload": "restart"}); err == nil || !strings.Contains(err.Error(), "workload") {
		t.Errorf("reload restart without a workload: %v", err)
	}
	if err := a.CheckCall(action.Args{"object": "deploy/x"}); err == nil {
		t.Error("an object that is not a ConfigMap")
	}
	if err := a.CheckCall(action.Args{"object": "configmap/x", "reload": "restart", "workload": "deploy/y"}); err != nil {
		t.Error(err)
	}
}

func TestFootprint(t *testing.T) {
	marks := patchConfigKey{}.Footprint(action.Args{"object": "cm/flagd-config", "key": "demo.flagd.json", "path": "/flags/a/defaultVariant", "reload": "restart", "workload": "deploy/flagd"})
	want := []action.Mark{
		{Kind: action.Changes, On: "cm/flagd-config"},
		{Kind: action.Field, On: "cm/flagd-config /data/demo.flagd.json"},
		{Kind: action.Rollout, On: "deploy/flagd"},
	}
	if len(marks) != len(want) {
		t.Fatalf("%v", marks)
	}
	for i := range want {
		if marks[i] != want[i] {
			t.Errorf("mark %d = %v, want %v", i, marks[i], want[i])
		}
	}
	if err := action.CheckMarks(marks); err != nil {
		t.Error(err)
	}
}

// Read and Write are the one-shot forms a reference fix and an evidence check use.
func TestReadAndWrite(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	ctx := context.Background()
	en, err := Read(ctx, e, "cm/flagd-config", "demo.flagd.json", "/flags/paymentFailure/defaultVariant", "")
	if err != nil || en.Value != "off" {
		t.Fatalf("%+v %v", en, err)
	}
	if err := Write(ctx, e, "cm/flagd-config", "demo.flagd.json", "/flags/paymentFailure/defaultVariant", "", "on"); err != nil {
		t.Fatal(err)
	}
	en, _ = Read(ctx, e, "cm/flagd-config", "demo.flagd.json", "/flags/paymentFailure/defaultVariant", "")
	if en.Value != "on" {
		t.Fatalf("%+v", en)
	}
	if _, err := configkey.Detect("demo.flagd.json", data(s, "flagd-config", "demo.flagd.json")); err != nil {
		t.Error(err)
	}
}

// Active reads the key itself: two edits of one file are both active at once, and
// an operator's edit of another key (or the other edit's key) does not end one.
// Undo, in reverse order, still gives back the exact original bytes.
func TestTwoEditsOfOneFileAreBothActive(t *testing.T) {
	s := world()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	ctx := context.Background()
	one := action.Call{State: t.TempDir() + "/1.json", Args: action.Args{"object": "cm/flagd-config", "key": "demo.flagd.json", "path": "/flags/paymentFailure/variants/on", "value": 1.0}}
	two := action.Call{State: t.TempDir() + "/2.json", Args: payment}
	for _, c := range []action.Call{one, two} {
		if err := (patchConfigKey{}).Inject(ctx, e, c); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []action.Call{one, two} {
		if on, err := (patchConfigKey{}).Active(ctx, e, c); err != nil || !on {
			t.Fatalf("edit %d: Active = %v, %v", i+1, on, err)
		}
	}
	// an operator touches an unrelated flag: both edits still hold
	cur := data(s, "flagd-config", "demo.flagd.json")
	s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"] = strings.Replace(cur, `"adFailure": {"state": "ENABLED"`, `"adFailure": {"state": "DISABLED"`, 1)
	for i, c := range []action.Call{one, two} {
		if on, _ := (patchConfigKey{}).Active(ctx, e, c); !on {
			t.Errorf("edit %d: an edit of another key ended it", i+1)
		}
	}
	// and one that fixes the key ends only that edit
	cur = data(s, "flagd-config", "demo.flagd.json")
	s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"] = strings.Replace(cur, `"defaultVariant": "on"},`, `"defaultVariant": "off"},`, 1)
	if on, _ := (patchConfigKey{}).Active(ctx, e, two); on {
		t.Error("the fixed key is still active")
	}
	if on, _ := (patchConfigKey{}).Active(ctx, e, one); !on {
		t.Error("the other edit ended too")
	}

	// a clean pair, undone in reverse, restores the exact bytes
	s2 := world()
	e2 := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s2.Runner)
	one.State, two.State = t.TempDir()+"/1.json", t.TempDir()+"/2.json"
	for _, c := range []action.Call{one, two} {
		if err := (patchConfigKey{}).Inject(ctx, e2, c); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []action.Call{two, one} {
		if err := (patchConfigKey{}).Undo(ctx, e2, c); err != nil {
			t.Fatal(err)
		}
	}
	if data(s2, "flagd-config", "demo.flagd.json") != flags {
		t.Fatal("the pair did not undo to the original bytes")
	}
}
