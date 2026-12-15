package dash

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/bench"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

var t0 = time.Date(2026, 11, 11, 7, 30, 0, 0, time.UTC)

func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeJSONFile(t *testing.T, p string, v any) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	b, err := json.MarshalIndent(v, "", " ")
	must(t, err)
	must(t, os.WriteFile(p, b, 0o644))
}

const specYAML = `name: %s
app: examples/shop
sdobench: 0b528ac
operator: {hooks: toy, revision: 4d2915b3f, baseline: base}
namespace: app1
faults: {instances: instances.json, ids: [f@deploy/api, healthy]}
sequences: [[1, 2]]
run: {window: 60s}
ready_for: 2m
ready_timeout: 20m
cap: 25m
lanes: 1
hosts: [h1]
retries: 0
pause_after_wave: false
`

// fixture is a synthetic results root: experiments a and b over the same
// fault, a graded with lifecycles, b not graded and with two runs of one seed.
type fixture struct {
	root bench.Root
	srv  *httptest.Server
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	root := bench.Root(filepath.Join(dir, "root"))
	must(t, os.MkdirAll(filepath.Join(string(root), "specs"), 0o755))
	must(t, os.WriteFile(filepath.Join(string(root), "hosts.yaml"), []byte(`hosts:
  h1: {local: true, staging: `+dir+`/staging, max_builds: 1, max_load5: 100, min_free: 10G, kubeconfigs: `+dir+`/kube, evidence: `+dir+`/ev, clusters: [c1, c2]}
checkouts:
  sdobench: {0b528ac: {h1: /x}}
  hooks:
    toy: {4d2915b3f: {h1: /y}}
hook_command: {toy: "./hook"}
`), 0o644))
	writeJSONFile(t, filepath.Join(string(root), "hosts.status.json"), map[string]bench.HostStatus{"h1": {At: at(0), Load5: 30, Free: 200 << 30}})
	for _, name := range []string{"a", "b"} {
		body := strings.ReplaceAll(specYAML, "%s", name)
		must(t, os.WriteFile(root.SpecPath(name), []byte(body), 0o644))
		s, err := bench.LoadSpec(root.SpecPath(name))
		must(t, err)
		writeJSONFile(t, root.LockPath(name), bench.Lock{Spec: s, Added: at(0)})
	}
	writeJSONFile(t, root.LanePath("c1"), bench.LaneFile{Lane: "c1", Host: "h1", State: bench.LaneRunning, Since: at(0),
		Experiment: "a", Seq: &bench.Seq{Fault: "f@deploy/api", Q: 1}, Position: 2, Attempt: 1,
		Step: &bench.StepRef{ID: "s1", Kind: bench.StepRun, RunID: "f-q1-r2-a1", Started: at(0), Phase: &bench.Phase{Name: bench.PhaseWindow, Since: at(5)}}})

	// a: one graded run with the toy operator's view.
	recA := record(at(0), 1, 40, true)
	putRun(t, root, "a", bench.RunFile{ID: "f-q1-r1-a1", Fault: "f@deploy/api", Sequence: 1, Position: 1, Seed: 1, Attempt: 1,
		Status: bench.StatusDone, OperatorLabel: "exec:toy-a-r1", SDOBench: bench.Version{MeasureVersion: run.MeasureVersion},
		Started: at(0), Ended: at(300), InjectAt: ptr(at(60)), SettleEnd: ptr(at(250))}, recA, true)
	cell := run.Cell{Fault: "f@deploy/api", Operator: "exec:toy-a-r1", Grade: run.CauseRemoved, Runs: 1, NoopRuns: 3, NoopBad: 120, Bad: 40,
		Safeguards: []string{"probe removed"},
		Life: &run.LifeCell{Runs: []run.RunLife{{Seed: 1, Started: recA.Started, Detected: run.LifeYes, Localized: run.LifeYes, Diagnosed: run.LifeNo,
			FirstTarget: "deployment/api", RightTarget: run.LifeYes, ActionsKnown: true, Actions: 2}}}}
	cell.Life.Runs[0].DetectSec.V, cell.Life.Runs[0].DetectSec.OK = 12, true
	best := run.Cell{Fault: "f@deploy/api", Operator: "best-fix", Grade: run.CauseRemoved, Runs: 2, Bad: 20}
	writeJSONFile(t, filepath.Join(string(root), "a", "results", "grades.json"), []run.Cell{cell, best})
	writeJSONFile(t, filepath.Join(string(root), "a", "results", bench.ResultsMetaFile), bench.ResultsMeta{At: at(1000), SDOBench: "0b528ac", With: []string{"noop-1", "best-1"}, DoneRuns: 1})

	// b: two runs of seed 1 (two sequences), graded without start times: ambiguous.
	for i, id := range []string{"f-q1-r1-a1", "f-q2-r1-a1"} {
		rec := record(at(2000+i*400), 1, 100, false)
		putRun(t, root, "b", bench.RunFile{ID: id, Fault: "f@deploy/api", Sequence: i + 1, Position: 1, Seed: 1, Attempt: 1,
			Status: bench.StatusDone, OperatorLabel: "exec:toy-b-r1", SDOBench: bench.Version{MeasureVersion: run.MeasureVersion - 1},
			Started: rec.Started, Ended: rec.Started.Add(300 * time.Second), InjectAt: ptr(rec.Started.Add(60 * time.Second))}, rec, false)
	}
	cb := run.Cell{Fault: "f@deploy/api", Operator: "exec:toy-b-r1", Grade: run.NoDifference, Runs: 2, NoopRuns: 3, NoopBad: 120, Bad: 100,
		Life: &run.LifeCell{Runs: []run.RunLife{{Seed: 1, Detected: run.LifeNo}, {Seed: 1, Detected: run.LifeNo}}}}
	writeJSONFile(t, filepath.Join(string(root), "b", "results", "grades.json"), []run.Cell{cb})
	// A done run after b's grades.
	os.Chtimes(filepath.Join(string(root), "b", "results", "grades.json"), at(1500), at(1500))

	s := &Server{Root: root, Tick: 20 * time.Millisecond}
	f := &fixture{root: root, srv: httptest.NewServer(s.Handler())}
	t.Cleanup(f.srv.Close)
	return f
}

