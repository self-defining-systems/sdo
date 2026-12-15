// Package dash is the Runs area of `sdobench view --bench ROOT`: a read-only
// view of an sdobench-bench results root. It never writes under the root and
// computes no measure: grades and lifecycle stages come from the experiment's
// results/ (graded by the pinned sdobench), the rest are recorded facts.
//
//	GET /api/bench                                          Status
//	GET /api/bench/events                                   SSE "status" (a Status) on every change
//	GET /api/bench/experiments/{exp}                        Experiment
//	GET /api/bench/experiments/{exp}/runs/{run}             RunDetail
//	GET /api/bench/experiments/{exp}/runs/{run}/transcript  Transcript (?file=, &limit=)
//	GET /api/bench/experiments/{exp}/runs/{run}/files/{path...}  a file (?download=1)
//	GET /api/bench/compare?exp=A&exp=B                      Comparison
//	GET /api/bench/faults?app=A                             FaultRuns: runs per catalog fault and template
//	GET /api/bench/runs?app=A&fault=ID | &template=NAME     RunList: those runs across experiments
package dash

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/bench"
)

// Server serves the Runs API over one results root.
type Server struct {
	Root bench.Root
	// Repo is the sdobench checkout whose packs name the catalog app of an experiment.
	Repo string
	// Tick is how often the event stream checks for changes (default 2 s).
	Tick time.Duration
}

// Handler returns the API handler (mounted at /api/bench).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/bench", s.handleStatus)
	mux.HandleFunc("GET /api/bench/events", s.handleEvents)
	mux.HandleFunc("GET /api/bench/experiments/{exp}", s.handleExperiment)
	mux.HandleFunc("GET /api/bench/experiments/{exp}/runs/{run}", s.handleRun)
	mux.HandleFunc("GET /api/bench/experiments/{exp}/runs/{run}/transcript", s.handleTranscript)
	mux.HandleFunc("GET /api/bench/experiments/{exp}/runs/{run}/files/{path...}", s.handleFile)
	mux.HandleFunc("GET /api/bench/compare", s.handleCompare)
	mux.HandleFunc("GET /api/bench/faults", s.handleFaultRuns)
	mux.HandleFunc("GET /api/bench/runs", s.handleRunList)
	mux.HandleFunc("/api/bench/", func(w http.ResponseWriter, r *http.Request) {
		apiError(w, 404, "no such endpoint: "+r.URL.Path)
	})
	return mux
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.status()
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	writeJSON(w, st)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		apiError(w, 500, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	tick := s.Tick
	if tick == 0 {
		tick = 2 * time.Second
	}
	last := ""
	keep := time.Now()
	for {
		if fp := s.fingerprint(); fp != last {
			last = fp
			if st, err := s.status(); err == nil {
				b, _ := json.Marshal(st)
				fmt.Fprintf(w, "event: status\ndata: %s\n\n", b)
				fl.Flush()
				keep = time.Now()
			}
		} else if time.Since(keep) > 20*time.Second {
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
			keep = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(tick):
		}
	}
}

// fingerprint changes when a status file does: lane files, host status,
// specs, waves and run results.
func (s *Server) fingerprint() string {
	h := fnv.New64a()
	add := func(p string) {
		if st, err := os.Stat(p); err == nil {
			fmt.Fprintf(h, "%s|%d|%d\n", p, st.Size(), st.ModTime().UnixNano())
		}
	}
	root := string(s.Root)
	for _, pat := range []string{"lanes/*.json", "specs/*", "*/waves.json", "*/spec.lock.yaml", "*/runs/*/run.json", "*/results/grades.json"} {
		ms, _ := filepath.Glob(filepath.Join(root, pat))
		for _, m := range ms {
			add(m)
		}
	}
	add(filepath.Join(root, "hosts.status.json"))
	return fmt.Sprintf("%x", h.Sum64())
}

// experiment loads exp after checking it is one of the root's experiments.
func (s *Server) experiment(name string) (*bench.Experiment, error) {
	names, err := s.Root.Experiments()
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if n == name {
			return s.Root.LoadExperiment(n)
		}
	}
	return nil, fmt.Errorf("no experiment %q", name)
}

// runOf checks that id is one of x's runs.
func runOf(x *bench.Experiment, id string) (bench.RunFile, error) {
	rf, ok := x.Runs[id]
	if !ok {
		return rf, fmt.Errorf("experiment %s has no run %q", x.Name, id)
	}
	return rf, nil
}

func (s *Server) handleExperiment(w http.ResponseWriter, r *http.Request) {
	x, err := s.experiment(r.PathValue("exp"))
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	e, err := s.experimentView(x)
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	writeJSON(w, e)
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	x, err := s.experiment(r.PathValue("exp"))
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	rf, err := runOf(x, r.PathValue("run"))
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	d, err := s.runDetail(x, rf)
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	writeJSON(w, d)
}

