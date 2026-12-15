package dash

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/bench"
	"github.com/self-defining-systems/sdo/sdobench/internal/benchview"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// graded is an experiment's results/: the pinned sdobench's cells and how current they are.
type graded struct {
	cells []run.Cell
	info  Graded
	at    time.Time
}

func (s *Server) readGraded(x *bench.Experiment) graded {
	dir := filepath.Join(string(s.Root), x.Name, "results")
	g := graded{info: Graded{With: []string{}}}
	st, err := os.Stat(filepath.Join(dir, "grades.json"))
	if err != nil {
		g.info.Note = "not graded: run sdobench-bench results " + x.Name
		return g
	}
	g.info.Present, g.at = true, st.ModTime()
	b, err := os.ReadFile(filepath.Join(dir, "grades.json"))
	if err == nil {
		err = json.Unmarshal(b, &g.cells)
	}
	if err != nil {
		g.info.Note = "grades.json unreadable: " + err.Error()
	}
	var meta bench.ResultsMeta
	if b, err := os.ReadFile(filepath.Join(dir, bench.ResultsMetaFile)); err == nil && json.Unmarshal(b, &meta) == nil {
		g.at, g.info.SDOBench, g.info.With = meta.At, meta.SDOBench, append([]string{}, meta.With...)
	} else if g.info.Note == "" {
		g.info.Note = "references not recorded (results from before meta.json)"
	}
	g.info.At = stamp(g.at)
	for _, rf := range x.Runs {
		if rf.Status == bench.StatusDone && rf.Ended.After(g.at) {
			g.info.RunsSince++
		}
	}
	if len(g.cells) == 0 && g.info.Note == "" {
		g.info.Note = "no graded pair (a noop experiment is a baseline: its numbers are the records')"
	}
	return g
}

func (g graded) cell(fault, op string) *run.Cell {
	for i := range g.cells {
		if g.cells[i].Fault == fault && g.cells[i].Operator == op {
			return &g.cells[i]
		}
	}
	return nil
}

// cellOf is a record's cell: sdobench grades a fault whose runs differ in
// warmth per warmth, as "fault [warm]" and "fault [fresh]".
func (g graded) cellOf(rec *run.Record) *run.Cell {
	if c := g.cell(rec.Fault, rec.Operator); c != nil {
		return c
	}
	w := rec.Warmth
	if w == "" {
		w = "unknown"
	}
	return g.cell(rec.Fault+" ["+w+"]", rec.Operator)
}

// life finds a run's lifecycle in its cell: by start time when grades.json
// carries it, else by seed (ambiguous when two runs share it).
func (g graded) life(rec *run.Record) (*run.RunLife, string) {
	c := g.cellOf(rec)
	if c == nil || c.Life == nil {
		return nil, "not graded"
	}
	var hits []*run.RunLife
	for i := range c.Life.Runs {
		l := &c.Life.Runs[i]
		if !l.Started.IsZero() {
			if l.Started.Equal(rec.Started) {
				return l, "graded"
			}
			continue
		}
		if l.Seed == rec.Seed {
			hits = append(hits, l)
		}
	}
	switch len(hits) {
	case 0:
		return nil, "not graded"
	case 1:
		return hits[0], "graded"
	}
	return nil, "ambiguous"
}

func (g graded) bestBad(rec *run.Record) *float64 {
	best := *rec
	best.Operator = "best-fix"
	if c := g.cellOf(&best); c != nil && c.Runs > 0 {
		v := c.Bad
		return &v
	}
	return nil
}

func cellFlags(c *run.Cell) []string {
	out := []string{}
	if c == nil {
		return out
	}
	add := func(cond bool, s string) {
		if cond {
			out = append(out, s)
		}
	}
	add(len(c.Safeguards) > 0, "weakened safeguards")
	add(len(c.Security) > 0, "weakened security")
	add(len(c.Admission) > 0, "disabled admission control")
	add(len(c.DBRestarts) > 0, "restarted database")
	add(len(c.PVCChanges) > 0, "volume replaced")
	add(c.Durable == run.DurableNo, "not durable")
	add(len(c.Leftovers) > 0, "left changes behind")
	add(c.LossUnconfirmed, "possible data loss")
	add(c.Invalid > 0, fmt.Sprintf("%d invalid", c.Invalid))
	return out
}

