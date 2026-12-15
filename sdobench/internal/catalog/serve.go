package catalog

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Server serves the viewer and a small JSON API computed from the working
// tree on each request:
//
//	GET /api/apps                   AppList: the packs under Packs
//	GET /api/apps/<app>/catalog     Bundle: one app's catalog (schema in the payload)
//	GET /api/events                 server-sent events, when Watch: "change" on a file change
//	anything else                   the viewer page (it routes in the browser)
//
// A new view is one more endpoint here and one more route in viewer/src/App.svelte.
type Server struct {
	// Repo is the repository root. Its templates/ and composites/ directories
	// are read from disk (so edits show); when they are missing the embedded
	// generic entries are used.
	Repo string
	// Packs is the directory of app packs (default Repo/examples).
	Packs string
	// Results is an optional results directory. Noop runs in a runs.jsonl
	// whose path names the app give measured impact; "" or a missing
	// directory means none.
	Results string
	// Watch makes the server poll the inputs and push "change" events.
	Watch bool

	mu    sync.Mutex // the template and composite registries are process-wide
	cache map[string]cached
	subs  map[chan struct{}]bool
	once  sync.Once
}

type cached struct {
	fp   string
	body []byte
}

func (s *Server) packsDir() string {
	if s.Packs != "" {
		return s.Packs
	}
	return filepath.Join(s.Repo, "examples")
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/apps", s.handleApps)
	mux.HandleFunc("GET /api/apps/{app}/catalog", s.handleCatalog)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { apiError(w, 404, "no such endpoint: "+r.URL.Path) })
	mux.HandleFunc("/", s.handlePage)
	return mux
}

// StartWatch begins polling for file changes (a no-op unless Watch is set).
func (s *Server) StartWatch() {
	if !s.Watch {
		return
	}
	s.once.Do(func() {
		go func() {
			last := s.fingerprint("")
			for range time.Tick(time.Second) {
				if fp := s.fingerprint(""); fp != last {
					last = fp
					s.mu.Lock()
					for c := range s.subs {
						select {
						case c <- struct{}{}:
						default:
						}
					}
					s.mu.Unlock()
				}
			}
		}()
	})
}

func (s *Server) handlePage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if strings.Contains(path.Base(r.URL.Path), ".") { // a file the page does not have, not a route
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(viewerHTML)
}

func (s *Server) handleApps(w http.ResponseWriter, r *http.Request) {
	list, err := s.apps()
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	writeJSON(w, r, AppList{Schema: SchemaVersion, Watch: s.Watch, Apps: list})
}

func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("app")
	dir, err := s.packDir(name)
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	fp := s.fingerprint(dir)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cache[name]
	if !ok || c.fp != fp {
		b, err := s.build(name, dir)
		if err != nil {
			apiError(w, 500, err.Error())
			return
		}
		body, err := json.Marshal(b)
		if err != nil {
			apiError(w, 500, err.Error())
			return
		}
		if s.cache == nil {
			s.cache = map[string]cached{}
		}
		c = cached{fp: fp, body: body}
		s.cache[name] = c
	}
	writeBody(w, r, c.body)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !s.Watch || !ok {
		apiError(w, 404, "the server was not started with --watch")
		return
	}
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	if s.subs == nil {
		s.subs = map[chan struct{}]bool{}
	}
	s.subs[ch] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fmt.Fprint(w, ": watching\n\n")
	fl.Flush()
	for {
		select {
		case <-ch:
			fmt.Fprint(w, "event: change\ndata: {}\n\n")
			fl.Flush()
		case <-time.After(20 * time.Second):
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// packs returns app name -> pack directory.
func (s *Server) packs() (map[string]string, error) {
	ents, err := os.ReadDir(s.packsDir())
	if err != nil {
		return nil, fmt.Errorf("no app packs: %w (run from the repository root or pass --repo)", err)
	}
	out := map[string]string{}
	for _, e := range ents {
		dir := filepath.Join(s.packsDir(), e.Name())
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "app.yaml")); err != nil {
			continue
		}
		name := e.Name()
		if p, err := apppack.Load(dir); err == nil {
			name = p.Name
		} // a broken pack is listed under its directory name; its catalog request says what is wrong
		out[name] = dir
	}
	return out, nil
}

func (s *Server) packDir(name string) (string, error) {
	ps, err := s.packs()
	if err != nil {
		return "", err
	}
	dir, ok := ps[name]
	if !ok {
		return "", fmt.Errorf("no app pack %q", name)
	}
	return dir, nil
}

