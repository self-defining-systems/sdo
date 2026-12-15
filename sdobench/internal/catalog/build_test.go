package catalog

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// synthetic is a tiny made-up app: an external Service in front of web,
// which calls db (a store). The config target's value comes from a Secret.
func synthetic() *targets.Map {
	tg := func(id, kind string, attrs map[string]any) targets.Target {
		return targets.Target{ID: id, Kind: kind, Attrs: attrs}
	}
	return &targets.Map{Namespace: "ns1", GeneratedAt: time.Unix(0, 0), Samples: 3, Targets: []targets.Target{
		tg("entry:svc/web", targets.KindEntry, map[string]any{"external": true, "workloads": []any{"deploy/web"}}),
		tg("process:deploy/web/web", targets.KindProcess, map[string]any{"workload": "deploy/web", "container": "web", "replicas": 2.0}),
		tg("process:deploy/db/db", targets.KindProcess, map[string]any{"workload": "deploy/db", "container": "db", "holds_data": true}),
		tg("dependency:deploy/db:5432", targets.KindDependency, map[string]any{"workload": "deploy/db", "kind": "postgres", "port": 5432.0, "client_workloads": []any{"deploy/web"}}),
		tg("link:web->db:5432", targets.KindLink, map[string]any{"client": "deploy/web", "dest_workload": "deploy/db", "port": 5432.0, "dest_protocol": "postgres"}),
		tg("config:deploy/web/web/DB_URL", targets.KindConfig, map[string]any{"workload": "deploy/web", "container": "web", "name": "DB_URL",
			"source": "secret/db#url", "via": "env", "looks_like": "address", "wrong_value": "postgres://u:synthetic-secret@nohost:5432/x"}),
	}}
}

