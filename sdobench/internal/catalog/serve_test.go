package catalog

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

const secretCanary = "CANARY-s3cr3t-value-9f2c"

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const journeysYAML = `rate: 5
journeys:
  - name: browse
    request: {method: GET, path: /}
    expect: {status: [200]}
`

// pack writes a minimal synthetic app pack under repo/examples/<name>.
func pack(t *testing.T, repo, name string) string {
	t.Helper()
	dir := filepath.Join(repo, "examples", name)
	write(t, filepath.Join(dir, "app.yaml"), "name: "+name+"\nup: ./up.sh\ndown: ./down.sh\nentry:\n  service: web\n  port: 80\njourneys: journeys.yaml\n")
	for _, f := range []string{"up.sh", "down.sh"} {
		write(t, filepath.Join(dir, f), "#!/bin/sh\n")
		if err := os.Chmod(filepath.Join(dir, f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(dir, "journeys.yaml"), journeysYAML)
	return dir
}

// leakySnapshot is a raw map (as discovery writes it) with a Secret-derived
// value in every attribute that can hold one.
func leakySnapshot(t *testing.T, dir string) {
	t.Helper()
	m := synthetic()
	m.Targets[len(m.Targets)-1].Attrs["wrong_value"] = "postgres://u:" + secretCanary + "@nohost:5432/x"
	m.Targets[len(m.Targets)-1].Attrs["value_json"] = `"` + secretCanary + `"`
	m.Targets[len(m.Targets)-1].Attrs["db_password"] = secretCanary
	b, _ := json.Marshal(m)
	write(t, filepath.Join(dir, targets.SnapshotFile), string(b))
}

func get(t *testing.T, srv *httptest.Server, path string) (int, []byte) {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestAPI(t *testing.T) {
	repo := t.TempDir()
	leakySnapshot(t, pack(t, repo, "withmap"))
	pack(t, repo, "bare")
	write(t, filepath.Join(repo, "examples", "notapack", "README.md"), "x")
	write(t, filepath.Join(repo, "examples", "broken", "app.yaml"), "name: broken\n")
	s := &Server{Repo: repo}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	code, body := get(t, srv, "/api/apps")
	var apps AppList
	if code != 200 || json.Unmarshal(body, &apps) != nil {
		t.Fatalf("GET /api/apps: %d %s", code, body)
	}
	if apps.Schema != SchemaVersion || apps.Watch || len(apps.Apps) != 3 {
		t.Fatalf("apps: %+v", apps)
	}
	by := map[string]AppInfo{}
	for _, a := range apps.Apps {
		by[a.Name] = a
	}
	if a := by["withmap"]; !a.Snapshot || a.Targets == 0 || a.Journeys != 1 {
		t.Errorf("withmap: %+v", a)
	}
	if a := by["broken"]; a.Error == "" {
		t.Errorf("a pack that does not load must say why: %+v", a)
	}
	if code, body := get(t, srv, "/api/apps/broken/catalog"); code != 500 || !strings.Contains(string(body), "entry") {
		t.Errorf("broken pack catalog: %d %s", code, body)
	}
	if a := by["bare"]; a.Snapshot || a.Targets != 0 || a.Journeys != 1 {
		t.Errorf("bare: %+v", a)
	}

	// An app with a snapshot: schema, graph, faults, and no value.
	code, body = get(t, srv, "/api/apps/withmap/catalog")
	if code != 200 {
		t.Fatalf("catalog: %d %s", code, body)
	}
	if strings.Contains(string(body), secretCanary) {
		t.Fatal("a Secret-derived value reached the API")
	}
	var b Bundle
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	if b.Schema != SchemaVersion || b.App != "withmap" || !b.Source.Snapshot || len(b.Graph.Nodes) == 0 || len(b.Faults) == 0 || len(b.Templates) == 0 {
		t.Fatalf("bundle: schema %d app %s source %+v nodes %d faults %d templates %d", b.Schema, b.App, b.Source, len(b.Graph.Nodes), len(b.Faults), len(b.Templates))
	}
	assertNoNulls(t, body)
	for _, f := range b.Faults {
		if f.Why == "" || f.Family == "" {
			t.Errorf("fault %s: why %q family %q", f.ID, f.Why, f.Family)
		}
	}
	for _, tp := range b.Templates {
		if tp.Why == "" {
			t.Errorf("template %s has no why", tp.Name)
		}
	}

	// An app without a snapshot: templates and composites, no graph.
	code, body = get(t, srv, "/api/apps/bare/catalog")
	if code != 200 {
		t.Fatalf("catalog: %d %s", code, body)
	}
	b = Bundle{}
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	if b.Source.Snapshot || len(b.Graph.Nodes) != 0 || len(b.Faults) != 0 || len(b.Templates) < 50 || len(b.Composites) == 0 || len(b.Gaps) == 0 {
		t.Fatalf("bare bundle: source %+v nodes %d faults %d templates %d composites %d gaps %v", b.Source, len(b.Graph.Nodes), len(b.Faults), len(b.Templates), len(b.Composites), b.Gaps)
	}
	assertNoNulls(t, body)

	if code, _ := get(t, srv, "/api/apps/nope/catalog"); code != 404 {
		t.Errorf("unknown app: %d", code)
	}
	if code, _ := get(t, srv, "/api/nothing"); code != 404 {
		t.Errorf("unknown endpoint: %d", code)
	}
	if code, _ := get(t, srv, "/api/events"); code != 404 {
		t.Errorf("events without --watch: %d", code)
	}
}

// assertNoNulls fails on a JSON null: the viewer types say arrays and objects.
func assertNoNulls(t *testing.T, body []byte) {
	t.Helper()
	var v any
	_ = json.Unmarshal(body, &v)
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case nil:
			t.Errorf("null at %s", path)
		case map[string]any:
			for k, e := range x {
				walk(path+"."+k, e)
			}
		case []any:
			for i, e := range x {
				if i < 3 {
					walk(path+"[]", e)
				}
			}
		}
	}
	walk("", v)
}

// The viewer is a single page that routes in the browser: every path that is
// not the API and not a file gets the page.
func TestPageRoutes(t *testing.T) {
	srv := httptest.NewServer((&Server{Repo: t.TempDir()}).Handler())
	defer srv.Close()
	for _, p := range []string{"/", "/app/x/catalog", "/app/x/catalog?foo=1"} {
		code, body := get(t, srv, p)
		if code != 200 || !strings.Contains(string(body), "<div id=\"app\">") {
			t.Errorf("%s: %d, not the page", p, code)
		}
	}
	if code, _ := get(t, srv, "/missing.js"); code != 404 {
		t.Errorf("a missing file must be 404, got %d", code)
	}
	resp, _ := http.Post(srv.URL+"/", "text/plain", nil)
	if resp.StatusCode != 405 {
		t.Errorf("POST /: %d", resp.StatusCode)
	}
}

// The catalog is computed from the working tree on each request: editing a
// pack file and asking again shows the change.
func TestLiveFromWorkingTree(t *testing.T) {
	repo := t.TempDir()
	dir := pack(t, repo, "live")
	srv := httptest.NewServer((&Server{Repo: repo}).Handler())
	defer srv.Close()
	names := func() []string {
		_, body := get(t, srv, "/api/apps/live/catalog")
		var b Bundle
		if err := json.Unmarshal(body, &b); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		var out []string
		for _, j := range b.Journeys {
			out = append(out, j.Name)
		}
		return out
	}
	if got := names(); len(got) != 1 || got[0] != "browse" {
		t.Fatalf("journeys: %v", got)
	}
	time.Sleep(10 * time.Millisecond)
	write(t, filepath.Join(dir, "journeys.yaml"), journeysYAML+"  - name: search\n    request: {method: GET, path: /s}\n    expect: {status: [200]}\n")
	if got := names(); len(got) != 2 {
		t.Fatalf("after the edit: %v", got)
	}

	// A fault of the pack shows up as an app-specific template, and only in this app.
	generic, _ := os.ReadFile(filepath.Join("..", "..", "templates", "process-cpu-starved.yaml"))
	write(t, filepath.Join(dir, "faults", "live-cpu.yaml"), strings.Replace(string(generic), "name: process-cpu-starved", "name: live-cpu", 1))
	pack(t, repo, "other")
	_, body := get(t, srv, "/api/apps/live/catalog")
	var b Bundle
	_ = json.Unmarshal(body, &b)
	found := false
	for _, tm := range b.Templates {
		found = found || (tm.Name == "live-cpu" && tm.Specific)
	}
	if !found {
		t.Error("the pack's own fault is not in its catalog")
	}
	_, body = get(t, srv, "/api/apps/other/catalog")
	if strings.Contains(string(body), "live-cpu") {
		t.Error("another app's fault leaked into this catalog")
	}
}

// Noop runs under Results whose path names the app give measured impact.
func TestResultsAreOptional(t *testing.T) {
	repo := t.TempDir()
	leakySnapshot(t, pack(t, repo, "withmap"))
	srv := httptest.NewServer((&Server{Repo: repo, Results: filepath.Join(repo, "results-missing")}).Handler())
	defer srv.Close()
	if code, _ := get(t, srv, "/api/apps/withmap/catalog"); code != 200 {
		t.Fatalf("a missing results directory must not fail the catalog: %d", code)
	}
}

func TestWatchSendsChange(t *testing.T) {
	repo := t.TempDir()
	dir := pack(t, repo, "w")
	s := &Server{Repo: repo, Watch: true}
	s.StartWatch()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 512)
		var all string
		for {
			n, err := resp.Body.Read(buf)
			all += string(buf[:n])
			if strings.Contains(all, "event: change") || err != nil {
				got <- all
				return
			}
		}
	}()
	time.Sleep(1500 * time.Millisecond)
	write(t, filepath.Join(dir, "journeys.yaml"), journeysYAML+"# edited\n")
	select {
	case all := <-got:
		if !strings.Contains(all, "event: change") {
			t.Fatalf("stream ended with %q", all)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("no change event after a file edit")
	}
}

