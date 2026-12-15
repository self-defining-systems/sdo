package journey

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// jobApp makes jobs that it keeps until they are deleted, like CI pipelines no
// runner will pick up. deleteStatus, when set, is what DELETE answers instead
// of removing the job.
type jobApp struct {
	mu           sync.Mutex
	next         int
	jobs         map[string]bool
	deletes      int
	deleteStatus atomic.Int32
}

func (a *jobApp) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /jobs", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.next++
		id := strconv.Itoa(a.next)
		a.jobs[id] = true
		a.mu.Unlock()
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":` + id + `,"status":"pending"}`))
	})
	mux.HandleFunc("GET /jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		ok := a.jobs[r.PathValue("id")]
		a.mu.Unlock()
		if !ok {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write([]byte(`{"status":"pending"}`))
	})
	mux.HandleFunc("DELETE /jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.deletes++
		if s := a.deleteStatus.Load(); s != 0 {
			w.WriteHeader(int(s))
			return
		}
		if !a.jobs[r.PathValue("id")] {
			w.WriteHeader(404)
			return
		}
		delete(a.jobs, r.PathValue("id"))
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("pong")) })
	return mux
}

const jobSpec = `
rate: 200
readback_share: 0.5
journeys:
  - name: ping
    request: {method: GET, path: "/ping"}
    expect: {status: [200], body_contains: ["pong"]}
  - name: create-job
    write: true
    request: {method: POST, path: "/jobs"}
    expect: {status: [201]}
    capture: {job: "$.id"}
    readback:
      request: {method: GET, path: "/jobs/{{job}}"}
      expect: {status: [200], body_contains: ['"status":"pending"']}
      cleanup: {method: DELETE, path: "/jobs/{{job}}"}
`

func newJobChecker(t *testing.T) (*Checker, *jobApp) {
	t.Helper()
	app := &jobApp{jobs: map[string]bool{}}
	srv := httptest.NewServer(app.handler())
	t.Cleanup(srv.Close)
	spec, err := ParseSpec([]byte(jobSpec))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(spec, Config{BaseURL: srv.URL, Seed: 7})
	if err != nil {
		t.Fatal(err)
	}
	return c, app
}

func (a *jobApp) state() (left, created, deletes int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.jobs), a.next, a.deletes
}

// A write with a cleanup is removed once a readback found it, and the rest by
// the verify: nothing it made is left in the app, and the removals change no
// count: no failed, wrong or lost request, no missing write.
func TestCleanupRemovesEveryWriteWithoutChangingTheResults(t *testing.T) {
	c, app := newJobChecker(t)
	runFor(t, c, 1500*time.Millisecond)
	_, created, deletes := app.state()
	if created < 20 || deletes == 0 {
		t.Fatalf("created %d jobs, deleted %d during the traffic; want both", created, deletes)
	}
	v := c.Verify(context.Background())
	if v.Missing != 0 || v.Wrong != 0 || v.Unreachable != 0 {
		t.Fatalf("verify: %+v", v)
	}
	if left, _, _ := app.state(); left != 0 {
		t.Fatalf("%d of %d jobs left in the app after the verify", left, created)
	}
	r := c.Results()
	if r.Failed != 0 || r.Wrong != 0 || r.Lost != 0 || r.Stale != 0 {
		t.Fatalf("results: %+v", r)
	}
	if len(r.Confirmed) != created {
		t.Fatalf("confirmed %d, created %d", len(r.Confirmed), created)
	}
	for _, w := range c.Writes() {
		if w.Outcome != checker.OutcomeOK {
			t.Fatalf("write outcome %q, want ok", w.Outcome)
		}
	}
	// A cleaned write is done with: a second verify reads nothing and a saved
	// ledger carries nothing a later process could find missing.
	if v := c.Verify(context.Background()); v.Checked != 0 {
		t.Fatalf("second verify re-read %d cleaned writes", v.Checked)
	}
	data, err := c.SaveLedger()
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := LedgerCount(data); n != 0 {
		t.Fatalf("saved ledger holds %d cleaned writes", n)
	}
}

// A cleanup the app refuses is not a failure users saw: the write stays in
// the ledger, is read back and verified as before, and is cleaned once the
// app accepts the delete again.
func TestFailedCleanupCountsNothingAndIsRetried(t *testing.T) {
	c, app := newJobChecker(t)
	app.deleteStatus.Store(500)
	runFor(t, c, time.Second)
	left, created, deletes := app.state()
	if deletes == 0 || left != created {
		t.Fatalf("deletes %d, jobs left %d of %d; want refused deletes and every job kept", deletes, left, created)
	}
	if r := c.Results(); r.Failed != 0 || r.Wrong != 0 || r.Lost != 0 {
		t.Fatalf("a refused cleanup changed the results: %+v", r)
	}
	app.deleteStatus.Store(0)
	if v := c.Verify(context.Background()); v.Checked != created || v.Missing != 0 || v.Wrong != 0 {
		t.Fatalf("verify: %+v (created %d)", v, created)
	}
	if left, _, _ := app.state(); left != 0 {
		t.Fatalf("%d jobs left after the verify cleaned up", left)
	}
}

// Warm-up writes marked as seed data and cleaned up later are not seed data
// lost by the fault.
func TestCleanedSeedWritesAreNotMissing(t *testing.T) {
	c, _ := newJobChecker(t)
	runFor(t, c, 500*time.Millisecond)
	if n := c.MarkSeed(context.Background()); n == 0 {
		t.Skip("no warm-up writes left to mark")
	}
	runFor(t, c, time.Second)
	c.Verify(context.Background())
	if v := c.VerifySeed(context.Background()); v.Missing != 0 || v.Wrong != 0 {
		t.Fatalf("seed verify after cleanup: %+v", v)
	}
}

func TestCleanupTemplateNamesMustBeKnown(t *testing.T) {
	bad := strings.Replace(jobSpec, `cleanup: {method: DELETE, path: "/jobs/{{job}}"}`, `cleanup: {method: DELETE, path: "/jobs/{{nope}}"}`, 1)
	if _, err := ParseSpec([]byte(bad)); err == nil || !strings.Contains(err.Error(), "cleanup") {
		t.Fatalf("unknown name in cleanup: err %v", err)
	}
}

// The GitLab pack deletes the pipelines it creates once read back: a pending
// pipeline no runner will take must not outlive its journey.
func TestGitLabPipelinesAreCleanedUp(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	s, err := LoadSpec(filepath.Join(filepath.Dir(file), "..", "..", "examples", "gitlab", "journeys.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range s.Journeys {
		if j.Name != "create-pipeline" {
			continue
		}
		cl := j.Readback.Cleanup
		if cl == nil || cl.Method != http.MethodDelete || !strings.HasSuffix(cl.Path, "/pipelines/{{pipeline}}") {
			t.Fatalf("create-pipeline cleanup: %+v", cl)
		}
		return
	}
	t.Fatal("no create-pipeline journey")
}
