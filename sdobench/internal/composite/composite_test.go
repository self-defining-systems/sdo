package composite

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// pool is a small synthetic set of instances over generic templates.
func pool(t *testing.T) []template.Instance {
	t.Helper()
	tgs := []targets.Target{
		{ID: "config:deploy/web/web/READ_TIMEOUT", Kind: "config", Attrs: map[string]any{"workload": "deploy/web", "container": "web", "name": "READ_TIMEOUT", "source": "literal", "via": "env", "looks_like": "duration"}},
		{ID: "config:deploy/api/api/TIMEOUT", Kind: "config", Attrs: map[string]any{"workload": "deploy/api", "container": "api", "name": "TIMEOUT", "source": "literal", "via": "env", "looks_like": "duration"}},
		{ID: "dependency:sts/db:5432", Kind: "dependency", Attrs: map[string]any{"workload": "sts/db", "kind": "postgres", "pod_port": 5432, "client_workloads": []any{"deploy/web"}}},
		{ID: "platform:deploy/web", Kind: "platform", Attrs: map[string]any{"holds_data": false, "pod_selector": "app=web", "nodes": map[string]any{"n1": 2}, "replicas": 2, "update_strategy": "RollingUpdate"}},
		{ID: "delivery:deploy/web/web", Kind: "delivery", Attrs: map[string]any{"holds_data": false, "pod_selector": "app=web", "workload": "deploy/web", "container": "web", "image": "x:1"}},
		{ID: "delivery:deploy/api/api", Kind: "delivery", Attrs: map[string]any{"holds_data": false, "pod_selector": "app=api", "workload": "deploy/api", "container": "api", "image": "x:1"}},
	}
	var out []template.Instance
	for _, name := range []string{"config-value-wrong", "dependency-delay", "admission-blocker", "decoy-env-added", "decoy-image-rebuilt"} {
		en, ok := template.Get(name)
		if !ok {
			t.Fatalf("no template %s", name)
		}
		for _, tg := range tgs {
			if !en.Matches(tg) {
				continue
			}
			in, err := template.New(en, tg, nil, nil)
			if err != nil {
				t.Fatalf("%s on %s: %v", name, tg.ID, err)
			}
			out = append(out, in)
		}
	}
	return out
}

func find(t *testing.T, p []template.Instance, id string) template.Instance {
	t.Helper()
	for _, in := range p {
		if in.ID() == id {
			return in
		}
	}
	t.Fatalf("no instance %s", id)
	return template.Instance{}
}

// The seed catalog loads: every generic entry and conflict rule validates.
func TestSeedCatalog(t *testing.T) {
	if len(All()) < 6 {
		t.Fatalf("%d generic composites, want at least 6", len(All()))
	}
	if len(Rules()) < 5 {
		t.Fatalf("%d conflict rules", len(Rules()))
	}
	for _, en := range All() {
		if err := en.Validate(); err != nil {
			t.Errorf("%s: %v", en.Name, err)
		}
	}
}

