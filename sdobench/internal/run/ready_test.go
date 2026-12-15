package run

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// steadyTraffic answers every few milliseconds, all OK (or all failed when bad).
type steadyTraffic struct {
	mu    sync.Mutex
	start time.Time
	bad   bool
}

func (s *steadyTraffic) Run(ctx context.Context) error { <-ctx.Done(); return nil }
func (s *steadyTraffic) Results() checker.Results {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b []checker.Bucket
	for t := s.start; t.Before(time.Now()); t = t.Add(2 * time.Millisecond) {
		if s.bad {
			b = append(b, checker.Bucket{Start: t, Failed: 5})
		} else {
			b = append(b, checker.Bucket{Start: t, OK: 5})
		}
	}
	return checker.Results{Buckets: b}
}
func (*steadyTraffic) Verify(context.Context) checker.VerifyResult { return checker.VerifyResult{} }

// countFault counts injects and prepares.
type countFault struct {
	nopFault
	mu               sync.Mutex
	injects, prepare int
	prepares         bool
}

func (c *countFault) Persistence() fault.Persistence { return fault.PerArtifact }
func (c *countFault) Inject(context.Context, env.Env) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.injects++
	return nil
}

type prepFault struct{ *countFault }

func (p prepFault) Prepare(context.Context, env.Env) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prepare++
	return nil
}

// gatedRun runs One on an attached app with fake traffic and no cluster.
func gatedRun(t *testing.T, f fault.Fault, bad bool, readyCmd string, stateDir string) Record {
	return gatedRunFor(t, f, bad, readyCmd, stateDir, 100*time.Millisecond)
}

func gatedRunFor(t *testing.T, f fault.Fault, bad bool, readyCmd string, stateDir string, readyFor time.Duration) Record {
	t.Helper()
	oldPoll, oldTraffic := readyPoll, newTestTraffic
	readyPoll = 20 * time.Millisecond
	newTestTraffic = func(Config) traffic { return &steadyTraffic{start: time.Now(), bad: bad} }
	t.Cleanup(func() { readyPoll, newTestTraffic = oldPoll, oldTraffic })
	noCluster := func(context.Context, []byte, string, ...string) ([]byte, error) { return nil, errors.New("no cluster") }
	if stateDir == "" {
		stateDir = t.TempDir()
	}
	cfg := Config{Fault: f.Name(), Impl: f, Operator: "noop", SkipReset: true, NoLoad: true, NoNodeAudit: true,
		Env:    env.Env{Namespace: "lane1", StateDir: stateDir, RepoRoot: t.TempDir()}.WithRunner(noCluster),
		Window: 50 * time.Millisecond, CleanTail: 10 * time.Millisecond, Tail: 10 * time.Millisecond, SkipDurability: true,
		ReadyFor: readyFor, ReadyTimeout: 400 * time.Millisecond, ReadyCmd: readyCmd}
	return One(context.Background(), cfg)
}

// An operator that never says idle keeps the gate shut: nothing is injected,
// the run is invalid "not ready" and the record says why.
func TestReadyGateBusyOperatorInjectsNothing(t *testing.T) {
	f := &countFault{nopFault: nopFault{"f@x"}}
	rec := gatedRun(t, f, false, "echo 'alarm: incident open'; exit 1", "")
	if f.injects != 0 || rec.Valid || rec.InvalidReason != InvalidNotReady {
		t.Fatalf("injects=%d valid=%v reason=%q", f.injects, rec.Valid, rec.InvalidReason)
	}
	if rec.Ready == nil || len(rec.Ready.Misses) == 0 || !strings.Contains(rec.Ready.Misses[0].Why, "operator: alarm: incident open") {
		t.Fatalf("ready %+v", rec.Ready)
	}
}

// Journeys with bad seconds keep the gate shut even when the operator is idle.
func TestReadyGateBadJourneysInjectNothing(t *testing.T) {
	f := &countFault{nopFault: nopFault{"f@x"}}
	rec := gatedRun(t, f, true, "true", "")
	if f.injects != 0 || rec.InvalidReason != InvalidNotReady || !strings.Contains(rec.Ready.Misses[0].Why, "journeys") {
		t.Fatalf("injects=%d reason=%q ready=%+v", f.injects, rec.InvalidReason, rec.Ready)
	}
}

// A gate that held is checked once more right before the inject, and the
// record carries when.
func TestReadyGatePassesAndRecordsTheFinalCheck(t *testing.T) {
	f := &countFault{nopFault: nopFault{"f@x"}}
	rec := gatedRun(t, f, false, "true", "")
	if f.injects != 1 || rec.Ready == nil || rec.Ready.CheckedAt.IsZero() {
		t.Fatalf("injects=%d ready=%+v err=%s", f.injects, rec.Ready, rec.Error)
	}
	if rec.Life == nil || rec.Ready.CheckedAt.After(rec.Life.InjectAt) {
		t.Fatalf("checked at %v, injected at %+v", rec.Ready.CheckedAt, rec.Life)
	}
}

// The final poll fails (the operator turned busy after the gate held): the
// prepare step does not run and nothing is injected.
func TestReadyGateFinalPollGuardsThePrepareStep(t *testing.T) {
	dir := t.TempDir()
	count := filepath.Join(dir, "polls")
	// Idle on the first poll (enough for a 1 ms ReadyFor), then busy for good.
	cmd := `n=$(cat ` + count + ` 2>/dev/null || echo 0); n=$((n+1)); echo $n > ` + count + `; [ $n -le 1 ] || { echo busy; exit 1; }`
	c := &countFault{nopFault: nopFault{"f@x"}}
	rec := gatedRunFor(t, prepFault{c}, false, cmd, "", time.Millisecond)
	if c.prepare != 0 || c.injects != 0 || rec.InvalidReason != InvalidNotReady || !strings.Contains(rec.Error, "final check") {
		t.Fatalf("prepare=%d injects=%d reason=%q err=%q", c.prepare, c.injects, rec.InvalidReason, rec.Error)
	}
}

