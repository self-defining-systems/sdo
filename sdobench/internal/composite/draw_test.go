package composite

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// widePool binds every generic template to the platform and delivery targets
// of n synthetic one-container workloads (w1..wn), decoys included.
func widePool(t *testing.T, n int) []template.Instance {
	t.Helper()
	var tgs []targets.Target
	for i := 1; i <= n; i++ {
		w := fmt.Sprintf("w%d", i)
		tgs = append(tgs,
			targets.Target{ID: "platform:deploy/" + w, Kind: "platform", Attrs: map[string]any{"holds_data": false, "pod_selector": "app=" + w,
				"nodes": map[string]any{"n1": 2}, "replicas": 2, "update_strategy": "RollingUpdate"}},
			targets.Target{ID: "delivery:deploy/" + w + "/" + w, Kind: "delivery", Attrs: map[string]any{"holds_data": false, "pod_selector": "app=" + w,
				"workload": "deploy/" + w, "container": w, "image": "x:1"}},
		)
	}
	var out []template.Instance
	for _, en := range template.All() {
		for _, tg := range tgs {
			if !en.Matches(tg) {
				continue
			}
			if in, err := template.New(en, tg, nil, nil); err == nil {
				out = append(out, in)
			}
		}
	}
	return out
}

func randomFaults(t *testing.T) *Entry {
	t.Helper()
	en, ok := Get("random-faults")
	if !ok {
		t.Fatal("no generic entry random-faults")
	}
	return en
}

func ids(ins []Instance) []string {
	out := make([]string, len(ins))
	for i, in := range ins {
		out[i] = in.ID()
	}
	return out
}

// Same pool and seed give the same draw; the takes nest (k1 within k2 ...
// within k5); the problem names the pool, the seed and K; every take is
// conflict-free with its members apart from each other.
func TestDrawDeterministicNestedConflictFree(t *testing.T) {
	p := widePool(t, 8)
	en := randomFaults(t)
	a, sk := Compose(en, p, 7)
	if len(sk) > 0 || len(a) != 5 {
		t.Fatalf("composed %d, skipped %v", len(a), sk)
	}
	b, _ := Compose(en, p, 7)
	if strings.Join(ids(a), "\n") != strings.Join(ids(b), "\n") {
		t.Fatalf("same seed and pool, different draws:\n%v\n%v", ids(a), ids(b))
	}
	label := PoolLabel(p)
	for k, in := range a {
		if want := fmt.Sprintf("%s/s7/k%d", label, k+1); in.Problem != want {
			t.Errorf("problem %q, want %q", in.Problem, want)
		}
		if len(in.Members) != k+1 {
			t.Fatalf("k%d has %d members", k+1, len(in.Members))
		}
		for i, m := range in.Members {
			if m.Instance.ID() != a[4].Members[i].Instance.ID() || m.Role != fault.RoleFault {
				t.Errorf("k%d member %d = %s, not the k5 draw's %s", k+1, i, m.Instance.ID(), a[4].Members[i].Instance.ID())
			}
		}
		if err := in.Check(checkNS); err != nil {
			t.Errorf("k%d: %v", k+1, err)
		}
	}
	if len(a[4].Members[4].ApartFrom) != 4 {
		t.Errorf("k5's last member apart from %v", a[4].Members[4].ApartFrom)
	}
	if len(a[1].Members[1].ApartFrom) != 1 {
		t.Errorf("k2's second member apart from %v (only earlier members of the take)", a[1].Members[1].ApartFrom)
	}
	// Some other seed draws something else.
	differs := false
	for s := int64(1); s <= 5 && !differs; s++ {
		c, _ := Compose(en, p, s)
		differs = len(c) == 5 && c[4].ID() != a[4].ID()
	}
	if !differs {
		t.Error("seeds 1..5 all give the seed-7 draw")
	}
	// Problem IDs name the app once NameProblems runs; IsID still holds.
	NameProblems(a, "demo")
	if !strings.HasPrefix(a[0].ID(), "random-faults/demo-"+label+"/s7/k1[") || !IsID(a[0].ID()) {
		t.Errorf("id %s", a[0].ID())
	}
	// count draws consecutive seeds.
	two := *en
	two.Args = map[string]any{"count": float64(2)}
	c, _ := Compose(&two, p, 7)
	if len(c) != 10 || c[4].ID() != b[4].ID() || !strings.Contains(c[9].Problem, "/s8/k5") {
		t.Errorf("count 2: %v", ids(c))
	}
}

