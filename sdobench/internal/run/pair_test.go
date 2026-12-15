package run

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// pairedOne is a fake run: it waits at the rendezvous like One and records
// when it "injected" and on which cluster.
type pairedOne struct {
	mu      sync.Mutex
	injects map[string]time.Time // job kind+op -> inject time
	cluster map[string]string
	api     func(cfg Config) float64
}

func (p *pairedOne) run(ctx context.Context, cfg Config) Record {
	rec := Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Valid: true, Started: time.Now()}
	if cfg.Rendezvous != nil {
		if cfg.Control {
			time.Sleep(30 * time.Millisecond) // the control's lane is slower to set up
		}
		if cfg.Rendezvous.Arrive(ctx) {
			rec.PairID = cfg.PairID
		} else if cfg.Control {
			rec.Valid, rec.InvalidReason = false, InvalidUnpaired
		}
	}
	if cfg.Control {
		rec.Kind = KindControl
	}
	p.mu.Lock()
	k := rec.Kind + "/" + cfg.Operator
	p.injects[k] = time.Now()
	p.cluster[k] = cfg.Env.WithDefaults().KindCluster
	p.mu.Unlock()
	if p.api != nil {
		rec.Interference = loaded(cfg.Fault, cfg.Operator, cfg.Seed, 0, p.api(cfg)).Interference
		rec.Lane = "h1/x"
	}
	return rec
}

func rebuildNop(j WorkerJob) (fault.Fault, error) { return nopFault{j.Fault}, nil }

// An operator run gets a noop control on a lane of another cluster; both
// inject at the same moment and share a pair ID. Noop jobs are not paired.
func TestPairedOperatorRunHasAConcurrentControl(t *testing.T) {
	p := &pairedOne{injects: map[string]time.Time{}, cluster: map[string]string{}}
	var out bytes.Buffer
	s := Suite{Lanes: lanesOn("a", "b"), Paired: true, Base: Config{Rebuild: rebuildNop}, Out: &out, one: p.run}
	recs := s.Run(context.Background(), Jobs([][2]string{{"f@x", "rollback"}, {"f@x", "noop"}}, 1))
	var op, ctrl, noop int
	var opPair, ctrlPair string
	for _, r := range recs {
		switch {
		case r.Kind == KindControl:
			ctrl++
			ctrlPair = r.PairID
		case r.Operator == "noop":
			noop++
			if r.PairID != "" {
				t.Fatal("a baseline noop run was paired")
			}
		default:
			op++
			opPair = r.PairID
		}
	}
	if op != 1 || ctrl != 1 || noop != 1 || opPair == "" || opPair != ctrlPair {
		t.Fatalf("op=%d ctrl=%d noop=%d pair %q / %q: %+v", op, ctrl, noop, opPair, ctrlPair, recs)
	}
	d := p.injects["/rollback"].Sub(p.injects["control/noop"])
	if d < -10*time.Millisecond || d > 10*time.Millisecond {
		t.Fatalf("injects %s apart", d)
	}
	if p.cluster["/rollback"] == p.cluster["control/noop"] {
		t.Fatal("the control ran on the operator run's cluster")
	}
}

// With lanes on one cluster only (or a job sharing a host resource) the
// operator run goes unpaired.
func TestNoPairingWithoutAnotherCluster(t *testing.T) {
	p := &pairedOne{injects: map[string]time.Time{}, cluster: map[string]string{}}
	s := Suite{Lanes: lanesOn("a", "a"), Paired: true, Base: Config{Rebuild: rebuildNop}, one: p.run}
	recs := s.Run(context.Background(), Jobs([][2]string{{"f@x", "rollback"}}, 1))
	if len(recs) != 1 || recs[0].PairID != "" {
		t.Fatalf("records %+v", recs)
	}
	jobs := Jobs([][2]string{{"g@x", "rollback"}}, 1)
	jobs[0].Shared = []string{"host-cpu"}
	s.Lanes = lanesOn("a", "b")
	if recs := s.Run(context.Background(), jobs); len(recs) != 1 || recs[0].PairID != "" {
		t.Fatalf("a host-cpu fault was paired: %+v", recs)
	}
}

// A run the host interfered with is run again (bounded), the thrown-away
// attempt goes to Retried; the last attempt is kept and marked.
func TestInterferedRunIsRunAgainBounded(t *testing.T) {
	calls := 0
	p := &pairedOne{injects: map[string]time.Time{}, cluster: map[string]string{}, api: func(cfg Config) float64 {
		if cfg.Operator == "rollback" {
			calls++
			if calls == 1 {
				return 900
			}
		}
		return 100
	}}
	var retried bytes.Buffer
	base := baselineSet()
	for i := range base {
		base[i].Lane = "h1/x"
	}
	s := Suite{Lanes: lanesOn("a"), InterferenceReruns: 1, Retried: &retried, Done: base, one: p.run}
	recs := s.Run(context.Background(), Jobs([][2]string{{"a", "rollback"}}, 1))
	var got *Record
	for i := range recs {
		if recs[i].Operator == "rollback" {
			got = &recs[i]
		}
	}
	if calls != 2 || got == nil || got.InterferenceReruns != 1 || retried.Len() == 0 {
		t.Fatalf("calls=%d rec=%+v retried=%d", calls, got, retried.Len())
	}
	// Always interfered: one rerun, then kept and marked.
	calls = 0
	p.api = func(cfg Config) float64 {
		if cfg.Operator == "rollback" {
			calls++
			return 900
		}
		return 100
	}
	recs = s.Run(context.Background(), Jobs([][2]string{{"a", "rollback"}}, 1))
	for _, r := range recs {
		if r.Operator == "rollback" && (r.Interference == nil || !r.Interference.Interfered || calls != 2) {
			t.Fatalf("calls=%d rec=%+v", calls, r)
		}
	}
}
