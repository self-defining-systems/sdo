package run

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// simClock is a fake clock the simulated faults advance.
type simClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *simClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *simClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// rolloutFault is a member whose inject waits for a rollout of the given
// length on the fake clock; a deadline that leaves less time fails it, as a
// kubectl rollout status killed by its context does.
type rolloutFault struct {
	name    string
	rollout time.Duration
	clk     *simClock
	mu      sync.Mutex
	on      bool
}

func (f *rolloutFault) Name() string                   { return f.name }
func (f *rolloutFault) Family() fault.Family           { return fault.Environment }
func (f *rolloutFault) Describe() string               { return f.name }
func (f *rolloutFault) Persistence() fault.Persistence { return fault.PerArtifact }
func (f *rolloutFault) LegitimateRemovals() []string   { return nil }
func (f *rolloutFault) Inject(ctx context.Context, _ env.Env) error {
	if dl, ok := ctx.Deadline(); ok && dl.Sub(f.clk.now()) < f.rollout {
		f.clk.advance(max(0, dl.Sub(f.clk.now())))
		return fmt.Errorf("rollout status %s: %w", f.name, context.DeadlineExceeded)
	}
	f.clk.advance(f.rollout)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.on = true
	return nil
}
func (f *rolloutFault) set(on bool) { f.mu.Lock(); f.on = on; f.mu.Unlock() }
func (f *rolloutFault) Active(context.Context, env.Env) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.on, nil
}
func (f *rolloutFault) Undo(context.Context, env.Env) error { f.set(false); return nil }

// stagPool binds every generic template to n synthetic workloads.
func stagPool(t *testing.T, n int) []template.Instance {
	t.Helper()
	var out []template.Instance
	for i := 1; i <= n; i++ {
		w := fmt.Sprintf("w%d", i)
		for _, tg := range []targets.Target{
			{ID: "platform:deploy/" + w, Kind: "platform", Attrs: map[string]any{"holds_data": false, "pod_selector": "app=" + w,
				"nodes": map[string]any{"n1": 2}, "replicas": 2, "update_strategy": "RollingUpdate"}},
			{ID: "delivery:deploy/" + w + "/" + w, Kind: "delivery", Attrs: map[string]any{"holds_data": false, "pod_selector": "app=" + w,
				"workload": "deploy/" + w, "container": w, "image": "x:1"}},
		} {
			for _, en := range template.All() {
				if en.Matches(tg) {
					if in, err := template.New(en, tg, nil, nil); err == nil {
						out = append(out, in)
					}
				}
			}
		}
	}
	return out
}

// A k5 random-faults-staggered draw starts every member inside its window,
// with and without an operator that repairs each member as soon as it is in,
// although every member's inject rolls out for longer than a re-apply check
// may take; no window may end before the last member has started; and the
// window leaves a whole base window after the last arrival.
func TestStaggeredDrawStartsEveryMemberInItsWindow(t *testing.T) {
	en, ok := composite.Get("random-faults-staggered")
	if !ok {
		t.Fatal("no entry random-faults-staggered")
	}
	pool := stagPool(t, 8)
	const base = 150 * time.Second
	rollout := checkTimeout + 30*time.Second // longer than a check, shorter than an inject
	for _, seed := range []int64{1, 2} {
		takes, skipped := composite.Compose(en, pool, seed)
		if len(takes) != 5 {
			t.Fatalf("seed %d: %d takes, skipped %v", seed, len(takes), skipped)
		}
		k5 := takes[4]
		for _, mode := range []string{"noop", "operator"} {
			t.Run(fmt.Sprintf("s%d/%s", seed, mode), func(t *testing.T) {
				clk := &simClock{t: time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)}
				fs := make([]fault.Fault, len(k5.Members))
				sims := make([]*rolloutFault, len(k5.Members))
				for i, m := range k5.Members {
					sims[i] = &rolloutFault{name: m.Name, rollout: rollout, clk: clk}
					fs[i] = sims[i]
				}
				r := composite.NewRunner(k5, fs, clk.now)
				e := env.Env{Namespace: "n1"}
				window := r.Window(base)
				var last time.Duration
				for _, m := range k5.Members {
					if d, err := time.ParseDuration(m.After); err == nil {
						last = max(last, d)
					}
				}
				if window < last+base {
					t.Fatalf("window %s does not leave %s after the last arrival %s", window, base, last)
				}
				injectAt := clk.now()
				ictx, cancel := context.WithDeadline(context.Background(), clk.now().Add(injectTimeout))
				if err := r.Inject(ictx, e); err != nil {
					t.Fatal(err)
				}
				cancel()
				k := &keeper{f: r, e: e, log: func(string, ...any) {}, now: clk.now}
				end := injectAt.Add(window)
				var allInAt time.Time
				for {
					clk.advance(reapplyEvery)
					if !clk.now().Before(end) {
						break
					}
					k.tick(context.Background())
					if mode == "operator" {
						for _, s := range sims {
							s.set(false) // repaired as soon as it is in
						}
					}
					if allInAt.IsZero() && fault.AllStarted(r, e) {
						allInAt = clk.now()
					}
				}
				for _, m := range r.Members(context.Background(), e) {
					if !m.Injected || !m.InjectedAt.Before(end) {
						t.Errorf("%s: injected=%v at %s, window ends %s after inject", m.Name, m.Injected, m.InjectedAt.Sub(injectAt), window)
					}
				}
				if allInAt.IsZero() {
					t.Fatalf("not every member started; reapplies %+v", k.list)
				}
			})
		}
	}
}

// stagerFault is a fault whose parts have started once started is set.
type stagerFault struct {
	fakeFault
	mu      sync.Mutex
	started bool
}

func (f *stagerFault) Started(env.Env) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.started }

// fixedTraffic reports the same buckets every time.
type fixedTraffic struct{ b []checker.Bucket }

func (t fixedTraffic) Run(context.Context) error                   { return nil }
func (t fixedTraffic) Results() checker.Results                    { return checker.Results{Buckets: t.b} }
func (t fixedTraffic) Verify(context.Context) checker.VerifyResult { return checker.VerifyResult{} }

// A screening run that already saw users hurt does not end while a later
// part of the fault has not started, and ends once it has.
func TestScreenWaitsForEveryPartToStart(t *testing.T) {
	injectAt := time.Now().Add(-time.Minute)
	var b []checker.Bucket
	for i := 0; i < 50; i++ {
		b = append(b, checker.Bucket{Start: injectAt.Add(time.Duration(i) * time.Second), Failed: 5})
	}
	f := &stagerFault{fakeFault: fakeFault{persist: fault.PerArtifact}}
	cfg := Config{Screen: true, Window: 10 * time.Minute}
	op, _ := operator.Get("noop")
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	if why, _, _ := watchWindow(ctx, cfg, f, op, fixedTraffic{b}, injectAt, 1, nil); why != "" {
		t.Fatalf("screen ended (%s) before every part started", why)
	}
	f.mu.Lock()
	f.started = true
	f.mu.Unlock()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel2()
	if why, _, _ := watchWindow(ctx2, cfg, f, op, fixedTraffic{b}, injectAt, 1, nil); why != StopImpact {
		t.Fatalf("screen did not end on impact once every part started: %q", why)
	}
}