// A pool with too few components for five members apart says why.
func TestDrawSkipsWhenNoConflictFreeSet(t *testing.T) {
	ins, sk := Compose(randomFaults(t), widePool(t, 2), 1)
	if len(ins) != 0 || len(sk) != 1 || !strings.Contains(sk[0].Reason, "no conflict-free draw of 5 members") {
		t.Fatalf("composed %v, skipped %+v", ids(ins), sk)
	}
}

// The "*" template: any fault template, never a decoy, without params.
func TestAnyFaultMember(t *testing.T) {
	en := &Entry{Name: "x-any", Description: "d", Composer: "draw", Members: []MemberSpec{
		{Name: "a", Template: AnyFault}, {Name: "b", Template: AnyFault, ApartFrom: []string{"a"}},
	}}
	if err := en.Validate(); err != nil {
		t.Fatal(err)
	}
	if en.Members[0].Role() != fault.RoleFault {
		t.Errorf("role %q", en.Members[0].Role())
	}
	cands, missing := Candidates(en, widePool(t, 3))
	if missing != "" {
		t.Fatal(missing)
	}
	for _, c := range cands[0] {
		if strings.HasPrefix(c.Template, "decoy-") {
			t.Errorf("decoy %s is a candidate", c.ID())
		}
	}
	en.Members[0].Params = map[string]float64{"x": 1}
	if err := en.Validate(); err == nil {
		t.Error("params with * accepted")
	}
}

// The window grows by PerExtraFault for each fault member after the first.
func TestInstanceWindow(t *testing.T) {
	base := 150 * time.Second
	in := Instance{Members: []Member{{Role: fault.RoleFault}, {Role: fault.RoleDecoy}}}
	if got := in.Window(base); got != base {
		t.Errorf("one fault and a decoy: %s", got)
	}
	in.Members = append(in.Members, Member{Role: fault.RoleFault}, Member{Role: fault.RoleFault})
	if got := in.Window(base); got != base+2*PerExtraFault {
		t.Errorf("three faults: %s", got)
	}
}

// pulseFake is a fake whose pulse the harness ended.
type pulseFake struct{ *fake }

func (pulseFake) PulseEndedAt(env.Env) time.Time { return time.Unix(1, 0) }

// Members' repaired verdict: a fault member off at the end is repaired, one
// still on is not, a decoy never is, and one whose pulse the harness ended
// is not.
func TestMembersRepaired(t *testing.T) {
	w := &world{on: map[string]bool{}}
	e := env.Env{Namespace: "n1"}
	ctx := context.Background()
	r := runnerOf(w,
		member{name: "fixed", role: fault.RoleFault, f: &fake{name: "fixed", persist: fault.PerArtifact, w: w}},
		member{name: "left", role: fault.RoleFault, f: &fake{name: "left", persist: fault.PerArtifact, w: w}},
		member{name: "pulse", role: fault.RoleFault, f: pulseFake{&fake{name: "pulse", persist: fault.PerArtifact, w: w}}},
		member{name: "decoy", role: fault.RoleDecoy, f: &fake{name: "decoy", persist: fault.PerArtifact, w: w}},
	)
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	w.on["fixed"], w.on["pulse"], w.on["decoy"] = false, false, false
	got := map[string]bool{}
	for _, m := range r.Members(ctx, e) {
		got[m.Name] = m.Repaired
	}
	if !got["fixed"] || got["left"] || got["pulse"] || got["decoy"] {
		t.Fatalf("repaired %v", got)
	}
}

func staggered(t *testing.T) *Entry {
	t.Helper()
	en, ok := Get("random-faults-staggered")
	if !ok {
		t.Fatal("no generic entry random-faults-staggered")
	}
	return en
}

func afterOf(t *testing.T, m Member) time.Duration {
	t.Helper()
	if m.After == "" {
		return 0
	}
	d, err := time.ParseDuration(m.After)
	if err != nil {
		t.Fatalf("member %s after %q", m.Name, m.After)
	}
	return d
}

