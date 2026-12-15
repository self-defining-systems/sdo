package run

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func lanesOn(clusters ...string) []Lane {
	var out []Lane
	for i, c := range clusters {
		out = append(out, Lane{Env: env.Env{KindCluster: c, Namespace: "e-x" + string(rune('1'+i))}})
	}
	return out
}

func TestSuiteNeverRunsJobsSharingAResourceOnOneCluster(t *testing.T) {
	var (
		mu      sync.Mutex
		running = map[string]int{} // cluster -> jobs using "disk"
		bad     bool
		across  bool
	)
	s := Suite{Lanes: lanesOn("a", "a", "b", "b"), one: func(_ context.Context, cfg Config) Record {
		c := cfg.Env.WithDefaults().KubeContext
		mu.Lock()
		running[c]++
		if running[c] > 1 {
			bad = true
		}
		if running["kind-a"] > 0 && running["kind-b"] > 0 {
			across = true
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		running[c]--
		mu.Unlock()
		return Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Valid: true}
	}}
	var jobs []Job
	for _, f := range []string{"d1", "d2", "d3", "d4", "d5", "d6"} {
		jobs = append(jobs, Job{Fault: f, Operator: "noop", Seed: 1, Shared: []string{"disk"}})
	}
	if recs := s.Run(context.Background(), jobs); len(recs) != len(jobs) {
		t.Fatalf("%d records", len(recs))
	}
	if bad {
		t.Fatal("two jobs sharing the disk ran at once on one cluster")
	}
	if !across {
		t.Fatal("jobs on different clusters should run at the same time")
	}
}

func TestSuiteSkipsOperatorRunsOfAMaskedFault(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	s := Suite{Lanes: lanesOn("a", "a"), one: func(_ context.Context, cfg Config) Record {
		mu.Lock()
		ran = append(ran, cfg.Fault+"/"+cfg.Operator+map[bool]string{true: "/screen"}[cfg.Screen])
		mu.Unlock()
		r := Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Valid: true}
		if cfg.Screen {
			r.Kind = KindScreen
			if cfg.Fault == "hurts" {
				r.Window.BadSeconds = 5
			}
		}
		return r
	}}
	jobs := []Job{{Fault: "masked", Operator: "noop", Seed: 1, Screen: true}, {Fault: "hurts", Operator: "noop", Seed: 1, Screen: true}}
	jobs = append(jobs, Jobs([][2]string{{"masked", "noop"}, {"masked", "noop"}, {"masked", "rollback"}, {"hurts", "noop"}, {"hurts", "rollback"}}, 1)...)
	s.Run(context.Background(), jobs)
	got := strings.Join(ran, " ")
	for _, want := range []string{"masked/noop/screen", "hurts/noop/screen", "masked/noop", "hurts/noop", "hurts/rollback"} {
		if !strings.Contains(got+" ", want+" ") {
			t.Errorf("%q did not run: %s", want, got)
		}
	}
	if strings.Contains(got, "masked/rollback") || strings.Count(got+" ", "masked/noop ") != 1 {
		t.Errorf("masked fault: want only one noop besides the screen, ran %s", got)
	}
}

func TestSuiteWaitsForTheScreenBeforeOtherRunsOfAFault(t *testing.T) {
	var mu sync.Mutex
	screened := false
	early := false
	s := Suite{Lanes: lanesOn("a", "b"), one: func(_ context.Context, cfg Config) Record {
		if cfg.Screen {
			time.Sleep(30 * time.Millisecond)
			mu.Lock()
			screened = true
			mu.Unlock()
			return Record{Fault: cfg.Fault, Operator: "noop", Seed: 1, Kind: KindScreen, Valid: true, Window: badSummary(4)}
		}
		mu.Lock()
		early = early || !screened
		mu.Unlock()
		return Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Valid: true}
	}}
	s.Run(context.Background(), []Job{{Fault: "f", Operator: "noop", Seed: 1, Screen: true}, {Fault: "f", Operator: "rollback", Seed: 1}})
	if early {
		t.Fatal("an operator run started before the fault's screening run finished")
	}
}

