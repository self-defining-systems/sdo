package dash

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/bench"
)

// withRepo serves the fixture's root with the repository checkout, so an
// experiment's pack (examples/shop) names its catalog app.
func withRepo(t *testing.T, f *fixture) {
	t.Helper()
	repo, err := filepath.Abs("../..")
	must(t, err)
	f.srv.Close()
	f.srv = httptest.NewServer((&Server{Root: f.root, Repo: repo, Tick: 20 * time.Millisecond}).Handler())
	t.Cleanup(f.srv.Close)
}

func TestFaultRunsCountsPerCatalogFaultAndTemplate(t *testing.T) {
	f := newFixture(t)
	// A dropped run is not a run of the fault; a run of another template is counted for that one.
	putRun(t, f.root, "a", bench.RunFile{ID: "g-q1-r1-a1", Fault: "g@deploy/db", Sequence: 1, Position: 1, Seed: 1, Attempt: 1,
		Status: bench.StatusDone, OperatorLabel: "exec:toy-a-r1", Started: at(0), Ended: at(300)}, record(at(0), 1, 10, true), false)
	putRun(t, f.root, "a", bench.RunFile{ID: "f-q2-r1-a1", Fault: "f@deploy/api", Sequence: 2, Position: 1, Seed: 2, Attempt: 1,
		Status: bench.StatusDropped, OperatorLabel: "exec:toy-a-r1", Started: at(0), Ended: at(1)}, record(at(0), 2, 10, true), false)
	putRun(t, f.root, "a", bench.RunFile{ID: "healthy-q1-r1-a1", Fault: "healthy", Sequence: 3, Position: 1, Seed: 1, Attempt: 1,
		Status: bench.StatusDone, OperatorLabel: "exec:toy-a-r1", Started: at(0), Ended: at(300)}, record(at(0), 1, 0, true), false)
	withRepo(t, f)

	var fr FaultRuns
	if code := f.get(t, "/api/bench/faults?app=shop", &fr); code != 200 {
		t.Fatalf("code %d", code)
	}
	// f@deploy/api: a has 1 done, b has 2 done.
	if fr.Schema != SchemaVersion || fr.App != "shop" || fr.Faults["f@deploy/api"] != 3 || fr.Faults["g@deploy/db"] != 1 {
		t.Fatalf("faults %+v", fr)
	}
	if fr.Templates["f"] != 3 || fr.Templates["g"] != 1 || len(fr.Templates) != 2 {
		t.Fatalf("templates %+v", fr.Templates)
	}
	if _, ok := fr.Faults["healthy"]; ok {
		t.Fatalf("a run that injects nothing is no run of a catalog fault: %+v", fr.Faults)
	}
	var other FaultRuns
	if code := f.get(t, "/api/bench/faults?app=nope", &other); code != 200 || len(other.Faults) != 0 || len(other.Templates) != 0 {
		t.Fatalf("another app: %d %+v", code, other)
	}
	if code := f.get(t, "/api/bench/faults", nil); code != 400 {
		t.Fatalf("no app: %d", code)
	}
}

func TestRunListFiltersByFaultAndTemplate(t *testing.T) {
	f := newFixture(t)
	putRun(t, f.root, "a", bench.RunFile{ID: "g-q1-r1-a1", Fault: "g@deploy/db", Sequence: 1, Position: 1, Seed: 1, Attempt: 1,
		Status: bench.StatusDone, OperatorLabel: "exec:toy-a-r1", Started: at(0), Ended: at(300)}, record(at(0), 1, 10, true), false)
	withRepo(t, f)

	var l RunList
	if code := f.get(t, "/api/bench/runs?app=shop&fault=f@deploy/api", &l); code != 200 {
		t.Fatalf("code %d", code)
	}
	if l.Fault != "f@deploy/api" || len(l.Runs) != 3 {
		t.Fatalf("by fault: %+v", l)
	}
	exps := map[string]int{}
	for _, r := range l.Runs {
		exps[r.Experiment]++
		if r.Run.Fault != "f@deploy/api" {
			t.Errorf("foreign run %+v", r.Run)
		}
	}
	if exps["a"] != 1 || exps["b"] != 2 {
		t.Fatalf("experiments %v", exps)
	}
	if l.Runs[0].Run.Grade == "" && l.Runs[0].Experiment == "a" {
		t.Errorf("the graded row keeps its grade: %+v", l.Runs[0].Run)
	}
	var lt RunList
	if code := f.get(t, "/api/bench/runs?app=shop&template=g", &lt); code != 200 || lt.Template != "g" || len(lt.Runs) != 1 || lt.Runs[0].Run.ID != "g-q1-r1-a1" {
		t.Fatalf("by template: %d %+v", code, lt)
	}
	if code := f.get(t, "/api/bench/runs?app=shop", nil); code != 400 {
		t.Fatalf("no fault or template: %d", code)
	}
}
