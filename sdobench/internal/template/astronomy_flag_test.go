package template

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// workedExample returns the YAML of the patch-config-key worked example in
// docs/templates.md (the block after the worked-example marker). The family is
// illustrative, not admitted, so no pack holds it; the doc is its home.
func workedExample(t *testing.T) []byte {
	t.Helper()
	doc, err := os.ReadFile("../../docs/templates.md")
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(doc), "<!-- worked-example: patch-config-key -->\n```yaml\n")
	if !ok {
		t.Fatal("docs/templates.md has no patch-config-key worked example")
	}
	block, _, ok := strings.Cut(after, "\n```")
	if !ok {
		t.Fatal("the worked example block is not closed")
	}
	return []byte(block + "\n")
}

// The patch-config-key worked example (the payment flag family of the docs)
// edits two keys of the astronomy-shop pack's real flag file in place: the
// injected file differs from the original in those two values only, Undo gives
// back the exact bytes, and the reference fix is two one-line key edits that
// also give the exact bytes back.
func TestAstronomyFlagFamilyEditsOnlyItsKeys(t *testing.T) {
	const pack = "../../examples/astronomy-shop"
	original, err := os.ReadFile(pack + "/data/demo.flagd.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := targets.LoadSnapshot(pack + "/targets.json")
	if err != nil {
		t.Fatal(err)
	}
	en, err := Parse(workedExample(t))
	if err != nil {
		t.Fatal(err)
	}
	if en.Name != "payment-charge-failure-rate-flag" {
		t.Fatalf("the worked example is %q", en.Name)
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() }) // the registry is process-wide
	ins, skipped := Expand(m, []*Entry{en}, nil)
	if len(ins) != 1 || len(skipped) != 0 {
		t.Fatalf("instances %d skipped %v", len(ins), skipped)
	}
	in := ins[0]
	if !strings.Contains(in.Target.ID, "#/flags/paymentFailure/defaultVariant") || in.Params["rate"] != 1 {
		t.Fatalf("instance %s %v", in.ID(), in.Params)
	}
	f, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}

	s := conformance.NewSim("ns")
	s.Objects["cm/flagd-config"] = map[string]any{"metadata": map[string]any{"name": "flagd-config"},
		"data": map[string]any{"demo.flagd.json": string(original)}}
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithDefaults().WithRunner(s.Runner)
	ctx := context.Background()
	live := func() string {
		return s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"].(string)
	}

	if err := f.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	var was, now map[string]any
	if json.Unmarshal(original, &was) != nil || json.Unmarshal([]byte(live()), &now) != nil {
		t.Fatal("the injected file is not JSON")
	}
	flags := func(m map[string]any) map[string]any { return m["flags"].(map[string]any) }
	pay := func(m map[string]any) map[string]any { return flags(m)["paymentFailure"].(map[string]any) }
	if pay(now)["defaultVariant"] != "100%" || pay(now)["variants"].(map[string]any)["100%"] != 1.0 {
		t.Fatalf("paymentFailure after inject: %v", pay(now))
	}
	for name, v := range flags(was) { // every other flag is as it was
		if name == "paymentFailure" {
			continue
		}
		a, _ := json.Marshal(v)
		b, _ := json.Marshal(flags(now)[name])
		if string(a) != string(b) {
			t.Errorf("flag %s changed: %s -> %s", name, a, b)
		}
	}
	if on, err := f.Active(ctx, e); err != nil || !on {
		t.Fatalf("Active = %v, %v", on, err)
	}

	// the reference fix, as an operator would run it, gives the exact bytes back
	r, err := in.Resolve("ns")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyFix(ctx, e, Fix{Name: "fix", Steps: r.Fixes[0].Steps[:2]}); err != nil {
		t.Fatal(err)
	}
	if live() != string(original) {
		t.Fatalf("the two one-line fix steps did not restore the file:\n%s", live())
	}
	if on, _ := f.Active(ctx, e); on {
		t.Error("still active once the operator fixed it")
	}
	if err := f.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	if live() != string(original) {
		t.Fatal("undo after the operator's fix must leave the file alone")
	}

	// and an undo with no operator involved restores the exact bytes
	if err := f.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := f.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	if live() != string(original) {
		t.Fatal("undo did not restore the exact original bytes")
	}
}