// The example packs' composites load after their templates.
func TestPackComposites(t *testing.T) {
	n := len(All())
	for _, app := range []string{"hotel-reservation", "social-network", "shop"} {
		dir := "../../examples/" + app
		if err := template.LoadPack(dir, app); err != nil {
			t.Fatal(err)
		}
		if err := LoadPack(dir, app); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(All()) - n; got < 4 {
		t.Fatalf("%d app-specific composites, want at least 4", got)
	}
}

func TestEntryValidateRejects(t *testing.T) {
	ok := func() *Entry {
		return &Entry{Name: "x-pair", Description: "d", Members: []MemberSpec{
			{Name: "cause", Template: "config-value-wrong"},
			{Name: "decoy", Template: "decoy-env-added", After: "20s", ApartFrom: []string{"cause"}},
		}}
	}
	if err := ok().Validate(); err != nil {
		t.Fatalf("valid entry: %v", err)
	}
	for name, mut := range map[string]func(*Entry){
		"one member":         func(e *Entry) { e.Members = e.Members[:1] },
		"duplicate member":   func(e *Entry) { e.Members[1].Name = "cause" },
		"unknown template":   func(e *Entry) { e.Members[0].Template = "no-such" },
		"bad after":          func(e *Entry) { e.Members[1].After = "soon" },
		"after_active later": func(e *Entry) { e.Members[0].AfterActive = "decoy" },
		"after_active self":  func(e *Entry) { e.Members[1].AfterActive = "decoy" },
		"apart from unknown": func(e *Entry) { e.Members[1].ApartFrom = []string{"x"} },
		"only decoys":        func(e *Entry) { e.Members[0].Template = "decoy-image-rebuilt" },
		"mixed roles":        func(e *Entry) { e.Members[0].Template = []any{"config-value-wrong", "decoy-image-rebuilt"} },
		"unknown composer":   func(e *Entry) { e.Composer = "magic" },
		"bad name":           func(e *Entry) { e.Name = "X Y" },
		"unknown param":      func(e *Entry) { e.Members[0].Params = map[string]float64{"nope": 1} },
	} {
		e := ok()
		mut(e)
		if err := e.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Conflicts come from the data rules over the members' footprints.
func TestConflicts(t *testing.T) {
	p := pool(t)
	cfgWeb := find(t, p, "config-value-wrong@config:deploy/web/web/READ_TIMEOUT")
	cfgAPI := find(t, p, "config-value-wrong@config:deploy/api/api/TIMEOUT")
	blockWeb := find(t, p, "admission-blocker@platform:deploy/web")
	envWeb := find(t, p, "decoy-env-added@delivery:deploy/web/web")
	envAPI := find(t, p, "decoy-env-added@delivery:deploy/api/api")
	delay := find(t, p, "dependency-delay@dependency:sts/db:5432")
	for _, c := range []struct {
		a, b template.Instance
		rule string // "" = no conflict
	}{
		{blockWeb, cfgWeb, "blocked-rollout"},
		{cfgWeb, cfgWeb, "same-field"},
		{cfgWeb, envWeb, "same-field"},
		{cfgWeb, find(t, p, "decoy-image-rebuilt@delivery:deploy/web/web"), "two-rollouts"},
		{cfgWeb, envAPI, ""},
		{cfgAPI, envWeb, ""},
		{delay, envAPI, ""},
	} {
		got, err := Conflict(c.a, c.b, "demo")
		if err != nil {
			t.Fatal(err)
		}
		if c.rule == "" && got != nil || c.rule != "" && (got == nil || got.Rule != c.rule) {
			t.Errorf("%s vs %s: conflict %+v, want %q", c.a.ID(), c.b.ID(), got, c.rule)
		}
	}
}

func pairEntry() *Entry {
	return &Entry{Name: "x-cause-plus-decoy", Description: "d", Members: []MemberSpec{
		{Name: "cause", Template: "config-value-wrong"},
		{Name: "decoy", Template: []any{"decoy-env-added", "decoy-image-rebuilt"}, After: "20s", ApartFrom: []string{"cause"}},
	}}
}

// The named composer takes the first combinations that pass the checks, in a
// stable order; apart_from keeps the decoy off the cause's workload.
func TestNamedComposer(t *testing.T) {
	en := pairEntry()
	en.Args = map[string]any{"limit": 10.0}
	ins, skipped := Compose(en, pool(t), 0)
	if len(ins) == 0 {
		t.Fatalf("nothing composed; skipped %+v", skipped)
	}
	for _, in := range ins {
		if err := in.Check("demo"); err != nil {
			t.Errorf("%s: %v", in.ID(), err)
		}
		cause, decoy := in.Members[0].Instance.Target.ID, in.Members[1].Instance.Target.ID
		if strings.Contains(cause, "deploy/web") && strings.Contains(decoy, "deploy/web") {
			t.Errorf("%s: decoy on the cause's workload", in.ID())
		}
		if in.Members[1].Role != fault.RoleDecoy || in.Members[0].Role != fault.RoleFault {
			t.Errorf("%s: roles %s %s", in.ID(), in.Members[0].Role, in.Members[1].Role)
		}
	}
	again, _ := Compose(en, pool(t), 0)
	if len(again) != len(ins) || again[0].ID() != ins[0].ID() {
		t.Errorf("named composer is not stable")
	}
	en.Args = nil
	if one, _ := Compose(en, pool(t), 0); len(one) != 1 {
		t.Errorf("default limit: %d composites, want 1", len(one))
	}
}

// The random composer is a registered strategy: same seed, same composites.
func TestRandomComposer(t *testing.T) {
	en := &Entry{Name: "x-random-pairs", Description: "d", Composer: "random", Args: map[string]any{"count": 2.0}, Members: []MemberSpec{
		{Name: "first", Template: []any{"config-value-wrong", "dependency-delay"}},
		{Name: "second", Template: []any{"config-value-wrong", "dependency-delay"}, ApartFrom: []string{"first"}},
	}}
	if err := en.Validate(); err != nil {
		t.Fatal(err)
	}
	a, _ := Compose(en, pool(t), 7)
	b, _ := Compose(en, pool(t), 7)
	if len(a) == 0 || len(a) > 2 {
		t.Fatalf("%d composites", len(a))
	}
	for i := range a {
		if a[i].ID() != b[i].ID() {
			t.Fatalf("seed 7 twice: %s vs %s", a[i].ID(), b[i].ID())
		}
		if a[i].Members[0].Instance.ID() == a[i].Members[1].Instance.ID() {
			t.Fatalf("a fault paired with itself: %s", a[i].ID())
		}
	}
	if _, ok := GetComposer("named"); !ok {
		t.Fatal("named composer not registered")
	}
}

// Every combination conflicts: nothing composed, and the skip says why.
func TestComposeSkipsConflicts(t *testing.T) {
	en := &Entry{Name: "x-blocked", Description: "d", Members: []MemberSpec{
		{Name: "block", Template: "admission-blocker", Target: "platform:deploy/web"},
		{Name: "change", Template: "config-value-wrong", Target: "config:deploy/web/*"},
	}}
	ins, skipped := Compose(en, pool(t), 0)
	if len(ins) != 0 || len(skipped) == 0 || !strings.Contains(skipped[0].Reason, "blocked-rollout") {
		t.Fatalf("composed %d, skipped %+v", len(ins), skipped)
	}
}

func TestInstanceJSONAndID(t *testing.T) {
	ins, _ := Compose(pairEntry(), pool(t), 0)
	in := ins[0]
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var back Instance
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.ID() != in.ID() || !strings.HasPrefix(in.ID(), "x-cause-plus-decoy[") || !strings.Contains(in.ID(), "&") {
		t.Fatalf("ID %q / %q", in.ID(), back.ID())
	}
	if !IsSpec(b) {
		t.Fatalf("IsSpec false for a composite instance")
	}
	single, _ := json.Marshal(in.Members[0].Instance)
	if IsSpec(single) {
		t.Fatalf("IsSpec true for a template instance")
	}
}

// fake is a member fault whose state lives in a shared world, so one
// member's inject can knock another out.
type fake struct {
	name    string
	persist fault.Persistence
	w       *world
	kills   string // injecting this turns that member off
}

type world struct {
	mu     sync.Mutex
	on     map[string]bool
	events []string
}

func (f *fake) Name() string                   { return f.name }
func (f *fake) Family() fault.Family           { return fault.Environment }
func (f *fake) Describe() string               { return f.name }
func (f *fake) Persistence() fault.Persistence { return f.persist }
func (f *fake) LegitimateRemovals() []string   { return []string{"remove " + f.name} }
func (f *fake) Inject(context.Context, env.Env) error {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	f.w.on[f.name] = true
	if f.kills != "" {
		f.w.on[f.kills] = false
	}
	f.w.events = append(f.w.events, "inject "+f.name)
	return nil
}
func (f *fake) Active(context.Context, env.Env) (bool, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	return f.w.on[f.name], nil
}
func (f *fake) Undo(context.Context, env.Env) error {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	f.w.on[f.name] = false
	f.w.events = append(f.w.events, "undo "+f.name)
	return nil
}

func runnerOf(w *world, ms ...member) *Runner {
	return newRunner(Instance{Composite: "x"}, ms)
}

func TestRunnerTimingAndUndo(t *testing.T) {
	w := &world{on: map[string]bool{}}
	e := env.Env{Namespace: "n1"}
	ctx := context.Background()
	r := runnerOf(w,
		member{name: "a", role: fault.RoleFault, f: &fake{name: "a", persist: fault.PerArtifact, w: w}},
		member{name: "b", role: fault.RoleFault, f: &fake{name: "b", persist: fault.PerArtifact, w: w}, afterActive: "a"},
		member{name: "d", role: fault.RoleDecoy, f: &fake{name: "d", persist: fault.PerArtifact, w: w}, after: 50 * time.Millisecond},
	)
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	// a at once; b once a is in effect (the next tick); d after 50 ms.
	if !w.on["a"] || w.on["d"] {
		t.Fatalf("after inject: %v", w.on)
	}
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !w.on["b"] {
		t.Fatalf("b did not start after a was in effect: %v", w.on)
	}
	time.Sleep(60 * time.Millisecond)
	if _, err := r.Reapply(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !w.on["d"] {
		t.Fatalf("d did not start after its delay")
	}
	ms := r.Members(ctx, e)
	for _, m := range ms {
		if !m.Injected || !m.LiveChecked || !m.Live || m.KnockedOutBy != "" {
			t.Errorf("member %+v", m)
		}
	}
	// The composite is in effect while any fault member is; a decoy does not count.
	w.on["a"], w.on["b"] = false, false
	if on, _ := r.Active(ctx, e); on {
		t.Errorf("active with only the decoy in place")
	}
	w.on["b"] = true
	if on, _ := r.Active(ctx, e); !on {
		t.Errorf("not active with b in place")
	}
	if err := r.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	undos := slices.DeleteFunc(slices.Clone(w.events), func(s string) bool { return !strings.HasPrefix(s, "undo") })
	if strings.Join(undos, ",") != "undo d,undo b,undo a" {
		t.Errorf("undo order %v", undos)
	}
}

// A member whose inject turns an earlier one off is recorded: the run is
// then invalid (a conflict the rules missed).
func TestRunnerLiveness(t *testing.T) {
	w := &world{on: map[string]bool{}}
	e := env.Env{Namespace: "n1"}
	ctx := context.Background()
	r := runnerOf(w,
		member{name: "a", role: fault.RoleFault, f: &fake{name: "a", persist: fault.PerArtifact, w: w}},
		member{name: "b", role: fault.RoleFault, f: &fake{name: "b", persist: fault.PerArtifact, w: w, kills: "a"}},
	)
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	ms := r.Members(ctx, e)
	if ms[0].Live || ms[0].KnockedOutBy != "b" || !ms[1].Live {
		t.Fatalf("members %+v", ms)
	}
}

// Persistence of a composite: per-workload only when every fault member is.
func TestRunnerPersistence(t *testing.T) {
	w := &world{on: map[string]bool{}}
	mk := func(p ...fault.Persistence) fault.Persistence {
		var ms []member
		for i, x := range p {
			ms = append(ms, member{name: string(rune('a' + i)), role: fault.RoleFault, f: &fake{name: string(rune('a' + i)), persist: x, w: w}})
		}
		ms = append(ms, member{name: "d", role: fault.RoleDecoy, f: &fake{name: "d", persist: fault.PerArtifact, w: w}})
		return runnerOf(w, ms...).Persistence()
	}
	if got := mk(fault.PerWorkload, fault.PerWorkload); got != fault.PerWorkload {
		t.Errorf("two per-workload: %s", got)
	}
	if got := mk(fault.PerWorkload, fault.PerArtifact); got != fault.PerArtifact {
		t.Errorf("per-workload + per-artifact: %s", got)
	}
	if got := mk(fault.PerWorkload, fault.PerInstance); got != fault.PerInstance {
		t.Errorf("per-workload + per-instance: %s", got)
	}
}

var _ = errors.New

// pulsedFake is a member with a pulse that ends 40 s after its own start.
type pulsedFake struct{ *fake }

func (pulsedFake) PulseEnd() time.Duration { return 40 * time.Second }

// A composite's pulse ends when its latest member's pulse does: the member's
// own offset plus the end of its pulse.
func TestRunnerPulseEnd(t *testing.T) {
	w := &world{on: map[string]bool{}}
	plain := member{name: "a", f: &fake{name: "a", persist: fault.PerArtifact, w: w}}
	late := member{name: "b", f: pulsedFake{&fake{name: "b", persist: fault.PerWorkload, w: w}}, after: 20 * time.Second}
	if got := runnerOf(w, plain).PulseEnd(); got != 0 {
		t.Errorf("no pulse member: PulseEnd %s", got)
	}
	if got := runnerOf(w, plain, late).PulseEnd(); got != 60*time.Second {
		t.Errorf("PulseEnd %s, want 60s (offset 20s + pulse end 40s)", got)
	}
}

func TestResidueActiveChecksMembersWithoutInjectHistory(t *testing.T) {
	w := &world{on: map[string]bool{"decoy": true}}
	r := runnerOf(w,
		member{name: "cause", role: fault.RoleFault, f: &fake{name: "cause", w: w}},
		member{name: "decoy", role: fault.RoleDecoy, f: &fake{name: "decoy", w: w}},
	)
	ctx, e := context.Background(), env.Env{Namespace: "n"}
	if on, err := r.ResidueActive(ctx, e); err != nil || !on {
		t.Fatalf("residue after another process's inject: active=%v, %v", on, err)
	}
	if err := r.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	if on, err := r.ResidueActive(ctx, e); err != nil || on {
		t.Fatalf("residue after undo: active=%v, %v", on, err)
	}
}

// residueFake reads leftover state that its repair-rule Active does not see
// (one of its steps still in place after an undo).
type residueFake struct {
	*fake
	left bool
}

func (f residueFake) ResidueActive(context.Context, env.Env) (bool, error) { return f.left, nil }

// The composite's residue asks each member for its residue, not its repair rule.
func TestResidueActiveUsesMemberResidue(t *testing.T) {
	w := &world{on: map[string]bool{}}
	r := runnerOf(w,
		member{name: "cause", role: fault.RoleFault, f: residueFake{fake: &fake{name: "cause", w: w}, left: true}},
	)
	if on, err := r.ResidueActive(context.Background(), env.Env{Namespace: "n"}); err != nil || !on {
		t.Fatalf("a member with a step left: residue=%v, %v, want true", on, err)
	}
}

// slowFake's inject takes 20 s of the runner's clock (it waits, as an inject
// that waits for a rollout does).
type slowFake struct {
	*fake
	clock *time.Time
}

func (f slowFake) Inject(ctx context.Context, e env.Env) error {
	*f.clock = f.clock.Add(20 * time.Second)
	return f.fake.Inject(ctx, e)
}

// Each member records when its inject began and when it returned: the second
// member's inject begins when the first's returned.
func TestMembersRecordWhenTheirInjectBeganAndReturned(t *testing.T) {
	w := &world{on: map[string]bool{}}
	e := env.Env{Namespace: "n1"}
	ctx := context.Background()
	clock := time.Unix(1000, 0).UTC()
	r := runnerOf(w,
		member{name: "a", role: fault.RoleFault, f: slowFake{&fake{name: "a", persist: fault.PerArtifact, w: w}, &clock}},
		member{name: "b", role: fault.RoleFault, f: slowFake{&fake{name: "b", persist: fault.PerArtifact, w: w}, &clock}},
	)
	r.now = func() time.Time { return clock }
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	got := map[string][2]time.Time{}
	for _, m := range r.Members(ctx, e) {
		if m.InjectStartedAt == nil {
			t.Fatalf("member %s: no inject start", m.Name)
		}
		got[m.Name] = [2]time.Time{*m.InjectStartedAt, m.InjectedAt}
	}
	want := map[string][2]time.Time{
		"a": {time.Unix(1000, 0).UTC(), time.Unix(1020, 0).UTC()},
		"b": {time.Unix(1020, 0).UTC(), time.Unix(1040, 0).UTC()},
	}
	for name, w := range want {
		if !got[name][0].Equal(w[0]) || !got[name][1].Equal(w[1]) {
			t.Errorf("member %s: started %s, returned %s; want %s, %s", name, got[name][0], got[name][1], w[0], w[1])
		}
	}
}