// Staggered draws: same seed, same problems (faults and arrivals); takes nest
// with the same arrivals; member 1 starts at once and each later one 60-240 s
// after the previous; the window covers the last arrival plus the base window.
func TestDrawStaggeredDeterministicNested(t *testing.T) {
	p := widePool(t, 8)
	en := staggered(t)
	for seed := int64(1); seed <= 4; seed++ {
		a, sk := Compose(en, p, seed)
		if len(sk) > 0 || len(a) != 5 {
			t.Fatalf("seed %d: composed %d, skipped %v", seed, len(a), sk)
		}
		b, _ := Compose(en, p, seed)
		k5 := a[4]
		for k, in := range a {
			if in.ID() != b[k].ID() {
				t.Fatalf("seed %d k%d: %s then %s", seed, k+1, in.ID(), b[k].ID())
			}
			for i, m := range in.Members {
				if m.Instance.ID() != k5.Members[i].Instance.ID() || m.After != k5.Members[i].After || m.After != b[k].Members[i].After {
					t.Errorf("seed %d k%d member %d: %s after %q, k5 has %s after %q", seed, k+1, i, m.Instance.ID(), m.After, k5.Members[i].Instance.ID(), k5.Members[i].After)
				}
			}
			if err := in.Check(checkNS); err != nil {
				t.Errorf("seed %d k%d: %v", seed, k+1, err)
			}
		}
		if afterOf(t, k5.Members[0]) != 0 {
			t.Errorf("seed %d: member 1 after %q", seed, k5.Members[0].After)
		}
		for i := 1; i < 5; i++ {
			gap := afterOf(t, k5.Members[i]) - afterOf(t, k5.Members[i-1])
			if gap < 60*time.Second || gap > 240*time.Second {
				t.Errorf("seed %d: member %d arrives %s after member %d", seed, i+1, gap, i)
			}
		}
		base := 150 * time.Second
		for _, in := range a {
			last := afterOf(t, in.Members[len(in.Members)-1])
			if w := in.Window(base); w < last+base {
				t.Errorf("%s: window %s, last arrival %s", in.Problem, w, last)
			}
		}
	}
	// The plain entry keeps simultaneous arrivals and its draws.
	for _, in := range func() []Instance { x, _ := Compose(randomFaults(t), p, 3); return x }() {
		for _, m := range in.Members {
			if m.After != "" {
				t.Errorf("random-faults member %s after %q", m.Name, m.After)
			}
		}
	}
}