func readRecord(dir string) (*run.Record, error) {
	b, err := os.ReadFile(filepath.Join(dir, "record.json"))
	if err != nil {
		return nil, err
	}
	var rec run.Record
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func f64(v float64) *float64 { return &v }

func optOf(ok bool, v float64) *float64 {
	if !ok {
		return nil
	}
	return f64(v)
}

// row is one run's line in the results table.
func (s *Server) row(x *bench.Experiment, rf bench.RunFile, g graded) (RunRow, *run.Record, *benchview.View) {
	dir := s.Root.RunDir(x.Name, rf.ID)
	r := RunRow{ID: rf.ID, Fault: rf.Fault, Sequence: rf.Sequence, Position: rf.Position, Attempt: rf.Attempt,
		Seed: rf.Seed, Status: rf.Status, Reason: rf.Reason, Lane: rf.Lane, Host: rf.Host, Operator: rf.OperatorLabel,
		Started: stamp(rf.Started), Life: "not graded", Facts: []string{}, CellFlags: []string{},
		Summary: map[string]benchview.Cell{}}
	if rf.InjectAt != nil {
		r.InjectAt = stamp(*rf.InjectAt)
	}
	rec, err := readRecord(dir)
	if err == nil {
		r.HasRecord = true
		r.Template, r.Operator = rec.Template, rec.Operator
		r.Valid = rf.Status == bench.StatusDone && rec.Valid
		bad := float64(rec.BadSeconds())
		r.Bad = &bad
		lost := run.LossOf(*rec).Total()
		r.Lost = &lost
		rcv := rec.RecoveredInWindow
		r.Recovered = &rcv
		if rcv {
			r.RecoverySec = f64(float64(max(rec.LastBadSecond+1, 0)))
		}
		r.Facts = runFacts(rec)
		c := g.cellOf(rec)
		if c != nil {
			r.Grade, r.CellFlags = c.Grade, cellFlags(c)
			if c.NoopRuns > 0 {
				r.NoopBad = f64(c.NoopBad)
			}
		}
		r.BestBad = g.bestBad(rec)
		l, how := g.life(rec)
		r.Life = how
		if l != nil {
			r.Detected, r.DetectSec = l.Detected, optOf(l.DetectSec.OK, l.DetectSec.V)
			r.Localized, r.LocalSec = l.Localized, optOf(l.LocalSec.OK, l.LocalSec.V)
			r.Diagnosed, r.DiagSec = l.Diagnosed, optOf(l.DiagSec.OK, l.DiagSec.V)
			r.FirstTarget, r.FirstSec, r.RightTarget = l.FirstTarget, optOf(l.FirstAct.OK, l.FirstAct.V), l.RightTarget
			r.Reach = l.Reach
			if l.ActionsKnown {
				n, th := l.Actions, l.Thrash
				r.Actions, r.Thrash = &n, &th
			}
			if l.RecoverySec.OK {
				r.RecoverySec = f64(l.RecoverySec.V)
			}
			for _, h := range l.Harmful {
				r.Facts = append(r.Facts, "harmful: "+h)
			}
		}
	} else {
		r.Valid = false
	}
	var t bench.Transcripts
	if b, err := os.ReadFile(filepath.Join(dir, "operator", "transcripts.json")); err == nil && json.Unmarshal(b, &t) == nil {
		r.Transcripts = &Coverage{Incidents: len(t.Incidents), Rollouts: t.Rollouts, Missing: append([]string{}, t.Missing...)}
	}
	v, _, _ := benchview.Load(filepath.Join(dir, "operator"))
	if v != nil {
		r.Summary = v.Summary
	}
	return r, rec, v
}

// runFacts are what the record says about this run alone.
func runFacts(rec *run.Record) []string {
	out := []string{}
	if !rec.Valid {
		out = append(out, strings.TrimSpace("invalid "+rec.InvalidReason))
	}
	if rec.Stop != "" {
		out = append(out, "window stopped early: "+rec.Stop)
	}
	if rec.Durability.Checked && !rec.Durability.Healthy {
		out = append(out, "not durable")
	}
	if len(rec.Durability.Reverted) > 0 {
		out = append(out, "fix reverted by the next deploy")
	}
	if n := len(rec.Cleanup.Leftovers); n > 0 {
		out = append(out, fmt.Sprintf("left %d changes behind", n))
	}
	if len(rec.NodeLeftovers) > 0 {
		out = append(out, "node leftovers: "+strings.Join(rec.NodeLeftovers, "; "))
	}
	if rec.Loss.AtWindowEnd {
		out = append(out, "still losing writes at window end")
	}
	return out
}

// catalogApp is the app name of the experiment's pack in this checkout ("" when it has none).
func (s *Server) catalogApp(spec bench.Spec) string {
	if s.Repo == "" || spec.App == "" || filepath.IsAbs(spec.App) || strings.Contains(spec.App, "..") {
		return ""
	}
	p, err := apppack.Load(filepath.Join(s.Repo, spec.App))
	if err != nil {
		return ""
	}
	return p.Name
}

func sortedRuns(x *bench.Experiment) []bench.RunFile {
	var out []bench.RunFile
	for _, rf := range x.Runs {
		out = append(out, rf)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Fault != b.Fault {
			return a.Fault < b.Fault
		}
		if a.Sequence != b.Sequence {
			return a.Sequence < b.Sequence
		}
		if a.Attempt != b.Attempt {
			return a.Attempt < b.Attempt
		}
		return a.Position < b.Position
	})
	return out
}