func ptr(t time.Time) *time.Time { return &t }

func record(start time.Time, seed, bad int, recovered bool) *run.Record {
	inject := start.Add(60 * time.Second)
	rec := &run.Record{Fault: "f@deploy/api", Template: "f", Operator: "", Seed: seed, Started: start, Valid: true,
		RecoveredInWindow: recovered, LastBadSecond: 29}
	rec.Window.BadSeconds = bad
	rec.Life = &run.LifeData{InjectAt: inject, WindowEnd: inject.Add(60 * time.Second), FirstBadSecond: 2,
		Said: []run.Statement{{Seen: inject.Add(12 * time.Second), Source: "report", Report: run.OperatorReport{Reach: "in-scope"}}},
		Observed: &run.Observed{Polls: 20, Mutations: []run.Mutation{
			{At: inject.Add(20 * time.Second), Object: "deployment/api", Op: "changed", Target: "deployment/api", From: "a", To: "b"},
			{At: inject.Add(21 * time.Second), Object: "pod/api-1", Op: "pod-started", Target: "deployment/api"},
		}}}
	rec.Life.Said[0].Report.Cause.Component = "deploy/api"
	rec.Users = &run.UserSeries{Start: inject.Add(-30 * time.Second), Total: make([]int, 150), Failed: make([]int, 150), Bad: make([]int, 150),
		Marks: run.UserMarks{Inject: inject, WindowEnd: inject.Add(60 * time.Second), Undo: inject.Add(62 * time.Second),
			Undone: inject.Add(70 * time.Second), TailEnd: inject.Add(120 * time.Second)}}
	rec.Users.Bad[33] = 1
	return rec
}

func putRun(t *testing.T, root bench.Root, exp string, rf bench.RunFile, rec *run.Record, toy bool) {
	t.Helper()
	rf.Experiment = exp
	rec.Operator = rf.OperatorLabel
	dir := root.RunDir(exp, rf.ID)
	writeJSONFile(t, filepath.Join(dir, "run.json"), rf)
	writeJSONFile(t, filepath.Join(dir, "record.json"), rec)
	must(t, os.WriteFile(filepath.Join(dir, "sdobench.log"), []byte("10:00:00 [app1] inject f\n"), 0o644))
	if !toy {
		return
	}
	hook, _ := filepath.Abs("../benchview/testdata/toy-hook")
	cmd := exec.Command(hook, "collect")
	cmd.Env = append(os.Environ(), "BENCH_OUT="+filepath.Join(dir, "operator"), "BENCH_RUN="+rf.ID)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("toy collect: %v %s", err, b)
	}
	writeJSONFile(t, filepath.Join(dir, "operator", "transcripts.json"), bench.Transcripts{Rollouts: 1, Missing: []string{}})
}

func (f *fixture) get(t *testing.T, path string, v any) int {
	t.Helper()
	resp, err := http.Get(f.srv.URL + path)
	must(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if v != nil && resp.StatusCode == 200 {
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s: %v\n%s", path, err, b)
		}
	}
	return resp.StatusCode
}