func TestMeasuredImpactFromResults(t *testing.T) {
	repo := t.TempDir()
	leakySnapshot(t, pack(t, repo, "withmap"))
	pack(t, repo, "elsewhere")
	res := filepath.Join(repo, "results")
	s := &Server{Repo: repo, Results: res}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	_, body := get(t, srv, "/api/apps/withmap/catalog")
	var b Bundle
	_ = json.Unmarshal(body, &b)
	if len(b.Faults) == 0 {
		t.Fatal("no faults")
	}
	id := b.Faults[0].ID
	rec, _ := json.Marshal(map[string]any{"fault": id, "operator": "noop", "valid": true, "window": map[string]any{"BadSeconds": 7, "ErrorRate": 0.5}})
	write(t, filepath.Join(res, "withmap-run", "runs.jsonl"), string(rec)+"\n")
	_, body = get(t, srv, "/api/apps/withmap/catalog")
	b = Bundle{}
	_ = json.Unmarshal(body, &b)
	var f *Fault
	for i := range b.Faults {
		if b.Faults[i].ID == id {
			f = &b.Faults[i]
		}
	}
	if f == nil || f.Impact == nil || f.Impact.BadSecondsMean != 7 || b.Source.Runs != 1 {
		t.Fatalf("measured impact missing after a run file appeared: %+v runs %d", f, b.Source.Runs)
	}
	_, body = get(t, srv, "/api/apps/elsewhere/catalog")
	if strings.Contains(string(body), `"bad_seconds_mean"`) {
		t.Error("another app's runs leaked in")
	}
}