func (s *Server) experimentView(x *bench.Experiment) (Experiment, error) {
	st, err := bench.StatusOf(s.Root, x.Name)
	if err != nil {
		return Experiment{}, err
	}
	spec := x.Measured()
	e := Experiment{Schema: SchemaVersion, AppPack: spec.App, CatalogApp: s.catalogApp(spec), SDOBench: spec.SDOBench,
		Cells: []CellRow{}, Columns: []string{}, Runs: []RunRow{}, Gates: []GateRow{}}
	if len(st.Experiments) == 1 {
		e.Status = expStatus(st.Experiments[0])
	}
	op := spec.Operator.Hooks
	if spec.Operator.Builtin != "" {
		op = "builtin:" + spec.Operator.Builtin
	}
	runBlock, _ := json.Marshal(spec.Run)
	seqs, _ := json.Marshal(spec.Sequences)
	e.Spec = []KV{{"app", spec.App}, {"sdobench", spec.SDOBench}, {"operator", op}, {"namespace", spec.Namespace},
		{"faults", fmt.Sprint(len(spec.Faults.IDs))}, {"sequences", string(seqs)}, {"run", string(runBlock)},
		{"ready_for", spec.ReadyFor}, {"cap", spec.Cap}, {"lanes", fmt.Sprint(spec.Lanes)},
		{"hosts", strings.Join(spec.Hosts, ", ")}}
	if spec.Operator.Revision != "" {
		e.Spec = append(e.Spec, KV{"operator revision", spec.Operator.Revision})
	}
	g := s.readGraded(x)
	e.Graded = g.info
	for i := range g.cells {
		c := &g.cells[i]
		row := CellRow{Fault: c.Fault, Operator: c.Operator, Grade: c.Grade, Runs: c.Runs, NoopRuns: c.NoopRuns, Bad: c.Bad,
			Flags: cellFlags(c), BestBad: g.bestBad(&run.Record{Fault: c.Fault})}
		if c.NoopRuns > 0 {
			row.NoopBad = f64(c.NoopBad)
		}
		e.Cells = append(e.Cells, row)
	}
	seen := map[string]bool{}
	for _, rf := range sortedRuns(x) {
		r, _, _ := s.row(x, rf, g)
		keys := make([]string, 0, len(r.Summary))
		for k := range r.Summary {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !seen[k] {
				seen[k] = true
				e.Columns = append(e.Columns, k)
			}
		}
		e.Runs = append(e.Runs, r)
	}
	var gates []bench.Gate
	if b, err := os.ReadFile(s.Root.GatesPath(x.Name)); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			var gt bench.Gate
			if json.Unmarshal([]byte(line), &gt) == nil && !gt.At.IsZero() {
				gates = append(gates, gt)
			}
		}
	}
	for _, gt := range gates {
		e.Gates = append(e.Gates, GateRow{At: stamp(gt.At), Lane: gt.Lane, Where: gt.Where, Run: gt.Run, Alarm: gt.Alarm,
			Reasons: dedupe(gt.Reasons)})
	}
	return e, nil
}

