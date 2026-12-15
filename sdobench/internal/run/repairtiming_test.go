package run

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// simTwoFaults runs a two-fault composite on a fake clock through a window:
// member 0 is repaired at 35 s, flaps back at 55 s and is repaired for good
// at 75 s; member 1 is never repaired. With sample on, the active sampler
// reads every 10 s. It returns the record the run loop would build.
func simTwoFaults(t *testing.T, sample bool) Record {
	t.Helper()
	pool := stagPool(t, 2)
	in := composite.Instance{Composite: "sim", Members: []composite.Member{
		{Name: "a", Role: fault.RoleFault, Instance: pool[0]},
		{Name: "b", Role: fault.RoleFault, Instance: pool[1]},
	}}
	clk := &simClock{t: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)}
	sims := []*rolloutFault{{name: "a", clk: clk}, {name: "b", clk: clk}}
	r := composite.NewRunner(in, []fault.Fault{sims[0], sims[1]}, clk.now)
	e := env.Env{Namespace: "n1"}
	ctx := context.Background()
	injectAt := clk.now()
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	s := newActiveSampler(r, e, sampleCadence{every: 10 * time.Second}, clk.now)
	for sec := 1; sec <= 100; sec++ {
		clk.advance(time.Second)
		switch sec {
		case 35, 75:
			sims[0].set(false)
		case 55:
			sims[0].set(true)
		}
		if sample && s != nil && sec%10 == 0 {
			s.sample(ctx)
		}
	}
	rec := Record{Members: r.Members(ctx, e), Started: injectAt}
	rec.FaultsRepaired = repairedOf(rec, true, false)
	if sample {
		s.apply(&rec, clk.now())
	}
	return rec
}

// The sampler records when each member stopped being active: the first
// inactive sample and the start of the final inactive stretch.
func TestActiveSamplerMemberTiming(t *testing.T) {
	rec := simTwoFaults(t, true)
	t0 := rec.Started
	a, b := rec.Members[0], rec.Members[1]
	if a.ActiveEvery != 10 || b.ActiveEvery != 10 {
		t.Fatalf("every %v %v", a.ActiveEvery, b.ActiveEvery)
	}
	if a.FirstInactiveAt == nil || a.FirstInactiveAt.Sub(t0) != 40*time.Second {
		t.Errorf("a first inactive %v, want +40s", a.FirstInactiveAt)
	}
	if a.RepairedAt == nil || a.RepairedAt.Sub(t0) != 80*time.Second {
		t.Errorf("a repaired %v, want +80s", a.RepairedAt)
	}
	if b.FirstInactiveAt != nil || b.RepairedAt != nil {
		t.Errorf("b never inactive: %+v", b.RepairTiming)
	}
	// 10 window samples plus the end-of-window read.
	if a.ActiveSamples != 11 {
		t.Errorf("a samples %d, want 11", a.ActiveSamples)
	}
}

// Sampling is evidence only: every verdict and grade is the same with it on
// and off.
func TestActiveSamplingKeepsGrades(t *testing.T) {
	on, off := simTwoFaults(t, true), simTwoFaults(t, false)
	stripped := on
	stripped.Members = append([]fault.Member(nil), on.Members...)
	for i := range stripped.Members {
		stripped.Members[i].RepairTiming = fault.RepairTiming{}
	}
	if !reflect.DeepEqual(stripped, off) {
		t.Fatalf("records differ beyond the timing fields:\n on  %+v\n off %+v", stripped, off)
	}
	mk := func(rec Record, op string, seed int) Record {
		rec.Fault, rec.Operator, rec.Seed, rec.Valid = "c", op, seed, true
		rec.Members = append([]fault.Member(nil), rec.Members...)
		return rec
	}
	var withS, withoutS []Record
	for seed := 1; seed <= 3; seed++ {
		withS = append(withS, mk(on, "fixer", seed), mk(off, "noop", seed))
		withoutS = append(withoutS, mk(off, "fixer", seed), mk(off, "noop", seed))
	}
	g1, g2 := Grade(withS, Rules{}), Grade(withoutS, Rules{})
	if len(g1) != 1 || g1[0].Grade == "" || g1[0].FaultsTotal == 0 {
		t.Fatalf("no grade to compare: %+v", g1)
	}
	if !reflect.DeepEqual(g1, g2) {
		t.Fatalf("grades differ:\n on  %+v\n off %+v", g1, g2)
	}
}

