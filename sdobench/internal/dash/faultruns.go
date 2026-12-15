package dash

import (
	"net/http"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/bench"
)

// templateOf is the template of an instance ID (template@target[?params]);
// "" for an ID that is no instance, such as the `healthy` run.
func templateOf(fault string) string {
	t, _, ok := strings.Cut(fault, "@")
	if !ok {
		return ""
	}
	return t
}

// counted says whether a run of fault with this status is a run of a catalog
// fault: it ran (not dropped) and it injected something.
func counted(fault, status string) bool {
	return status != bench.StatusDropped && templateOf(fault) != ""
}

// appExperiments are the root's experiments whose pack is the catalog app.
func (s *Server) appExperiments(app string) ([]*bench.Experiment, error) {
	names, err := s.Root.Experiments()
	if err != nil {
		return nil, err
	}
	var out []*bench.Experiment
	for _, n := range names {
		x, err := s.Root.LoadExperiment(n)
		if err != nil {
			continue
		}
		if s.catalogApp(x.Measured()) == app {
			out = append(out, x)
		}
	}
	return out, nil
}

func (s *Server) handleFaultRuns(w http.ResponseWriter, r *http.Request) {
	app := r.URL.Query().Get("app")
	if app == "" {
		apiError(w, 400, "faults needs ?app=")
		return
	}
	xs, err := s.appExperiments(app)
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	fr := FaultRuns{Schema: SchemaVersion, App: app, Faults: map[string]int{}, Templates: map[string]int{}}
	for _, x := range xs {
		for _, rf := range x.Runs {
			if counted(rf.Fault, rf.Status) {
				fr.Faults[rf.Fault]++
				fr.Templates[templateOf(rf.Fault)]++
			}
		}
	}
	writeJSON(w, fr)
}

func (s *Server) handleRunList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	app, fault, tmpl := q.Get("app"), q.Get("fault"), q.Get("template")
	if app == "" || (fault == "") == (tmpl == "") {
		apiError(w, 400, "runs needs ?app= and one of ?fault= or ?template=")
		return
	}
	xs, err := s.appExperiments(app)
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	l := RunList{Schema: SchemaVersion, App: app, Fault: fault, Template: tmpl, Runs: []ListedRun{}}
	for _, x := range xs {
		ev, err := s.experimentView(x)
		if err != nil {
			apiError(w, 500, err.Error())
			return
		}
		for _, row := range ev.Runs {
			if !counted(row.Fault, row.Status) {
				continue
			}
			if (fault != "" && row.Fault == fault) || (tmpl != "" && templateOf(row.Fault) == tmpl) {
				l.Runs = append(l.Runs, ListedRun{Experiment: x.Name, Run: row})
			}
		}
	}
	writeJSON(w, l)
}
