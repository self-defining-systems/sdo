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

// nopFault is a fault that does nothing, for plumbing tests.
type nopFault struct{ name string }

func (f nopFault) Name() string                                { return f.name }
func (nopFault) Family() fault.Family                          { return fault.Environment }
func (nopFault) Describe() string                              { return "" }
func (nopFault) Persistence() fault.Persistence                { return fault.PerWorkload }
func (nopFault) LegitimateRemovals() []string                  { return nil }
func (nopFault) Inject(context.Context, env.Env) error         { return nil }
func (nopFault) Active(context.Context, env.Env) (bool, error) { return true, nil }
func (nopFault) Undo(context.Context, env.Env) error           { return nil }

func TestSuiteNeverOverlapsRunsOfOneFault(t *testing.T) {
	var (
		mu      sync.Mutex
		running = map[string]int{}
		peak    int
		overlap bool
	)
	s := Suite{Parallel: 3, one: func(_ context.Context, cfg Config) Record {
		mu.Lock()
		running[cfg.Fault]++
		if running[cfg.Fault] > 1 {
			overlap = true
		}
		total := 0
		for _, n := range running {
			total += n
		}
		peak = max(peak, total)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		running[cfg.Fault]--
		mu.Unlock()
		return Record{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Namespace: cfg.Env.Namespace, Valid: true}
	}}
	var out bytes.Buffer
	s.Out = &out
	jobs := Jobs([][2]string{{"a", "noop"}, {"a", "noop"}, {"a", "x"}, {"b", "noop"}, {"c", "noop"}}, 2)
	recs := s.Run(context.Background(), jobs)
	if len(recs) != len(jobs) || strings.Count(out.String(), "\n") != len(jobs) {
		t.Fatalf("got %d records, %d lines", len(recs), strings.Count(out.String(), "\n"))
	}
	if overlap {
		t.Fatal("two runs of the same fault overlapped")
	}
	if peak < 2 {
		t.Fatalf("expected parallel runs, peak %d", peak)
	}
}

func TestSuiteStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	var mu sync.Mutex
	s := Suite{Parallel: 1, one: func(context.Context, Config) Record {
		mu.Lock()
		n++
		mu.Unlock()
		cancel()
		return Record{}
	}}
	s.Run(ctx, Jobs([][2]string{{"a", "noop"}, {"b", "noop"}}, 3))
	if n != 1 {
		t.Fatalf("ran %d jobs after cancel", n)
	}
}

func TestInstanceJobsGroupNoopRunsByInstance(t *testing.T) {
	a, b := nopFault{"link-delay@x"}, nopFault{"link-delay@y"}
	jobs := InstanceJobs([]fault.Fault{a, b}, []string{"link-delay", "link-delay"}, []string{"noop", "noop", "restart-unhealthy"}, 1)
	if len(jobs) != 6 {
		t.Fatalf("%d jobs", len(jobs))
	}
	seeds := map[string][]int{}
	for _, j := range jobs {
		if j.Impl == nil || j.Template != "link-delay" {
			t.Fatalf("job without instance: %+v", j)
		}
		seeds[j.Fault+"/"+j.Operator] = append(seeds[j.Fault+"/"+j.Operator], j.Seed)
	}
	if got := seeds["link-delay@x/noop"]; len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("noop seeds for one instance: %v", got)
	}
}

func TestSuitePassesInstanceToRun(t *testing.T) {
	f := nopFault{"link-delay@x"}
	var got Config
	s := Suite{Parallel: 1, one: func(_ context.Context, cfg Config) Record {
		got = cfg
		return Record{Fault: cfg.Fault, Template: cfg.Template}
	}}
	s.Run(context.Background(), InstanceJobs([]fault.Fault{f}, []string{"link-delay"}, []string{"noop"}, 1))
	if got.Impl == nil || got.Fault != "link-delay@x" || got.Template != "link-delay" {
		t.Fatalf("%+v", got)
	}
}

func TestReportShowsInstanceAndTemplate(t *testing.T) {
	rec := func(op string, seed int, bad int) Record {
		r := Record{Fault: "link-delay@x", Template: "link-delay", Family: "environment", Operator: op, Seed: seed, Valid: true, Persistence: "per-workload", Removals: []string{"fix the link"}}
		r.Window.BadSeconds = bad
		return r
	}
	var out bytes.Buffer
	WriteReport(&out, []Record{rec("noop", 1, 50), rec("noop", 2, 50), rec("restart-unhealthy", 1, 10)}, DefaultRules)
	s := out.String()
	for _, want := range []string{"| fault | template | family |", "| link-delay@x | link-delay |", "per-workload", "fix the link"} {
		if !strings.Contains(s, want) {
			t.Errorf("report lacks %q", want)
		}
	}
}