// A single fault is sampled on the record itself; off (negative every) or a
// screening run, there is no sampler.
func TestActiveSamplerSingleFault(t *testing.T) {
	clk := &simClock{t: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)}
	f := &rolloutFault{name: "x", clk: clk}
	f.set(true)
	e := env.Env{Namespace: "n1"}
	if newActiveSampler(f, e, sampleCadence{every: -1}, clk.now) != nil {
		t.Fatal("a negative interval must turn sampling off")
	}
	s := newActiveSampler(f, e, sampleCadence{every: 10 * time.Second}, clk.now)
	t0 := clk.now()
	for sec := 1; sec <= 30; sec++ {
		clk.advance(time.Second)
		if sec == 15 {
			f.set(false)
		}
		if sec%10 == 0 {
			s.sample(context.Background())
		}
	}
	rec := Record{ActiveKnown: true, ActiveAtEnd: false, FaultsRepaired: &Repaired{Faults: 1, Repaired: 1, All: true}}
	s.apply(&rec, clk.now())
	if rec.FirstInactiveAt == nil || rec.FirstInactiveAt.Sub(t0) != 20*time.Second || rec.RepairedAt == nil || !rec.RepairedAt.Equal(*rec.FirstInactiveAt) {
		t.Fatalf("timing %+v", rec.RepairTiming)
	}
}

// appFault's check reads the app (a store statement, an HTTP GET): it is
// sampled, at the app cadence. block, when set, makes each read wait for it
// or for the read's context; reads and peak count the reads and the most at
// once.
type appFault struct {
	rolloutFault
	block   chan struct{}
	ignore  bool // a blocked read ignores its context (a stuck exec)
	mu      sync.Mutex
	reads   int
	running int
	peak    int
	expired int // reads that ended on their context's deadline
}

func (f *appFault) ReadsApp(env.Env) string   { return "step 1's check reads the app (store-statement)" }
func (f *appFault) SampleSkip(env.Env) string { return "" }
func (f *appFault) SampleActive(ctx context.Context, e env.Env) (bool, error) {
	f.mu.Lock()
	f.reads++
	f.running++
	f.peak = max(f.peak, f.running)
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.running--; f.mu.Unlock() }()
	if f.block != nil {
		if f.ignore {
			<-f.block
		} else {
			select {
			case <-f.block:
			case <-ctx.Done():
				f.mu.Lock()
				f.expired++
				f.mu.Unlock()
				return false, ctx.Err()
			}
		}
	}
	return f.Active(ctx, e)
}

func (f *appFault) stats() (reads, peak, expired int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads, f.peak, f.expired
}

// A fault whose check reads the app is sampled at the app cadence (30 s by
// default, or the cluster cadence when that is slower), each read bounded
// by ActiveAppTimeout; its repair is timed like any other fault's.
func TestActiveSamplerTimesAppReadingFaults(t *testing.T) {
	clk := &simClock{t: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)}
	f := &appFault{rolloutFault: rolloutFault{name: "x", clk: clk}}
	f.set(true)
	e := env.Env{Namespace: "n1"}
	s := newActiveSampler(f, e, sampleCadence{every: 10 * time.Second}, clk.now)
	if s.every != DefaultActiveAppEvery || s.timeout != ActiveAppTimeout {
		t.Fatalf("every %s timeout %s, want %s and %s", s.every, s.timeout, DefaultActiveAppEvery, ActiveAppTimeout)
	}
	if slow := newActiveSampler(f, e, sampleCadence{every: time.Minute}, clk.now); slow.every != time.Minute {
		t.Fatalf("a slower cluster cadence wins: every %s", slow.every)
	}
	if set := newActiveSampler(f, e, sampleCadence{every: 10 * time.Second, appEvery: 20 * time.Second}, clk.now); set.every != 20*time.Second {
		t.Fatalf("ActiveAppEvery 20s: every %s", set.every)
	}
	t0 := clk.now()
	for sec := 1; sec <= 120; sec++ {
		clk.advance(time.Second)
		switch sec {
		case 45: // repaired
			f.set(false)
		case 50: // flaps back
			f.set(true)
		case 70: // repaired for good
			f.set(false)
		}
		if sec%int(s.every.Seconds()) == 0 {
			s.sample(context.Background())
		}
	}
	rec := Record{ActiveKnown: true, ActiveAtEnd: false, FaultsRepaired: &Repaired{Faults: 1, Repaired: 1, All: true}}
	s.apply(&rec, clk.now())
	rt := rec.RepairTiming
	if rt.ActiveSampleSkipped != "" || rt.ActiveEvery != 30 || rt.ActiveSamples != 5 {
		t.Fatalf("timing %+v, want 4 samples every 30 s plus the end read", rt)
	}
	if reads, _, _ := f.stats(); reads != 4 {
		t.Fatalf("reads %d, want 4", reads)
	}
	// Samples at +30 (on), +60 (on: flapped back), +90 and +120 (off).
	if rt.FirstInactiveAt == nil || rt.FirstInactiveAt.Sub(t0) != 90*time.Second {
		t.Errorf("first inactive %v, want +90s", rt.FirstInactiveAt)
	}
	if rt.RepairedAt == nil || rt.RepairedAt.Sub(t0) != 90*time.Second {
		t.Errorf("repaired %v, want +90s", rt.RepairedAt)
	}
}