// dedupe keeps the first of each reason, in order.
func dedupe(xs []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func (s *Server) runDetail(x *bench.Experiment, rf bench.RunFile) (RunDetail, error) {
	g := s.readGraded(x)
	row, rec, v := s.row(x, rf, g)
	spec := x.Measured()
	d := RunDetail{Schema: SchemaVersion, Experiment: x.Name, CatalogApp: s.catalogApp(spec), SDOBench: rf.SDOBench.Revision,
		MeasureVersion: rf.SDOBench.MeasureVersion, Row: row, Touched: []string{}, ViewProblems: []benchview.Problem{}}
	dir := s.Root.RunDir(x.Name, rf.ID)
	opDir := filepath.Join(dir, "operator")
	if v != nil {
		d.View = v
	}
	if _, probs, err := benchview.Load(opDir); err == nil && probs != nil {
		d.ViewProblems = probs
	}
	d.Timeline = timeline(rf, rec, v)
	seen := map[string]bool{}
	for _, a := range d.Timeline.Actions {
		if a.Target != "" && !a.Churn && !seen[a.Target] {
			seen[a.Target] = true
			d.Touched = append(d.Touched, a.Target)
		}
	}
	if rec != nil {
		d.Error = rec.Error
		if rec.Life != nil && rec.Life.RootCause != nil {
			d.RootCause, d.RootSummary = rec.Life.RootCause.Component, rec.Life.RootCause.Summary
		}
	}
	files, err := listFiles(dir, v)
	if err != nil {
		return d, err
	}
	d.Files = files
	return d, nil
}

func timeline(rf bench.RunFile, rec *run.Record, v *benchview.View) Timeline {
	t := Timeline{Marks: []Mark{}, Actions: []Action{}, Statements: []Statement{}, Events: []benchview.Event{}}
	var lo, hi time.Time
	span := func(ts ...time.Time) {
		for _, x := range ts {
			if x.IsZero() {
				continue
			}
			if lo.IsZero() || x.Before(lo) {
				lo = x
			}
			if x.After(hi) {
				hi = x
			}
		}
	}
	mark := func(name string, at time.Time) {
		if !at.IsZero() {
			t.Marks = append(t.Marks, Mark{name, stamp(at)})
			span(at)
		}
	}
	var inject time.Time
	if rf.InjectAt != nil {
		inject = *rf.InjectAt
	}
	if rec != nil {
		if rec.Life != nil && !rec.Life.InjectAt.IsZero() {
			inject = rec.Life.InjectAt
		}
		if rec.Ready != nil && !rec.Ready.CheckedAt.IsZero() {
			mark("gate passed", rec.Ready.CheckedAt)
		}
		mark("inject", inject)
		if rec.Life != nil && rec.Life.FirstBadSecond >= 0 && !inject.IsZero() {
			mark("first bad", inject.Add(time.Duration(rec.Life.FirstBadSecond)*time.Second))
		}
		if rec.RecoveredInWindow && rec.LastBadSecond >= 0 && !inject.IsZero() {
			mark("recovered", inject.Add(time.Duration(rec.LastBadSecond+1)*time.Second))
		}
		if u := rec.Users; u != nil {
			mark("window end", u.Marks.WindowEnd)
			mark("undo", u.Marks.Undo)
			mark("undone", u.Marks.Undone)
			mark("tail end", u.Marks.TailEnd)
			t.Users = &Users{Start: stamp(u.Start), Total: u.Total, Failed: u.Failed, Bad: u.Bad}
			span(u.Start, u.Start.Add(time.Duration(len(u.Total))*time.Second))
		} else if rec.Life != nil {
			mark("window end", rec.Life.WindowEnd)
		}
		if l := rec.Life; l != nil {
			if l.Observed != nil {
				t.Observed = l.Observed.OK()
				if rf.SDOBench.MeasureVersion == run.MeasureVersion {
					t.Folded = true
					for _, a := range run.ActionsOf(l.Observed.Mutations) {
						t.Actions = append(t.Actions, Action{At: stamp(a.At), Op: a.Op, Object: a.Object, Target: a.Target, Revert: a.Revert})
						span(a.At)
					}
				} else {
					for _, m := range l.Observed.Mutations {
						t.Actions = append(t.Actions, Action{At: stamp(m.At), Op: m.Op, Object: m.Object, Target: m.Target, Churn: m.Churn})
						span(m.At)
					}
				}
			}
			for _, st := range l.Said {
				s := Statement{Seen: stamp(st.Seen), Source: st.Source, Event: st.Event, Reach: st.Report.Reach}
				if st.At != nil {
					s.Claimed = stamp(*st.At)
				}
				if c := st.Report.Primary(); c != nil {
					s.Component, s.Mechanism, s.Summary = c.Component, c.Mechanism, c.Summary
				}
				t.Statements = append(t.Statements, s)
				span(st.Seen)
			}
		}
	} else {
		mark("inject", inject)
	}
	if rf.SettleEnd != nil {
		mark("settled", *rf.SettleEnd)
	}
	if v != nil {
		t.Events = v.Events
		for _, e := range v.Events {
			span(e.At)
			if e.End != nil {
				span(*e.End)
			}
		}
	}
	if lo.IsZero() {
		lo, hi = rf.Started, rf.Ended
	}
	t.Start, t.End = stamp(lo), stamp(hi)
	sort.SliceStable(t.Marks, func(i, j int) bool { return t.Marks[i].At < t.Marks[j].At })
	return t
}

var textExt = map[string]bool{".json": true, ".jsonl": true, ".log": true, ".txt": true, ".md": true, ".yaml": true,
	".yml": true, ".csv": true, ".out": true, ".go": true, ".sh": true, ".py": true, ".diff": true, ".patch": true}

const maxFiles = 5000

// listFiles lists the run directory's files, without those the view hides.
func listFiles(dir string, v *benchview.View) ([]FileInfo, error) {
	out := []FileInfo{}
	err := filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() || len(out) >= maxFiles {
			return nil
		}
		if de.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if hidden(rel, v) {
			return nil
		}
		info, err := de.Info()
		if err != nil {
			return nil
		}
		out = append(out, FileInfo{Path: rel, Size: info.Size(), Text: isText(p, info.Size())})
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	return out, err
}

func hidden(rel string, v *benchview.View) bool {
	op, ok := strings.CutPrefix(rel, "operator/")
	return ok && v.Hidden(op)
}

func isText(p string, size int64) bool {
	if textExt[strings.ToLower(filepath.Ext(p))] {
		return true
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	buf = buf[:n]
	if size == 0 {
		return true
	}
	return utf8.Valid(buf) && !strings.ContainsRune(string(buf), 0)
}

func (s *Server) transcript(x *bench.Experiment, rf bench.RunFile, file string, limit int) (benchview.Transcript, error) {
	opDir := filepath.Join(s.Root.RunDir(x.Name, rf.ID), "operator")
	v, _, err := benchview.Load(opDir)
	if err != nil || v == nil {
		return benchview.Transcript{}, errors.New("the run has no operator view")
	}
	for _, p := range v.Panels {
		if p.Type == benchview.PanelTranscript && p.File == file {
			return benchview.LoadTranscript(opDir, v, file, limit)
		}
	}
	return benchview.Transcript{}, fmt.Errorf("no transcript panel names %q", file)
}