// decoy=1 adds one seeded decoy to every take: the same decoy across the
// takes, apart from every fault member, arriving before member 2; the faults
// and their arrivals are those of the draw without it; it never counts as a
// fault (window, repaired verdict).
func TestDrawDecoy(t *testing.T) {
	p := widePool(t, 8)
	plain := staggered(t)
	en, err := plain.WithArgs(map[string]float64{"decoy": 1})
	if err != nil {
		t.Fatal(err)
	}
	for seed := int64(1); seed <= 4; seed++ {
		without, _ := Compose(plain, p, seed)
		with, sk := Compose(en, p, seed)
		if len(sk) > 0 || len(with) != 5 {
			t.Fatalf("seed %d: composed %d, skipped %v", seed, len(with), sk)
		}
		again, _ := Compose(en, p, seed)
		var decoyID string
		for k, in := range with {
			if in.ID() != again[k].ID() {
				t.Fatalf("seed %d: not deterministic: %s vs %s", seed, in.ID(), again[k].ID())
			}
			if len(in.Members) != k+2 {
				t.Fatalf("seed %d k%d: %d members", seed, k+1, len(in.Members))
			}
			d := in.Members[k+1]
			if d.Name != DecoyMember || d.Role != fault.RoleDecoy || len(d.ApartFrom) != k+1 {
				t.Fatalf("seed %d k%d: last member %+v", seed, k+1, d)
			}
			if decoyID == "" {
				decoyID = d.Instance.ID()
			} else if d.Instance.ID() != decoyID {
				t.Errorf("seed %d k%d: decoy %s, k1 had %s", seed, k+1, d.Instance.ID(), decoyID)
			}
			if afterOf(t, d) >= afterOf(t, with[4].Members[1]) {
				t.Errorf("seed %d: decoy after %q, member 2 after %q", seed, d.After, with[4].Members[1].After)
			}
			for i, m := range in.Members[:k+1] {
				if m.Instance.ID() != without[k].Members[i].Instance.ID() || m.After != without[k].Members[i].After {
					t.Errorf("seed %d k%d: decoy changed member %d", seed, k+1, i)
				}
			}
			if in.Window(150*time.Second) != without[k].Window(150*time.Second) {
				t.Errorf("seed %d k%d: the decoy changed the window", seed, k+1)
			}
			if err := in.Check(checkNS); err != nil {
				t.Errorf("seed %d k%d: %v", seed, k+1, err)
			}
		}
	}
	// A pool without decoys says so.
	var faults []template.Instance
	for _, in := range p {
		if !strings.HasPrefix(in.Template, "decoy-") {
			faults = append(faults, in)
		}
	}
	if ins, sk := Compose(en, faults, 1); len(ins) != 0 || len(sk) != 1 || !strings.Contains(sk[0].Reason, "no decoy instance") {
		t.Errorf("no decoys: %v %+v", ids(ins), sk)
	}
	// A decoy member never counts toward the repaired verdict.
	w := &world{on: map[string]bool{}}
	e := env.Env{Namespace: "n1"}
	r := runnerOf(w,
		member{name: "f1", role: fault.RoleFault, f: &fake{name: "f1", persist: fault.PerArtifact, w: w}},
		member{name: DecoyMember, role: fault.RoleDecoy, f: &fake{name: DecoyMember, persist: fault.PerArtifact, w: w}},
	)
	if err := r.Inject(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	w.on["f1"], w.on[DecoyMember] = false, false
	for _, m := range r.Members(context.Background(), e) {
		if m.Name == DecoyMember && m.Repaired {
			t.Error("decoy counted as repaired")
		}
		if !m.Injected || m.ArrivedAfter != 0 {
			t.Errorf("%s injected %v, arrived after %v s", m.Name, m.Injected, m.ArrivedAfter)
		}
	}
}

// The window: base plus PerExtraFault per extra fault, and at least the last
// fault member's arrival plus base; a decoy's arrival does not count.
func TestInstanceWindowStaggered(t *testing.T) {
	base := 150 * time.Second
	in := Instance{Members: []Member{{Role: fault.RoleFault}, {Role: fault.RoleFault, After: "30s"}, {Role: fault.RoleDecoy, After: "900s"}}}
	if got := in.Window(base); got != base+PerExtraFault {
		t.Errorf("early second fault: %s", got)
	}
	in.Members[1].After = "400s"
	if got := in.Window(base); got != 400*time.Second+base {
		t.Errorf("late second fault: %s", got)
	}
}

// The arrival offset recorded per member.
func TestArrivedAfter(t *testing.T) {
	t0 := time.Unix(100, 0)
	if got := arrivedAfter(t0, t0.Add(125400*time.Millisecond), true); got != 125 {
		t.Errorf("arrived after %v", got)
	}
	if arrivedAfter(t0, time.Time{}, false) != 0 || arrivedAfter(time.Time{}, t0, true) != 0 {
		t.Error("not injected or no start: want 0")
	}
}

// mask=1 prefers later members whose journeys earlier ones already hurt: over
// a pack whose families claim journeys, more later members are masked than
// without it.
func TestDrawMaskPrefersOverlappingJourneys(t *testing.T) {
	dir, app := "../../examples/social-network", "social-network"
	if err := template.LoadPack(dir, app); err != nil {
		t.Fatal(err)
	}
	m, err := targets.LoadSnapshot(dir + "/targets.json")
	if err != nil {
		t.Fatal(err)
	}
	var p []template.Instance
	for _, en := range template.All() {
		if en.RoleOf() != fault.RoleFault || en.Impact == nil {
			continue
		}
		for _, tg := range m.Targets {
			if !en.Matches(tg) {
				continue
			}
			if in, err := template.New(en, tg, nil, nil); err == nil {
				p = append(p, in)
			}
		}
	}
	if len(p) < 10 {
		t.Fatalf("pool of %d", len(p))
	}
	on := staggered(t)
	off, err := on.WithArgs(map[string]float64{"mask": 0})
	if err != nil {
		t.Fatal(err)
	}
	overlaps := func(en *Entry) (n, total int) {
		for seed := int64(1); seed <= 8; seed++ {
			ins, _ := Compose(en, p, seed)
			if len(ins) == 0 {
				continue
			}
			k := ins[len(ins)-1]
			var chosen []template.Instance
			for _, mb := range k.Members {
				if len(chosen) > 0 {
					total++
					if maskTier(chosen, mb.Instance) == 0 {
						n++
					}
				}
				chosen = append(chosen, mb.Instance)
			}
		}
		return n, total
	}
	nOn, tOn := overlaps(on)
	nOff, _ := overlaps(off)
	t.Logf("masked later members: %d of %d with mask, %d without", nOn, tOn, nOff)
	if tOn == 0 || nOn <= nOff || nOn*2 < tOn {
		t.Errorf("mask on: %d of %d later members masked; mask off: %d", nOn, tOn, nOff)
	}
}