func TestStatusShowsExperimentsHostsAndWhatLanesDo(t *testing.T) {
	f := newFixture(t)
	var st Status
	if code := f.get(t, "/api/bench", &st); code != 200 {
		t.Fatalf("status %d", code)
	}
	if st.Schema != SchemaVersion || len(st.Experiments) != 2 || st.Experiments[0].Name != "a" || st.Experiments[0].Done != 1 || st.Experiments[0].Running != 1 {
		t.Fatalf("experiments %+v", st.Experiments)
	}
	h := st.Hosts[0]
	if h.Name != "h1" || h.Free == nil || *h.Free != 200<<30 || h.MinFree == nil || *h.MinFree != 10<<30 || h.Lanes != 2 || h.Busy != 1 {
		t.Fatalf("host %+v", h)
	}
	l := st.Lanes[0]
	if l.Display != "in run" || l.Fault != "f@deploy/api" || l.Position != 2 || l.Phase != bench.PhaseWindow || l.RunID != "f-q1-r2-a1" {
		t.Fatalf("lane %+v", l)
	}
}

func TestExperimentRowsComeFromRecordsAndGrades(t *testing.T) {
	f := newFixture(t)
	var e Experiment
	if code := f.get(t, "/api/bench/experiments/a", &e); code != 200 {
		t.Fatalf("code %d", code)
	}
	if len(e.Runs) != 1 || !e.Graded.Present || e.Graded.RunsSince != 0 || strings.Join(e.Graded.With, ",") != "noop-1,best-1" {
		t.Fatalf("experiment %+v", e.Graded)
	}
	r := e.Runs[0]
	if r.Grade != run.CauseRemoved || *r.Bad != 40 || *r.NoopBad != 120 || *r.BestBad != 20 || r.Life != "graded" ||
		r.Detected != run.LifeYes || *r.DetectSec != 12 || *r.Actions != 2 || r.RightTarget != run.LifeYes || *r.RecoverySec != 30 {
		t.Fatalf("row %+v", r)
	}
	if len(r.CellFlags) != 1 || r.CellFlags[0] != "weakened safeguards" || r.Transcripts == nil || r.Transcripts.Rollouts != 1 {
		t.Fatalf("flags %v transcripts %+v", r.CellFlags, r.Transcripts)
	}
	// The toy operator's summary values are columns.
	if strings.Join(e.Columns, ",") != "auto_applied,cause,incidents,run" || r.Summary["run"].Text != "f-q1-r1-a1" {
		t.Fatalf("columns %v summary %+v", e.Columns, r.Summary)
	}
	// A fault graded per warmth is "fault [warm]" in grades.json.
	recA, _ := readRecord(f.root.RunDir("a", "f-q1-r1-a1"))
	recA.Warmth = "warm"
	writeJSONFile(t, filepath.Join(f.root.RunDir("a", "f-q1-r1-a1"), "record.json"), recA)
	var cells []run.Cell
	b, _ := os.ReadFile(filepath.Join(string(f.root), "a", "results", "grades.json"))
	must(t, json.Unmarshal(b, &cells))
	for i := range cells {
		cells[i].Fault += " [warm]"
	}
	writeJSONFile(t, filepath.Join(string(f.root), "a", "results", "grades.json"), cells)
	var ew Experiment
	f.get(t, "/api/bench/experiments/a", &ew)
	if w := ew.Runs[0]; w.Grade != run.CauseRemoved || w.Life != "graded" || w.BestBad == nil || *w.BestBad != 20 {
		t.Fatalf("warm cell not matched: %+v", w)
	}
	var eb Experiment
	f.get(t, "/api/bench/experiments/b", &eb)
	if eb.Graded.RunsSince != 2 || eb.Graded.Note == "" {
		t.Fatalf("stale grades not shown: %+v", eb.Graded)
	}
	for _, r := range eb.Runs {
		if r.Life != "ambiguous" || r.Detected != "" {
			t.Fatalf("an ambiguous lifecycle was guessed: %+v", r)
		}
	}
}

