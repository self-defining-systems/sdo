package run

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// A run that fails for its lane's reasons (setup, a lost worker) is run again;
// a lane that keeps failing is taken out of the pool while others remain.
func TestSuiteRetriesLaneFailuresAndRetiresABadLane(t *testing.T) {
	var mu sync.Mutex
	perLane := map[string]int{}
	s := Suite{Parallel: 2, one: func(_ context.Context, cfg Config) Record {
		mu.Lock()
		perLane[cfg.Env.Namespace]++
		mu.Unlock()
		rec := Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Namespace: cfg.Env.Namespace, Valid: true}
		if cfg.Env.Namespace == "shop1" { // a broken lane
			rec.Valid, rec.InvalidReason, rec.Error = false, InvalidSetup, "reset: up.sh failed"
		}
		return rec
	}}
	var out, retried bytes.Buffer
	s.Out, s.Retried = &out, &retried
	jobs := Jobs([][2]string{{"a", "noop"}, {"b", "noop"}, {"c", "noop"}, {"d", "noop"}, {"e", "noop"}}, 1)
	recs := s.Run(context.Background(), jobs)
	if len(recs) != len(jobs) {
		t.Fatalf("got %d records for %d jobs", len(recs), len(jobs))
	}
	for _, r := range recs {
		if !r.Valid {
			t.Fatalf("a job that failed on the bad lane was not run again elsewhere: %+v", r)
		}
	}
	if perLane["shop1"] > laneFailLimit {
		t.Fatalf("bad lane took %d jobs; it should leave the pool after %d failures", perLane["shop1"], laneFailLimit)
	}
	if strings.Count(retried.String(), "\n") != perLane["shop1"] {
		t.Fatalf("retried.jsonl has %d lines, the bad lane failed %d times", strings.Count(retried.String(), "\n"), perLane["shop1"])
	}
}

// A job whose runs keep failing for setup reasons on every lane is recorded
// invalid after maxAttempts, not retried forever.
func TestSuiteGivesUpAfterMaxAttempts(t *testing.T) {
	n := 0
	s := Suite{Parallel: 1, one: func(_ context.Context, cfg Config) Record {
		n++
		return Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, InvalidReason: InvalidSetup, Error: "no healthy baseline"}
	}}
	recs := s.Run(context.Background(), Jobs([][2]string{{"a", "noop"}}, 1))
	if len(recs) != 1 || recs[0].Valid || n != maxAttempts {
		t.Fatalf("records %+v after %d attempts", recs, n)
	}
}

// undoCounter records undos.
type undoCounter struct {
	nopFault
	undos *int
}

func (u undoCounter) Undo(context.Context, env.Env) error { *u.undos++; return nil }

// A run killed with its fault in place left a marker; the next run on the
// lane undoes that fault and asks for a redeploy.
func TestRecoverLaneUndoesTheFaultOfARunThatDied(t *testing.T) {
	e := env.Env{Namespace: "lane1", StateDir: t.TempDir()}
	undos := 0
	var rebuilt WorkerJob
	cfg := Config{Fault: "f@x", Operator: "noop", Seed: 2, Env: e, NoNodeAudit: true,
		Rebuild: func(j WorkerJob) (fault.Fault, error) { rebuilt = j; return undoCounter{nopFault{"f@x"}, &undos}, nil }}
	if err := markInflight(cfg, nil); err != nil {
		t.Fatal(err)
	}
	why, _ := recoverLane(context.Background(), cfg, func(string, ...any) {})
	if undos != 1 || rebuilt.Fault != "f@x" || rebuilt.Seed != 2 {
		t.Fatalf("undos=%d rebuilt=%+v", undos, rebuilt)
	}
	if !strings.Contains(why, "f@x") {
		t.Fatalf("no reset reason: %q", why)
	}
	if why, _ := recoverLane(context.Background(), cfg, func(string, ...any) {}); why != "" || undos != 1 {
		t.Fatalf("marker not cleared: why=%q undos=%d", why, undos)
	}
}

// Two suites on one host (one per app) never run jobs that share a resource
// on one cluster at the same time either.
func TestSuitesOnOneHostShareResourceLocks(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	inUse, overlap := 0, false
	one := func(_ context.Context, cfg Config) Record {
		mu.Lock()
		inUse++
		overlap = overlap || inUse > 1
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		mu.Lock()
		inUse--
		mu.Unlock()
		return Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Valid: true}
	}
	jobs := func(prefix string) []Job {
		js := Jobs([][2]string{{prefix + "a", "noop"}, {prefix + "b", "noop"}, {prefix + "c", "noop"}}, 1)
		for i := range js {
			js[i].Shared = []string{"disk"}
		}
		return js
	}
	var wg sync.WaitGroup
	for _, p := range []string{"x", "y"} {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			s := Suite{Parallel: 2, Prefix: p, LockDir: dir, one: one}
			if n := len(s.Run(context.Background(), jobs(p))); n != 3 {
				t.Errorf("suite %s: %d records", p, n)
			}
		}(p)
	}
	wg.Wait()
	if overlap {
		t.Fatal("two jobs sharing the disk ran at once on one cluster")
	}
}

// On resume, runs cut short by an interrupt and runs that failed for their
// lane's reasons are run again; a fault's own failure is kept.
func TestResumeRunsInterruptedAndLaneFailuresAgain(t *testing.T) {
	for _, c := range []struct {
		rec  Record
		done bool
	}{
		{Record{Valid: true}, true},
		{Record{InvalidReason: FaultVanished}, true},
		{Record{InvalidReason: InvalidInject, Error: "inject: no target"}, true},
		{Record{InvalidReason: InvalidInterrupted, Error: "interrupted: reset: up.sh: signal: killed"}, false},
		{Record{InvalidReason: InvalidSetup, Error: "reset: up.sh failed"}, false},
		{Record{InvalidReason: InvalidWorker, Error: "remote worker: EOF"}, false},
		{Record{InvalidReason: InvalidTimeout}, false},
	} {
		if got := resumable(c.rec); got != c.done {
			t.Errorf("%s: done=%v, want %v", c.rec.InvalidReason, got, c.done)
		}
	}
}

// A panic inside a run is caught: the record is invalid and the suite goes on.
func TestSuiteSurvivesAPanickingRun(t *testing.T) {
	first := true
	s := Suite{Parallel: 1, one: func(_ context.Context, cfg Config) Record {
		if first {
			first = false
			panic("boom")
		}
		return Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Valid: true}
	}}
	recs := s.Run(context.Background(), Jobs([][2]string{{"a", "noop"}}, 1))
	if len(recs) != 1 || !recs[0].Valid {
		t.Fatalf("records %+v", recs)
	}
}