func (s *Server) handleTranscript(w http.ResponseWriter, r *http.Request) {
	x, err := s.experiment(r.PathValue("exp"))
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	rf, err := runOf(x, r.PathValue("run"))
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100000 {
		limit = 3000
	}
	t, err := s.transcript(x, rf, r.URL.Query().Get("file"), limit)
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	writeJSON(w, t)
}

func (s *Server) handleCompare(w http.ResponseWriter, r *http.Request) {
	names := r.URL.Query()["exp"]
	if len(names) < 2 {
		apiError(w, 400, "compare needs two or more ?exp=")
		return
	}
	var xs []*bench.Experiment
	for _, n := range names {
		x, err := s.experiment(n)
		if err != nil {
			apiError(w, 404, err.Error())
			return
		}
		xs = append(xs, x)
	}
	c, err := s.compare(xs)
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	writeJSON(w, c)
}

func (s *Server) status() (Status, error) {
	bs, err := bench.StatusOf(s.Root, "")
	if err != nil {
		return Status{}, err
	}
	st := Status{Schema: SchemaVersion, Root: string(s.Root), At: stamp(time.Now()), Experiments: []ExpStatus{},
		Hosts: []HostRow{}, Lanes: []LaneRow{}, Inflight: append([]string{}, bs.Inflight...)}
	for _, e := range bs.Experiments {
		st.Experiments = append(st.Experiments, expStatus(e))
	}
	for _, h := range bs.Hosts {
		hr := HostRow{Name: h.Name, Load5: h.Load5, MaxLoad5: h.MaxLoad5, Builds: h.Builds, MaxBuilds: h.MaxBuilds,
			Lanes: h.Lanes, Busy: h.Busy, Error: h.Error, Inflight: append([]string{}, h.Inflight...)}
		if !h.At.IsZero() {
			hr.At = stamp(h.At)
		}
		if h.Free > 0 {
			f := h.Free
			hr.Free = &f
		}
		if h.MinFree != "" {
			if b, err := bench.ParseSize(h.MinFree); err == nil {
				hr.MinFree = &b
			}
		}
		st.Hosts = append(st.Hosts, hr)
	}
	for _, l := range bs.Lanes {
		st.Lanes = append(st.Lanes, laneRow(l))
	}
	return st, nil
}

func expStatus(e bench.ExperimentStatus) ExpStatus {
	c := e.Counts
	out := ExpStatus{Name: e.Name, App: e.App, Operator: e.Operator, State: e.State, Wave: e.Wave, Queued: c.Queued,
		Running: c.Running, Done: c.Done, Invalid: c.Invalid, Dropped: c.Dropped, Reasons: []string{}, SpecErr: e.SpecErr,
		Error: e.Error}
	for r, n := range c.Reasons {
		out.Reasons = append(out.Reasons, fmt.Sprintf("%d %s", n, r))
	}
	sort.Strings(out.Reasons)
	return out
}

// display names what a lane is doing, from its state and its step's phase.
func display(l bench.LaneFile) string {
	switch l.State {
	case bench.LaneFree, bench.LaneReady:
		return "idle"
	case bench.LaneDown:
		return "down"
	case bench.LaneBuilding:
		return "building"
	}
	if l.Step == nil || l.Step.Phase == nil {
		return l.State
	}
	switch l.Step.Phase.Name {
	case bench.PhaseGate:
		return "gating"
	case bench.PhaseWindow:
		return "in run"
	case bench.PhaseUndo:
		return "undoing"
	case bench.PhaseSettle:
		return "settling"
	case "collect":
		return "collecting"
	case bench.PhaseSafety, bench.PhaseResidue, bench.PhaseRecover:
		return "cleaning up"
	}
	return l.State
}

func laneRow(l bench.LaneFile) LaneRow {
	out := LaneRow{Lane: l.Lane, Host: l.Host, State: l.State, Display: display(l), Since: stamp(l.Since),
		Experiment: l.Experiment, Position: l.Position, Attempt: l.Attempt, Reason: l.Reason, Gone: l.Gone}
	if l.Seq != nil {
		out.Fault, out.Sequence = l.Seq.Fault, l.Seq.Q
	}
	if l.Step != nil {
		out.Step, out.StepSince, out.RunID = l.Step.Kind, stamp(l.Step.Started), l.Step.RunID
		if l.Step.Run != nil && out.Fault == "" {
			out.Fault = l.Step.Run.Fault
		}
		if p := l.Step.Phase; p != nil {
			out.Phase, out.PhaseSince = p.Name, stamp(p.Since)
		}
	}
	return out
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func apiError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

// slash cleans a relative path to slash form.
func slash(p string) string { return strings.TrimPrefix(filepath.ToSlash(filepath.Clean(p)), "./") }