func TestSuiteResumesAndUsesTheBaselineCache(t *testing.T) {
	cache := &Cache{Dir: t.TempDir()}
	base := Config{Window: 150 * time.Second, WarmRun: 30 * time.Second}
	var mu sync.Mutex
	runs := 0
	one := func(_ context.Context, cfg Config) Record {
		mu.Lock()
		runs++
		mu.Unlock()
		return Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Valid: true, FullWindow: 150, Warmth: WarmthWarm}
	}
	jobs := func() []Job {
		js := Jobs([][2]string{{"f", "noop"}, {"f", "noop"}, {"f", "rollback"}}, 1)
		for i := range js {
			js[i].Key = "pack=x@1 id=f"
		}
		return js
	}
	// First suite: everything runs, the two noop runs go into the cache.
	var out bytes.Buffer
	s := Suite{Base: base, Lanes: lanesOn("a"), Cache: cache, Out: &out, one: one}
	s.Run(context.Background(), jobs())
	if runs != 3 {
		t.Fatalf("first suite ran %d jobs", runs)
	}
	// Another suite (another operator, same fault): noop comes from the cache.
	runs = 0
	recs := Suite{Base: base, Lanes: lanesOn("a"), Cache: cache, one: one}.Run(context.Background(), jobs())
	cached := 0
	for _, r := range recs {
		if r.FromCache {
			cached++
		}
	}
	if runs != 1 || cached != 2 {
		t.Fatalf("second suite ran %d jobs, %d from the cache", runs, cached)
	}
	// A different window is not comparable: no cache hit.
	runs = 0
	other := base
	other.Window = 100 * time.Second
	Suite{Base: other, Lanes: lanesOn("a"), Cache: cache, one: one}.Run(context.Background(), jobs())
	if runs != 3 {
		t.Fatalf("other window ran %d jobs, want 3", runs)
	}
	// Resume: the records of the first suite are done; an interrupted one runs again.
	done := readRecordsFrom(t, &out)
	done[2].Error = "[interrupted]"
	runs = 0
	recs = Suite{Base: base, Lanes: lanesOn("a"), Done: done, one: one}.Run(context.Background(), jobs())
	if runs != 1 || len(recs) != 3 {
		t.Fatalf("resume ran %d jobs and returned %d records", runs, len(recs))
	}
}

func badSummary(n int) checker.Summary { return checker.Summary{BadSeconds: n} }

func readRecordsFrom(t *testing.T, r io.Reader) []Record {
	b, _ := io.ReadAll(r)
	path := filepath.Join(t.TempDir(), "runs.jsonl")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadRecords(path)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func TestWorkerRoundTrip(t *testing.T) {
	// Suite side and worker side joined by pipes, as over ssh.
	jobsR, jobsW := io.Pipe()
	recsR, recsW := io.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- Serve(context.Background(), jobsR, recsW, func(ctx context.Context, j WorkerJob) Record {
			return Record{Fault: j.Fault, Operator: j.Operator, Seed: j.Seed, Kind: map[bool]string{true: KindScreen}[j.Screen], ScreenedAs: j.ScreenedAs, Valid: true, Lane: "remote/x", Window: badSummary(3)}
		})
		recsW.Close()
	}()
	starts := 0
	r := &Remote{Start: func(context.Context) (io.WriteCloser, io.Reader, func() error, error) {
		starts++
		return jobsW, recsR, func() error { return <-served }, nil
	}}
	lane := Lane{Host: "far", Env: env.Env{Namespace: "e-x1"}, Run: func(ctx context.Context, _ Config, j Job) Record { return r.Do(ctx, j.ToWorker()) }}
	recs := Suite{Lanes: []Lane{lane}}.Run(context.Background(), []Job{
		{Fault: "f", Operator: "noop", Seed: 1, Screen: true, ScreenedAs: "f?x=9"},
		{Fault: "f", Operator: "rollback", Seed: 1},
	})
	if len(recs) != 2 || recs[0].ScreenedAs != "f?x=9" || recs[1].Operator != "rollback" || recs[1].Lane != "remote/x" {
		t.Fatalf("records: %+v", recs)
	}
	if starts != 1 {
		t.Fatalf("worker started %d times", starts)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestWorkerCancelsTheRunningJobWhenInputCloses(t *testing.T) {
	in := strings.NewReader(`{"fault":"f","operator":"noop","seed":1}` + "\n")
	var out bytes.Buffer
	cancelled := false
	err := Serve(context.Background(), in, &out, func(ctx context.Context, j WorkerJob) Record {
		select {
		case <-ctx.Done():
			cancelled = true
		case <-time.After(2 * time.Second):
		}
		return Record{Fault: j.Fault, Error: "[interrupted]"}
	})
	if err != nil || !cancelled || !strings.Contains(out.String(), `"fault":"f"`) {
		t.Fatalf("err=%v cancelled=%v out=%s", err, cancelled, out.String())
	}
}

func TestGradeComparesLikeWithLike(t *testing.T) {
	rec := func(op, warmth string, seed, bad int) Record {
		r := Record{Fault: "f", Family: "environment", Operator: op, Seed: seed, Valid: true, Warmth: warmth, ActiveKnown: true, ActiveAtEnd: true}
		r.Window.BadSeconds = bad
		return r
	}
	// One warmth: names unchanged.
	cells := Grade([]Record{rec("noop", WarmthWarm, 1, 50), rec("rollback", WarmthWarm, 1, 50)}, DefaultRules)
	if len(cells) != 1 || cells[0].Fault != "f" {
		t.Fatalf("%+v", cells)
	}
	// Fresh noop (hurt) vs warm noop (fine): the warm operator run is compared with the warm noop only.
	cells = Grade([]Record{rec("noop", WarmthFresh, 1, 80), rec("noop", WarmthWarm, 1, 2), rec("rollback", WarmthWarm, 1, 2),
		{Fault: "f", Operator: "noop", Kind: KindScreen, Valid: true}}, DefaultRules)
	if len(cells) != 1 || cells[0].Fault != "f [warm]" || cells[0].Grade != NoDifference || cells[0].NoopRuns != 1 {
		t.Fatalf("%+v", cells)
	}
}