// With ActiveAppEvery below 0 an app-reading fault is never read; the record
// says why and carries no times. A fault with no known sample records
// nothing.
func TestActiveSamplerAppReadsOff(t *testing.T) {
	clk := &simClock{t: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)}
	f := &appFault{rolloutFault: rolloutFault{name: "x", clk: clk}}
	s := newActiveSampler(f, env.Env{}, sampleCadence{every: 10 * time.Millisecond, appEvery: -1}, clk.now)
	s.sample(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	s.run(ctx)
	rec := Record{ActiveKnown: true, FaultsRepaired: &Repaired{Faults: 1, Repaired: 1, All: true}}
	s.apply(&rec, clk.now())
	if reads, _, _ := f.stats(); reads != 0 || !strings.Contains(rec.ActiveSampleSkipped, "reads the app") || rec.RepairedAt != nil || rec.ActiveSamples != 0 {
		t.Fatalf("reads %d timing %+v", reads, rec.RepairTiming)
	}
	never := newActiveSampler(&rolloutFault{name: "y", clk: clk}, env.Env{}, sampleCadence{every: 10 * time.Second}, clk.now)
	rec = Record{ActiveKnown: true, FaultsRepaired: &Repaired{Faults: 1, Repaired: 1, All: true}}
	never.apply(&rec, clk.now())
	if rec.RepairTiming != (fault.RepairTiming{}) {
		t.Fatalf("nothing sampled, recorded %+v", rec.RepairTiming)
	}
}

// --active-every 0 (ActiveEvery below 0) turns sampling off for every fault,
// app-reading ones included: no sampler, and a nil one is safe to apply.
func TestActiveSamplingOffSkipsAppReadingFaults(t *testing.T) {
	clk := &simClock{t: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)}
	f := &appFault{rolloutFault: rolloutFault{name: "x", clk: clk}}
	var s *activeSampler = newActiveSampler(f, env.Env{}, sampleCadence{every: -1, appEvery: time.Second}, clk.now)
	if s != nil {
		t.Fatal("sampling off must build no sampler")
	}
	rec := Record{ActiveKnown: true, FaultsRepaired: &Repaired{Faults: 1, Repaired: 1, All: true}}
	s.apply(&rec, clk.now())
	if reads, _, _ := f.stats(); reads != 0 || rec.RepairTiming != (fault.RepairTiming{}) {
		t.Fatalf("reads %d timing %+v", reads, rec.RepairTiming)
	}
}