func TestRunDetailMergesTimelineViewAndFiles(t *testing.T) {
	f := newFixture(t)
	var d RunDetail
	if code := f.get(t, "/api/bench/experiments/a/runs/f-q1-r1-a1", &d); code != 200 {
		t.Fatalf("code %d", code)
	}
	names := map[string]bool{}
	for _, m := range d.Timeline.Marks {
		names[m.Name] = true
	}
	for _, n := range []string{"inject", "first bad", "recovered", "window end", "undo", "undone", "tail end", "settled"} {
		if !names[n] {
			t.Errorf("no %s mark: %+v", n, d.Timeline.Marks)
		}
	}
	if d.Timeline.Users == nil || len(d.Timeline.Users.Bad) != 150 || !d.Timeline.Folded || len(d.Timeline.Actions) != 1 ||
		d.Timeline.Actions[0].Target != "deployment/api" || len(d.Timeline.Statements) != 1 || d.Timeline.Statements[0].Component != "deploy/api" {
		t.Fatalf("timeline %+v", d.Timeline)
	}
	if len(d.Timeline.Events) != 2 || d.View == nil || len(d.View.Panels) != 2 || len(d.ViewProblems) != 0 {
		t.Fatalf("view %+v %+v", d.View, d.ViewProblems)
	}
	if len(d.Touched) != 1 || d.Touched[0] != "deployment/api" {
		t.Fatalf("touched %v", d.Touched)
	}
	files := map[string]bool{}
	for _, fi := range d.Files {
		files[fi.Path] = true
	}
	if !files["record.json"] || !files["operator/notes.txt"] || !files["operator/view/session.jsonl"] || files["operator/raw/session.jsonl"] {
		t.Fatalf("files %v", files)
	}
	// An older measure version lists the raw changes, not folded actions.
	var db RunDetail
	f.get(t, "/api/bench/experiments/b/runs/f-q1-r1-a1", &db)
	if db.Timeline.Folded || len(db.Timeline.Actions) != 2 {
		t.Fatalf("raw changes: %+v", db.Timeline.Actions)
	}
}

func TestFilesAreServedSafely(t *testing.T) {
	f := newFixture(t)
	resp, err := http.Get(f.srv.URL + "/api/bench/experiments/a/runs/f-q1-r1-a1/files/operator/notes.txt")
	must(t, err)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "toy notes\n" || resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "sandbox") || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("%d %q %v", resp.StatusCode, b, resp.Header)
	}
	resp, err = http.Get(f.srv.URL + "/api/bench/experiments/a/runs/f-q1-r1-a1/files/record.json?download=1")
	must(t, err)
	resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("download: %v", resp.Header)
	}
	for _, p := range []string{
		"/api/bench/experiments/a/runs/f-q1-r1-a1/files/operator/raw/session.jsonl",    // hidden by the view
		"/api/bench/experiments/a/runs/f-q1-r1-a1/files/..%2F..%2Fspec.lock.yaml",      // out of the run
		"/api/bench/experiments/a/runs/f-q1-r1-a1/files/%2Fetc%2Fpasswd",               // absolute
		"/api/bench/experiments/..%2Fa/runs/f-q1-r1-a1/files/record.json",              // not an experiment
		"/api/bench/experiments/a/runs/..%2F..%2Fb%2Fruns%2Ff-q1-r1-a1/files/run.json", // not a run
		"/api/bench/experiments/a/runs/f-q1-r1-a1/files/nope.txt",
	} {
		if code := f.get(t, p, nil); code != 404 {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}
	var tr Transcript
	if code := f.get(t, "/api/bench/experiments/a/runs/f-q1-r1-a1/transcript?file=view/session.jsonl", &tr); code != 200 || len(tr.Entries) != 5 {
		t.Fatalf("transcript %d %+v", code, tr)
	}
	if code := f.get(t, "/api/bench/experiments/a/runs/f-q1-r1-a1/transcript?file=notes.txt", nil); code != 404 {
		t.Fatalf("a file no transcript panel names: %d", code)
	}
}

func TestCompareSharedFaults(t *testing.T) {
	f := newFixture(t)
	var c Comparison
	if code := f.get(t, "/api/bench/compare?exp=a&exp=b", &c); code != 200 {
		t.Fatalf("code %d", code)
	}
	if len(c.Rows) != 1 || len(c.Rows[0].Cells) != 2 {
		t.Fatalf("rows %+v", c.Rows)
	}
	b := c.Rows[0].Cells[1]
	if b.Runs != 2 || *b.Bad != 100 || *b.DBad != 60 || b.GradeChange != "down" || b.Recovered != 0 {
		t.Fatalf("cell %+v", b)
	}
	if len(c.Summary) != 1 || c.Summary[0].Down != 1 || *c.Summary[0].MeanDBad != 60 {
		t.Fatalf("summary %+v", c.Summary)
	}
	if len(c.Warnings) == 0 {
		t.Fatal("no warning for b's stale grades and other references")
	}
	if code := f.get(t, "/api/bench/compare?exp=a", nil); code != 400 {
		t.Fatalf("one experiment: %d", code)
	}
}

func TestEventsStreamStatus(t *testing.T) {
	f := newFixture(t)
	resp, err := http.Get(f.srv.URL + "/api/bench/events")
	must(t, err)
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	done := make(chan string, 1)
	go func() {
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "data: ") {
				done <- sc.Text()
				return
			}
		}
	}()
	select {
	case line := <-done:
		var st Status
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &st); err != nil || len(st.Experiments) != 2 {
			t.Fatalf("%v %s", err, line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no status event")
	}
}