// A marker that cannot be written aborts the inject.
func TestNoInjectWithoutAnInflightMarker(t *testing.T) {
	dir := t.TempDir()
	marker := inflightPath(env.Env{Namespace: "lane1", StateDir: dir})
	if err := os.MkdirAll(marker+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	f := &countFault{nopFault: nopFault{"f@x"}}
	rec := gatedRun(t, f, false, "true", dir)
	if f.injects != 0 || rec.InvalidReason != InvalidInject || !strings.Contains(rec.Error, "marker") {
		t.Fatalf("injects=%d reason=%q err=%q", f.injects, rec.InvalidReason, rec.Error)
	}
}

type failUndo struct{ nopFault }

func (failUndo) Undo(context.Context, env.Env) error { return errors.New("webhook still there") }

// A recovery whose undo fails keeps the marker and refuses the lane.
func TestRecoverLaneKeepsTheMarkerWhenTheUndoFails(t *testing.T) {
	e := env.Env{Namespace: "lane1", StateDir: t.TempDir()}
	cfg := Config{Fault: "f@x", Operator: "noop", Env: e, NoNodeAudit: true,
		Rebuild: func(WorkerJob) (fault.Fault, error) { return failUndo{nopFault{"f@x"}}, nil }}
	if err := markInflight(cfg, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverLane(context.Background(), cfg, func(string, ...any) {}); err == nil || !strings.Contains(err.Error(), "marker kept") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(inflightPath(e)); err != nil {
		t.Fatalf("marker gone: %v", err)
	}
}

// badUntilTraffic reports bad seconds until a moment, clean ones after it.
type badUntilTraffic struct {
	start, until time.Time
}

func (b *badUntilTraffic) Run(ctx context.Context) error { <-ctx.Done(); return nil }
func (b *badUntilTraffic) Results() checker.Results {
	var bk []checker.Bucket
	for t := b.start; t.Before(time.Now()); t = t.Add(2 * time.Millisecond) {
		if t.Before(b.until) {
			bk = append(bk, checker.Bucket{Start: t, Failed: 5})
		} else {
			bk = append(bk, checker.Bucket{Start: t, OK: 5})
		}
	}
	return checker.Results{Buckets: bk}
}
func (*badUntilTraffic) Verify(context.Context) checker.VerifyResult { return checker.VerifyResult{} }

// The bad seconds a warm-up run leaves behind must not fail the gate: its clock
// starts again, and it passes only after the app was clean for ReadyFor.
func TestSettleGateWaitsOutTheWarmUpRunsBadSeconds(t *testing.T) {
	old := readyPoll
	readyPoll = 20 * time.Millisecond
	t.Cleanup(func() { readyPoll = old })
	if err := settleGate(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	chk := &badUntilTraffic{start: now.Add(-50 * time.Millisecond), until: now.Add(150 * time.Millisecond)}
	g := newReadyGate(Config{ReadyFor: 60 * time.Millisecond, ReadyTimeout: 2 * time.Second}, chk, func(string, ...any) {})
	if err := settleGate(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	if since := time.Since(now); since < 200*time.Millisecond {
		t.Fatalf("the gate passed after %s, before the app had been clean for ReadyFor", since)
	}
	if err := g.final(context.Background()); err != nil {
		t.Fatalf("final check after the settle: %v", err)
	}
}

func TestSettleGateFailsWhenTheAppNeverSettles(t *testing.T) {
	old := readyPoll
	readyPoll = 20 * time.Millisecond
	t.Cleanup(func() { readyPoll = old })
	chk := &badUntilTraffic{start: time.Now(), until: time.Now().Add(time.Hour)}
	g := newReadyGate(Config{ReadyFor: 60 * time.Millisecond, ReadyTimeout: 200 * time.Millisecond}, chk, func(string, ...any) {})
	err := settleGate(context.Background(), g)
	if err == nil || !strings.Contains(err.Error(), "after the warm-up run") {
		t.Fatalf("err = %v", err)
	}
}

type resolvedPrepFault struct {
	nopFault
}

const boundSpec = `{"target":"bound"}`

func (resolvedPrepFault) ResolveSpec(context.Context, env.Env) (json.RawMessage, error) {
	return json.RawMessage(boundSpec), nil
}

func (f resolvedPrepFault) Prepare(_ context.Context, e env.Env) error {
	b, err := os.ReadFile(inflightPath(e))
	if err != nil {
		return err
	}
	var m inflightMark
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if string(m.Job.Spec) != boundSpec {
		return errors.New("prepare ran without the bound instance in its marker")
	}
	return nil
}

func TestRunRecordsBoundInstanceBeforePrepare(t *testing.T) {
	dir := t.TempDir()
	rec := gatedRun(t, resolvedPrepFault{nopFault{"f@x"}}, false, "true", dir)
	if rec.InvalidReason == InvalidInject {
		t.Fatal(rec.Error)
	}
	if _, err := os.Stat(inflightPath(env.Env{Namespace: "lane1", StateDir: dir})); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed undo did not clear its marker: %v", err)
	}
}

func TestRecoverReportsUnreadableMarker(t *testing.T) {
	e := env.Env{Namespace: "lane1", StateDir: t.TempDir()}
	if err := os.MkdirAll(inflightPath(e), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Recover(context.Background(), Config{Env: e, NoNodeAudit: true}, func(string, ...any) {})
	if err == nil || !strings.Contains(err.Error(), "read in-flight marker") {
		t.Fatalf("recovery reported %v for an unreadable marker", err)
	}
}