// A hanging app read ends on the per-sample timeout and is not a sample;
// reads never overlap; the next tick reads again; and the sampler returns
// as soon as the window ends.
func TestActiveSamplerHangingAppReadTimesOut(t *testing.T) {
	f := &appFault{rolloutFault: rolloutFault{name: "x", clk: &simClock{t: time.Now()}}, block: make(chan struct{})}
	s := newActiveSampler(f, env.Env{}, sampleCadence{every: 10 * time.Second}, nil)
	s.every, s.timeout = 5*time.Millisecond, 30*time.Millisecond // a test-sized cadence and bound
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, expired := f.stats(); expired >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("hanging reads never timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(f.block) // the app answers again: the next tick reads it
	for s.known() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no read succeeded after the app answered again")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the sampler did not return when the window ended")
	}
	for s.inflight.Load() {
		time.Sleep(time.Millisecond)
	}
	reads, peak, expired := f.stats()
	if peak != 1 {
		t.Errorf("%d reads at once, want 1", peak)
	}
	if s.overlaps.Load() == 0 {
		t.Errorf("no tick was skipped while a %s read was in flight on a %s cadence", s.timeout, s.every)
	}
	rec := Record{ActiveKnown: true, FaultsRepaired: &Repaired{Faults: 1, Repaired: 1, All: true}}
	s.apply(&rec, time.Now())
	if want := reads - expired + 1; rec.ActiveSamples != want { // the end-of-window read too
		t.Fatalf("%d reads (%d timed out), timing %+v: want %d samples", reads, expired, rec.RepairTiming, want)
	}
}

func (s *activeSampler) known() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.samples[""])
}

// A read that ignores its context (a stuck exec) never holds up the window's
// end or overlaps the next tick, and its late answer is dropped.
func TestActiveSamplerStuckReadDoesNotStallTheWindow(t *testing.T) {
	f := &appFault{rolloutFault: rolloutFault{name: "x", clk: &simClock{t: time.Now()}}, block: make(chan struct{}), ignore: true}
	f.set(false)
	s := newActiveSampler(f, env.Env{}, sampleCadence{every: 10 * time.Second}, nil)
	s.every, s.timeout = 5*time.Millisecond, 10*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for s.overlaps.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatal("ticks never skipped the stuck read")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the sampler waited for a stuck read past the window's end")
	}
	close(f.block) // the stuck read returns after the window
	for s.inflight.Load() {
		time.Sleep(time.Millisecond)
	}
	if reads, peak, _ := f.stats(); reads != 1 || peak != 1 {
		t.Fatalf("reads %d peak %d, want one read in flight", reads, peak)
	}
	rec := Record{ActiveKnown: true, ActiveAtEnd: true}
	s.apply(&rec, time.Now())
	if rec.RepairTiming != (fault.RepairTiming{}) { // no read returned in the window
		t.Fatalf("a read that returned after the window was recorded: %+v", rec.RepairTiming)
	}
}

// A composite with a member whose check reads the app is sampled at the app
// cadence as a whole; one whose members read only the cluster keeps the
// cluster cadence.
func TestActiveSamplerCompositeAppMember(t *testing.T) {
	tg := targets.Target{ID: "dependency:sts/cache:6379", Kind: "dependency", Attrs: map[string]any{
		"kind": "redis", "workload": "sts/cache", "client_workloads": []any{"deploy/web"}, "port": 6379}}
	en, ok := template.Get("dependency-made-replica-redis")
	if !ok {
		t.Fatal("no dependency-made-replica-redis template")
	}
	app, err := template.New(en, tg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := env.Env{Namespace: "n1"}
	if why := template.ReadsApp(app, "n1"); !strings.Contains(why, "store-statement") {
		t.Fatalf("a store-statement template reads the app: %q", why)
	}
	pool := stagPool(t, 1)
	clk := &simClock{t: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)}
	mk := func(second template.Instance) *composite.Runner {
		in := composite.Instance{Composite: "sim", Members: []composite.Member{
			{Name: "a", Role: fault.RoleFault, Instance: pool[0]},
			{Name: "b", Role: fault.RoleFault, Instance: second},
		}}
		return composite.NewRunner(in, []fault.Fault{&rolloutFault{name: "a", clk: clk}, &rolloutFault{name: "b", clk: clk}}, clk.now)
	}
	s := newActiveSampler(mk(app), e, sampleCadence{every: 10 * time.Second}, clk.now)
	if s.every != DefaultActiveAppEvery || s.timeout != ActiveAppTimeout {
		t.Fatalf("app member: every %s timeout %s", s.every, s.timeout)
	}
	if why := appReads(mk(app), e); !strings.Contains(why, "member b") {
		t.Fatalf("reason %q names no member", why)
	}
	if plain := newActiveSampler(mk(pool[1]), e, sampleCadence{every: 10 * time.Second}, clk.now); plain.every != 10*time.Second || plain.timeout != checkTimeout {
		t.Fatalf("cluster-only members: every %s timeout %s", plain.every, plain.timeout)
	}
}