func build(t *testing.T, runs []run.Record) *Bundle {
	t.Helper()
	spec := &journey.Spec{Journeys: []journey.Journey{{Name: "browse", Request: journey.Request{Method: "GET", Path: "/"}}}}
	b, err := Build(Input{App: "synthetic", Map: synthetic(), Journeys: spec, EntryService: "web",
		Entries: template.All(), Composites: composite.All(), Runs: runs, Now: time.Unix(0, 0)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGraphFromTargets(t *testing.T) {
	b := build(t, nil)
	kinds := map[string]string{}
	for _, n := range b.Graph.Nodes {
		kinds[n.ID] = n.Kind
	}
	want := map[string]string{"users": NodeUsers, "svc/web": NodeService, "deploy/web": NodeWorkload, "deploy/db": NodeStore}
	for id, k := range want {
		if kinds[id] != k {
			t.Errorf("node %s: kind %q, want %q (all: %v)", id, kinds[id], k, kinds)
		}
	}
	var calls []Edge
	for _, e := range b.Graph.Edges {
		if e.Kind == EdgeCalls {
			calls = append(calls, e)
		}
	}
	if len(calls) != 1 || calls[0].From != "deploy/web" || calls[0].To != "deploy/db" || calls[0].Target != "link:web->db:5432" {
		t.Errorf("calls edges (dependency and link must merge): %+v", calls)
	}
}

func TestEveryFaultSitsOnTheGraph(t *testing.T) {
	b := build(t, nil)
	nodes := map[string]bool{}
	for _, n := range b.Graph.Nodes {
		nodes[n.ID] = true
	}
	edges := map[string]bool{}
	for _, e := range b.Graph.Edges {
		edges[e.ID] = true
	}
	if len(b.Faults) == 0 {
		t.Fatal("no faults")
	}
	ids := map[string]bool{}
	for _, f := range b.Faults {
		ids[f.ID] = true
		if len(f.Nodes) == 0 {
			t.Errorf("%s: on no node", f.ID)
		}
		for _, n := range f.Nodes {
			if !nodes[n] {
				t.Errorf("%s: unknown node %s", f.ID, n)
			}
		}
		for _, e := range f.Edges {
			if !edges[e] {
				t.Errorf("%s: unknown edge %s", f.ID, e)
			}
		}
	}
	for _, tm := range b.Templates {
		for _, id := range tm.Faults {
			if !ids[id] {
				t.Errorf("template %s names missing fault %s", tm.Name, id)
			}
		}
	}
	for _, c := range b.Composites {
		for _, m := range c.Members {
			if !ids[m.Fault] {
				t.Errorf("composite %s member %s names missing fault %s", c.Name, m.Name, m.Fault)
			}
		}
	}
}

func TestSecretValuesNeverReachTheBundle(t *testing.T) {
	b := build(t, nil)
	data, _ := json.Marshal(b)
	if strings.Contains(string(data), "synthetic-secret") {
		t.Fatal("a value derived from a Secret is in the bundle")
	}
	found := false
	for _, f := range b.Faults {
		if f.Target == "config:deploy/web/web/DB_URL" {
			found = true
		}
	}
	if !found {
		t.Fatal("no fault on the secret-sourced config target: the test does not exercise redaction")
	}
}

func TestImpactFromNoopRuns(t *testing.T) {
	id := "dependency-delay@dependency:deploy/db:5432"
	rec := func(op, kind string) run.Record {
		return run.Record{Fault: id, Operator: op, Kind: kind, Valid: true}
	}
	rs := []run.Record{rec("noop", ""), rec("noop", ""), rec("rollback", ""), rec("noop", run.KindScreen)}
	rs[0].Window.BadSeconds, rs[1].Window.BadSeconds, rs[3].Window.BadSeconds = 10, 20, 99
	b := build(t, rs)
	i := slices.IndexFunc(b.Faults, func(f Fault) bool { return f.ID == id })
	if i < 0 {
		t.Fatalf("no fault %s", id)
	}
	im := b.Faults[i].Impact
	if im == nil || im.Runs != 2 || im.BadSecondsMean != 15 || im.BadSecondsMin != 10 || im.BadSecondsMax != 20 || im.Screen {
		t.Fatalf("impact %+v: want 2 noop runs, mean 15, screening and other operators left out", im)
	}
}

func TestEntryFaultHitsEveryJourney(t *testing.T) {
	b := build(t, nil)
	for _, f := range b.Faults {
		if f.Target == "entry:svc/web" && (f.Journeys.Basis != "entry" || len(f.Journeys.Names) != 1) {
			t.Errorf("%s: journeys %+v, want every journey", f.ID, f.Journeys)
		}
		if f.Target == "link:web->db:5432" && f.Journeys.Basis != "unknown" {
			t.Errorf("%s: journeys %+v, want unknown", f.ID, f.Journeys)
		}
	}
}

func TestHTMLInlinesTheBundleSafely(t *testing.T) {
	b := build(t, nil)
	b.Faults[0].Description = "</script><script>alert(1)</script>"
	page, err := HTML(b)
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	if strings.Contains(s, placeholder) || !strings.Contains(s, `"app":"synthetic"`) {
		t.Fatal("bundle not inlined")
	}
	if strings.Contains(s, "</script><script>alert") {
		t.Fatal("bundle text closes the script element")
	}
}

func TestJourneyPathShowsWhatAFlowSendsFirst(t *testing.T) {
	in := Input{Journeys: &journey.Spec{Journeys: []journey.Journey{
		{Name: "browse", Request: journey.Request{Method: "GET", Path: "/"}},
		{Name: "order", Request: journey.Request{Method: "POST", Path: "/orders"},
			Before: []journey.Prep{{Name: "fill", Request: journey.Request{Method: "POST", Path: "/cart"}}}},
	}}}
	js := journeysOf(in, "svc/web")
	if js[0].Path != "/" || js[1].Path != "/orders (after POST /cart)" {
		t.Fatalf("%+v", js)
	}
}