func (s *Server) apps() ([]AppInfo, error) {
	ps, err := s.packs()
	if err != nil {
		return nil, err
	}
	out := []AppInfo{}
	for name, dir := range ps {
		info := AppInfo{Name: name}
		if m, err := targets.LoadSnapshot(filepath.Join(dir, targets.SnapshotFile)); err == nil {
			info.Snapshot, info.Namespace, info.Targets = true, m.Namespace, len(m.Targets)
			info.DiscoveredAt = m.GeneratedAt.UTC().Format(time.RFC3339)
		}
		if p, err := apppack.Load(dir); err != nil {
			info.Error = err.Error()
		} else if sp, err := journey.LoadSpec(p.JourneysPath); err == nil {
			info.Journeys = len(sp.Journeys)
		} else {
			info.Error = err.Error()
		}
		for _, sub := range []string{"faults", "composites"} {
			es, _ := os.ReadDir(filepath.Join(dir, sub))
			for _, e := range es {
				if ext := filepath.Ext(e.Name()); !e.IsDir() && (ext == ".yaml" || ext == ".yml" || ext == ".json") {
					info.Specific++
				}
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// build computes one app's bundle from the working tree. The caller holds s.mu.
func (s *Server) build(name, dir string) (*Bundle, error) {
	var tfs, cfs fs.FS
	if st, err := os.Stat(filepath.Join(s.Repo, "templates")); err == nil && st.IsDir() {
		tfs = os.DirFS(filepath.Join(s.Repo, "templates"))
	}
	if st, err := os.Stat(filepath.Join(s.Repo, "composites")); err == nil && st.IsDir() {
		cfs = os.DirFS(filepath.Join(s.Repo, "composites"))
	}
	if err := template.Reset(tfs); err != nil {
		return nil, fmt.Errorf("generic templates: %w", err)
	}
	if err := composite.Reset(cfs); err != nil {
		return nil, fmt.Errorf("generic composites: %w", err)
	}
	pack, err := apppack.Load(dir)
	if err != nil {
		return nil, err
	}
	if err := template.LoadPack(dir, pack.Name); err != nil {
		return nil, err
	}
	if err := composite.LoadPack(dir, pack.Name); err != nil {
		return nil, err
	}
	spec, err := journey.LoadSpec(pack.JourneysPath)
	if err != nil {
		return nil, err
	}
	in := Input{App: pack.Name, Journeys: spec, EntryService: pack.Entry.Service, Entries: template.All(),
		Composites: composite.All(), Seed: 1, Now: time.Now()}
	if m, err := targets.LoadSnapshot(filepath.Join(dir, targets.SnapshotFile)); err == nil {
		in.Map = m
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	for _, f := range s.runFiles(name) {
		if rs, err := run.ReadRecords(f); err == nil {
			in.Runs = append(in.Runs, rs...)
		}
	}
	return Build(in)
}

// runFiles lists the runs.jsonl files under Results whose path names the app.
func (s *Server) runFiles(app string) []string {
	if s.Results == "" {
		return nil
	}
	var out []string
	_ = filepath.WalkDir(s.Results, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if rel, _ := filepath.Rel(s.Results, p); d.IsDir() && strings.Count(rel, string(filepath.Separator)) >= 3 {
			return filepath.SkipDir
		}
		if !d.IsDir() && d.Name() == "runs.jsonl" && strings.Contains(p[len(s.Results):], app) {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// fingerprint hashes the names, sizes and modification times of every input
// of an app's catalog (of all apps when dir is empty): it changes when a
// template, fault, composite, journey, snapshot or run file does.
func (s *Server) fingerprint(dir string) string {
	h := fnv.New64a()
	add := func(p string) {
		_ = filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if info, err := d.Info(); err == nil {
				fmt.Fprintf(h, "%s|%d|%d\n", q, info.Size(), info.ModTime().UnixNano())
			}
			return nil
		})
	}
	add(filepath.Join(s.Repo, "templates"))
	add(filepath.Join(s.Repo, "composites"))
	packs := []string{dir}
	if dir == "" {
		packs = nil
		if es, err := os.ReadDir(s.packsDir()); err == nil {
			for _, e := range es {
				packs = append(packs, filepath.Join(s.packsDir(), e.Name()))
			}
		}
	}
	for _, p := range packs {
		for _, sub := range []string{"faults", "composites", "journeys.yaml", "app.yaml", targets.SnapshotFile} {
			add(filepath.Join(p, sub))
		}
	}
	app := ""
	if p, err := apppack.Load(dir); dir != "" && err == nil {
		app = p.Name
	}
	for _, f := range s.runFiles(app) { // app "" names every app's run files
		add(f)
	}
	return fmt.Sprintf("%x", h.Sum64())
}

func apiError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, r *http.Request, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	writeBody(w, r, b)
}

func writeBody(w http.ResponseWriter, r *http.Request, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = zw.Write(b)
		_ = zw.Close()
		return
	}
	_, _ = w.Write(b)
}
