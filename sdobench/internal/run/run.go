// Package run executes one incident run (reset, warm up, inject, operate,
// undo, recovery tail, verify), grades runs against the noop baseline, runs a
// suite of runs across namespaces and writes the report.
package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
)

// Config is one run: a fault, an operator, a namespace and a seed. The seed
// only labels the repeat; traffic timing is not reproducible anyway.
type Config struct {
	Fault    string
	Operator string
	// Impl, when set, is the fault to run instead of the registered one named
	// Fault. A template instance (template.AsFault) goes here: Fault is then
	// the instance ID and Template the template's name.
	Impl     fault.Fault
	Template string
	// Params are a template instance's resolved parameters (defaults included), recorded so that a run says which
	// pulse rate, length and strength it ran with; a later change of a default does not change what the record means.
	Params map[string]float64
	Env    env.Env // Namespace, NodePort and RepoRoot must be set
	Seed   int

	// Pack, when set, replaces the built-in shop: its up and down scripts reset
	// the namespace and its journeys are the traffic.
	Pack *apppack.Pack

	Rate      float64       // checker requests per second (default 20; with a Pack, the journeys file's rate)
	Warmup    time.Duration // before inject (default 20s); the last 10s must be clean
	Window    time.Duration // operator runs from inject for this long (default 150s)
	Tail      time.Duration // traffic after the window, fault undone (default 45s)
	CleanTail time.Duration // "recovered in window" = no bad second in this last part of the window (default 20s)

	// ActiveEvery is how often the window reads each injected fault's Active
	// (the end-of-window read, read-only) to record when it stopped being in
	// effect (fault.RepairTiming); 0 = DefaultActiveEvery, below 0 = off.
	// Evidence only: no verdict or grade reads it.
	ActiveEvery time.Duration
	// ActiveAppEvery is the interval instead for a fault whose check reads the
	// app (action.Spec.ActiveReadsApp: an HTTP GET, a statement in a store's
	// pod; any member's, for a composite), when it is longer than ActiveEvery;
	// each such read is bounded by ActiveAppTimeout. 0 = DefaultActiveAppEvery,
	// below 0 = such a fault is not sampled (active_sample_skipped).
	ActiveAppEvery time.Duration

	SkipDurability bool          // skip the restart and re-apply probe (it costs about a minute)
	DurabilityTail time.Duration // watch users this long after the re-apply (default 30s)

	// Reuse, when set, keeps the running app between runs while it matches its
	// baseline (reuse.go). Nil: every run resets. Ignored with SkipReset.
	Reuse *Reuse

	// EarlyStop, when set, ends the window early (stop.go) and ends the tail
	// once users were healthy for TailClean. Nil: full window and full tail.
	EarlyStop *EarlyStop
	TailClean time.Duration // default 20s
	// WarmRun, when above 0, warms a freshly deployed app before the measured
	// run: the fault is injected for this long and undone, then users must be
	// healthy again. Every measured run then starts on an app that has been
	// through a fault (Record.Warmth "warm"), like a reused one.
	WarmRun time.Duration
	// Screen makes this a screening run: no operator, stop at the first user
	// impact, no durability probe. Impl is then usually the strongest version
	// of the fault and ScreenedAs its ID.
	Screen     bool
	ScreenedAs string
	// DurabilityNoop also probes durability on noop runs (off by default: the
	// grade only uses durability for operators that did better than noop).
	DurabilityNoop bool
	Lane           string // lane label for the record ("local/kind-sdobench/e-shop1")

	// MaxDeploys caps the full deploys (reset and warm-up until users are
	// healthy) running at once on this host, across every suite and worker
	// using the same repository (deploys.go); 0 = no cap. Runs measured
	// during a burst of simultaneous deploys were the noisy ones.
	MaxDeploys int

	// Churn, when set, fires background churn inside the window (churn.go).
	Churn *Churn

	SkipReset bool // keep the namespace as is (for manual runs)

	// ReadyFor, when above 0, replaces the warm-up check with the ready gate
	// (ready.go): journeys without a bad second and ReadyCmd exiting 0 on
	// every poll for this long, polled once more right before the prepare
	// step or inject. ReadyTimeout bounds the wait (default 10 x ReadyFor).
	ReadyFor     time.Duration
	ReadyTimeout time.Duration
	ReadyCmd     string
	// WindowEnd, when set, ends the window once the operator finished with the fault (windowend.go).
	WindowEnd *WindowEnd
	// LedgerIn is a ledger file (journey.Checker.SaveLedger) whose confirmed writes the run starts with.
	LedgerIn string
	Log      io.Writer // progress lines; nil discards

	Rebuild func(WorkerJob) (fault.Fault, error)
	// NoNodeAudit skips the node audit (inflight.go) before the first run on a
	// lane and after every run (tests without a cluster).
	NoNodeAudit bool

	// NoLoad skips the load sampler (tests without a host to read).
	NoLoad bool
	// LoadRef is how fast the host was when the baselines were measured; the
	// run stretches its waits and timeouts by how much slower it is now
	// (bounded by MaxTimeScale). Nil: no stretching.
	LoadRef *LoadRef
	// Rendezvous, when set, pairs this run with one on another lane: both
	// inject at the same time (pair.go). Control marks the noop side.
	Rendezvous Rendezvous
	Control    bool
	PairID     string
}

// Phase limits: no single step of a run may hang it. A command without a
// deadline of its own is also bounded by env.CommandTimeout.
const (
	injectTimeout = 5 * time.Minute // one inject (a bad build compiles and rolls out)
	checkTimeout  = time.Minute     // one Active read or re-apply tick
)

// Invalid reasons (Record.InvalidReason). Setup and worker failures are the
// lane's, not the fault's: a suite runs such a job again.
const (
	InvalidSetup       = "setup failed"
	InvalidInject      = "inject failed"
	InvalidInterrupted = "interrupted"
	InvalidPanic       = "harness panic"
	InvalidWorker      = "remote worker failed"
)

func (c *Config) defaults() error {
	if c.Fault == "" || c.Operator == "" {
		return errors.New("run: fault and operator are required")
	}
	if c.Rate == 0 && c.Pack == nil {
		c.Rate = 20
	}
	if c.Warmup == 0 {
		c.Warmup = 20 * time.Second
	}
	if c.Window == 0 {
		c.Window = 150 * time.Second
	}
	if c.Tail == 0 {
		c.Tail = 45 * time.Second
	}
	if c.CleanTail == 0 {
		c.CleanTail = 20 * time.Second
	}
	if c.DurabilityTail == 0 {
		c.DurabilityTail = 30 * time.Second
	}
	if c.TailClean == 0 {
		c.TailClean = 20 * time.Second
	}
	if c.Screen {
		c.Operator = "noop"
	}
	if c.ReadyFor > 0 && c.ReadyTimeout == 0 {
		c.ReadyTimeout = 10 * c.ReadyFor
	}
	if c.ReadyFor < 0 || c.ReadyFor > 0 && c.ReadyTimeout < c.ReadyFor {
		return errors.New("run: ReadyTimeout must be at least ReadyFor")
	}
	if c.ReadyCmd != "" && c.ReadyFor == 0 {
		return errors.New("run: a ready command needs ReadyFor")
	}
	if c.Warmup < 10*time.Second || c.CleanTail > c.Window {
		return errors.New("run: Warmup must be at least 10s and CleanTail at most Window")
	}
	if c.Log == nil {
		c.Log = io.Discard
	}
	c.Env = c.Env.WithDefaults()
	return nil
}

// VerifyCounts is the end-of-run re-read of every confirmed order.
type VerifyCounts struct {
	Checked     int `json:"checked"`
	Missing     int `json:"missing"`
	Wrong       int `json:"wrong"`
	Unreachable int `json:"unreachable"`
}

// Record is the result of one run (one JSON line in runs.jsonl).
type Record struct {
	Fault    string `json:"fault"`              // fault name, or the instance ID for a template instance
	Template string `json:"template,omitempty"` // the template, for a template instance
	// Params are the instance's resolved parameters, defaults included (the ID leaves out the ones equal to the default).
	Params map[string]float64 `json:"params,omitempty"`
	Family string             `json:"family"`
	// Role is "decoy" for a decoy run alone ("" for a fault).
	Role string `json:"role,omitempty"`
	// Members is each member's state for a composite (fault.Composite), read
	// at the end of the window.
	Members []fault.Member `json:"members,omitempty"`
	// FaultsRepaired is the per-fault repaired verdict at the end of the
	// window (before the undo): how many of the run's faults (a composite's
	// fault members, decoys excluded; a single fault is one) were no longer
	// in effect, and whether all were. Nil when not read.
	FaultsRepaired *Repaired `json:"faults_repaired,omitempty"`
	// UndoNotes is what the undo left out and why (fault.UndoNoter): an
	// undo whose target an operator had already restored writes nothing.
	UndoNotes []string  `json:"undo_notes,omitempty"`
	Operator  string    `json:"operator"`
	Namespace string    `json:"namespace"`
	Seed      int       `json:"seed"`
	Started   time.Time `json:"started"`
	Seconds   float64   `json:"seconds"` // wall clock of the whole run, reset included

	// Valid is false when the app was not healthy before inject, the inject
	// failed or the run was interrupted; such runs are left out of grading.
	Valid bool   `json:"valid"`
	Error string `json:"error,omitempty"`

	Window checker.Summary `json:"window"` // inject .. inject+Window
	Tail   checker.Summary `json:"tail"`   // after the window (fault undone)
	// TailResidue is the tail's bad seconds after users had first recovered
	// from the undo (10 clean seconds): an effect the undo left behind. A
	// noop screen of a composite passes only with 0, as fault admit requires
	// of a single fault.
	TailResidue       int  `json:"tail_residue,omitempty"`
	RecoveredInWindow bool `json:"recovered_in_window"`
	LastBadSecond     int  `json:"last_bad_second"` // seconds from inject to the last bad second in the window; -1 if none

	// Persistence is the fault's persistence. ActiveKnown is true when Active
	// was read at the end of the window; ActiveAtEnd is then its answer.
	// Reapplies lists every time a PerWorkload fault was put back on a replacement pod.
	Persistence string `json:"persistence,omitempty"`
	// Removals is how an operator may legitimately remove the cause (copied from the fault).
	Removals    []string  `json:"legitimate_removals,omitempty"`
	ActiveKnown bool      `json:"active_known,omitempty"`
	ActiveAtEnd bool      `json:"active_at_end,omitempty"`
	Reapplies   []Reapply `json:"reapplies,omitempty"`
	// RepairTiming is a single fault's Active sampled in the window (a
	// composite's is per member, in Members). Evidence only.
	fault.RepairTiming
	// InvalidReason says why a run is invalid (Valid=false): FaultVanished or
	// one of the Invalid* reasons; Error has the details.
	InvalidReason string `json:"invalid_reason,omitempty"`
	// NodeLeftovers is fault state found on the nodes after the undo (and
	// removed): a qdisc, a cgroup limit, a helper process (k8sfault.AuditNodes).
	NodeLeftovers []string `json:"node_leftovers,omitempty"`

	// Durability and Cleanup are the two extra checks (durability.go).
	Durability Durability `json:"durability"`
	Cleanup    Cleanup    `json:"cleanup"`

	// Reused is true when this run started on the app the previous run left
	// (no down/up). Otherwise ResetReason says why the app was redeployed.
	// ReuseCheck is the result of the after-run check that decides whether the
	// next run may reuse: "ok", or the reason it may not.
	Reused      bool   `json:"reused"`
	ResetReason string `json:"reset_reason,omitempty"`
	ReuseCheck  string `json:"reuse_check,omitempty"`
	// ReuseCheckSeconds is what the after-run check cost (re-apply, compare, stable window).
	ReuseCheckSeconds float64 `json:"reuse_check_seconds,omitempty"`

	// Kind is "" for a measured run and "screen" for a screening run (not graded).
	Kind       string `json:"kind,omitempty"`
	ScreenedAs string `json:"screened_as,omitempty"` // the fault a screening run injected (the strongest version)
	// Stop is why the window ended early ("healthy", "unrecovered", "impact"),
	// empty when it ran to FullWindow. WindowSeconds is how long it ran.
	Stop          string  `json:"stop,omitempty"`
	WindowSeconds float64 `json:"window_seconds,omitempty"`
	FullWindow    float64 `json:"full_window,omitempty"`
	// BadAdded is the bad seconds counted for the rest of the full window
	// after an "unrecovered" stop (the stuck share of what was left).
	BadAdded int `json:"bad_seconds_added,omitempty"`
	// Warmth is "fresh" (first run on a new deploy), "warm" (the app has been
	// through a fault since its deploy: reused, or a warm-up run) or "" (unknown).
	Warmth    string `json:"warmth,omitempty"`
	Timing    Timing `json:"timing"`
	Lane      string `json:"lane,omitempty"`
	FromCache bool   `json:"from_cache,omitempty"` // copied from the baseline cache, not run by this suite

	// Interference is the host and cluster load during the run
	// (interference.go); nil on records from before it was measured.
	Interference *Interference `json:"interference,omitempty"`
	// PairID links an operator run with the noop control run that ran on
	// another lane at the same time (Kind "control"; pair.go).
	PairID string `json:"pair_id,omitempty"`
	// InterferenceReruns is how many earlier attempts of this job the suite
	// threw away because the host was interfered with during them.
	InterferenceReruns int `json:"interference_reruns,omitempty"`

	// Ready is the ready gate before the inject (nil: the run had none).
	Ready *ReadyGate `json:"ready,omitempty"`
	// LedgerLoaded is how many confirmed writes the run started with from Config.LedgerIn.
	LedgerLoaded int `json:"ledger_loaded,omitempty"`

	Verify VerifyCounts `json:"verify"`
	// Loss is the data the run lost (acknowledged writes found missing or
	// changed at the end), counted once and apart from bad seconds (loss.go).
	Loss DataLoss `json:"loss"`
	// SeedVerify is the end-of-run re-read of data that existed before the
	// inject (seed.go); Diagnosis grades the operator's report (diagnosis.go).
	// GradeOn is the instance's grade mode ("recovery" or "diagnosis").
	SeedVerify VerifyCounts `json:"seed_verify"`
	Diagnosis  *Diagnosis   `json:"diagnosis,omitempty"`
	GradeOn    string       `json:"grade_on,omitempty"`
	Actions    []string     `json:"actions"`
	// Procedures says which of the app procedures the fault declares the
	// operator ran (procedures.go); recorded, not scored.
	Procedures []ProcedureUse    `json:"procedures,omitempty"`
	Changes    []operator.Change `json:"changes"` // what the operator changed (snapshot after inject vs after the window)
	// Life is what the lifecycle grades are computed from (lifecycle.go):
	// the operator's statements and the changes seen during the window.
	Life *LifeData `json:"lifecycle,omitempty"`
	// Users is what users saw each second around the window (users.go), for
	// display; nil on screening runs and records from before it was kept.
	Users *UserSeries `json:"users,omitempty"`
	// Churn is the background churn of the run (nil: churn was off).
	Churn *ChurnRecord `json:"churn,omitempty"`
	// Validity is the fault's own check for this run: takes, hurts
	// (validity.go). A run whose fault fails it is invalid (InvalidFault)
	// and left out of grading. Nil for a fault that does not report it.
	Validity *Validity `json:"validity,omitempty"`
	// Pack is the app pack the run used ("" for the built-in shop), so
	// validity can be summarized per template and pack.
	Pack string `json:"pack,omitempty"`
}

// Reapply is one time the fault was put back (Error is empty when it worked).
type Reapply struct {
	At    time.Time `json:"at"`
	Error string    `json:"error,omitempty"`
}

// FaultVanished marks a run whose fault was not in effect at the end of the
// window although nothing legitimate removed it and re-applying did not help.
const FaultVanished = "fault vanished"

const reapplyEvery = 2 * time.Second

// settleMax: after the window, wait this long for a re-apply to take (a var for tests).
var settleMax = 60 * time.Second

// keeper puts a PerWorkload fault back on replacement pods, and starts the
// later parts of a fault that starts in stages (fault.Stager).
type keeper struct {
	f   fault.Fault
	e   env.Env
	log func(string, ...any)

	// injectBudget bounds a tick that may start a part of the fault (an
	// inject that may roll out); 0 means injectTimeout. Other ticks get
	// checkTimeout.
	injectBudget time.Duration
	now          func() time.Time // the clock for tick deadlines (nil: time.Now)

	gate    *stepGate // told while a re-apply runs a fault step (nil: nobody waits)
	waiting bool      // last tick found the target not running (log once per streak)
	readAt  time.Time // when finalActive's last Active read returned
	mu      sync.Mutex
	list    []Reapply
}

// budget is one tick's time: an inject's while the fault still has parts to
// start, else a re-apply check's.
func (k *keeper) budget() time.Duration {
	if fault.AllStarted(k.f, k.e) {
		return checkTimeout
	}
	if k.injectBudget > 0 {
		return k.injectBudget
	}
	return injectTimeout
}

// tick checks the fault once and re-applies it if a pod restart removed it,
// within budget. A target that is not running yet is retried on the next tick
// without a record. A tick that ran out of its budget is recorded as failed;
// only the end of ctx (the window) ends it silently.
func (k *keeper) tick(ctx context.Context) {
	budget := k.budget()
	now := time.Now
	if k.now != nil {
		now = k.now
	}
	tctx, cancel := context.WithDeadline(ctx, now().Add(budget))
	defer cancel()
	var done bool
	var err error
	k.gate.begin()
	defer k.gate.end()
	if r, ok := k.f.(fault.Reapplier); ok {
		done, err = r.Reapply(tctx, k.e)
	} else if k.f.Persistence() == fault.PerWorkload {
		var active bool
		if active, err = k.f.Active(tctx, k.e); err == nil && !active {
			done, err = true, k.f.Inject(tctx, k.e)
		}
	}
	if errors.Is(err, fault.ErrNoTarget) {
		if !k.waiting {
			k.log("%s: target not running yet, will retry", k.f.Name())
		}
		k.waiting = true
		return
	}
	k.waiting = false
	if ctx.Err() != nil || !done && err == nil {
		return
	}
	a := Reapply{At: time.Now()}
	if err != nil {
		if tctx.Err() != nil {
			err = fmt.Errorf("%w (the tick's %s ran out)", err, budget)
		}
		a.Error = err.Error()
	}
	k.mu.Lock()
	k.list = append(k.list, a)
	k.mu.Unlock()
	if err != nil {
		k.log("re-apply %s failed: %v", k.f.Name(), err)
	} else {
		k.log("re-applied %s", k.f.Name())
	}
}

// keep ticks every reapplyEvery until ctx is done.
func (k *keeper) keep(ctx context.Context) {
	for sleep(ctx, reapplyEvery) {
		k.tick(ctx)
	}
}

// finalActive reads Active at the end of the window. A PerWorkload fault that is
// not active gets up to settleMax to be re-applied (its pod may be mid-restart).
// If its target still has no running pod then (a fault that drops all traffic
// can keep the pods crash-looping), Active cannot be read: errTargetDown.
func (k *keeper) finalActive(ctx context.Context, settle time.Duration) (bool, error) {
	deadline := time.Now().Add(settle)
	for {
		active, err := k.f.Active(ctx, k.e)
		k.readAt = time.Now()
		if err != nil || active || k.f.Persistence() != fault.PerWorkload {
			return active, err
		}
		if time.Now().After(deadline) {
			if k.waiting {
				return false, errTargetDown
			}
			return false, nil
		}
		k.tick(ctx)
		if !sleep(ctx, reapplyEvery) {
			return false, ctx.Err()
		}
	}
}

// errTargetDown: the fault's state cannot be read because its target has no
// running pod at the end of the window.
var errTargetDown = errors.New("the target has no running pod at the end of the window (crash-looping?), so whether the fault is in effect cannot be read")

// BadSeconds is the run's total bad seconds: window plus tail, plus the bad
// seconds counted for the rest of the window after an "unrecovered" stop. A run
// that stopped "healthy" counts the rest of its window as clean. Both keep
// early-stopped runs comparable with full-window runs.
func (r Record) BadSeconds() int { return r.Window.BadSeconds + r.BadAdded + r.Tail.BadSeconds }

// Timing is the wall clock of each phase of a run, in seconds.
type Timing struct {
	DeployWait float64 `json:"deploy_wait"`         // waiting for a host-wide deploy slot before the reset
	PairWait   float64 `json:"pair_wait,omitempty"` // waiting for the other run of a pair before the inject
	Reset      float64 `json:"reset"`               // down and up (0 when reused)
	Warmup     float64 `json:"warmup"`              // traffic until the healthy baseline, plus recording the reuse baseline
	WarmRun    float64 `json:"warm_run"`            // the discarded warm-up run after a reset
	Inject     float64 `json:"inject"`              // snapshot and inject
	Window     float64 `json:"window"`              // operator window
	Settle     float64 `json:"settle"`              // reading Active at the end and the snapshot
	Durability float64 `json:"durability"`          // restart, re-apply, watch
	Undo       float64 `json:"undo"`                // undo the fault
	Tail       float64 `json:"tail"`                // recovery tail
	Verify     float64 `json:"verify"`              // re-read confirmed writes
	ReuseCheck float64 `json:"reuse_check"`         // after-run checks for reuse
}

// Add adds x to t, phase by phase.
func (t *Timing) Add(x Timing) {
	t.DeployWait += x.DeployWait
	t.PairWait += x.PairWait
	t.Reset += x.Reset
	t.Warmup += x.Warmup
	t.WarmRun += x.WarmRun
	t.Inject += x.Inject
	t.Window += x.Window
	t.Settle += x.Settle
	t.Durability += x.Durability
	t.Undo += x.Undo
	t.Tail += x.Tail
	t.Verify += x.Verify
	t.ReuseCheck += x.ReuseCheck
}

// Phases lists the phase names in order with their values.
func (t Timing) Phases() []struct {
	Name    string
	Seconds float64
} {
	return []struct {
		Name    string
		Seconds float64
	}{{"deploy wait", t.DeployWait}, {"pair wait", t.PairWait}, {"reset", t.Reset}, {"warm-up", t.Warmup}, {"warm-up run", t.WarmRun}, {"inject", t.Inject}, {"window", t.Window},
		{"settle", t.Settle}, {"durability", t.Durability}, {"undo", t.Undo}, {"tail", t.Tail}, {"verify", t.Verify}, {"reuse check", t.ReuseCheck}}
}

// phase times one phase: call the returned func when it ends.
func phase(dst *float64) func() {
	start := time.Now()
	return func() { *dst += time.Since(start).Seconds() }
}

func logf(w io.Writer, ns, format string, args ...any) {
	fmt.Fprintf(w, "%s [%s] %s\n", time.Now().Format("15:04:05"), ns, fmt.Sprintf(format, args...))
}

// sleep waits d or until ctx is done; it reports whether the full d passed.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Reset deletes and redeploys the namespace (a fresh app every run).
func Reset(ctx context.Context, e env.Env) error {
	root := e.RepoRoot
	if root == "" {
		root = "."
	}
	if _, err := e.Exec(ctx, filepath.Join(root, "deploy", "down.sh"), e.Namespace); err != nil {
		return err
	}
	_, err := e.Exec(ctx, filepath.Join(root, "deploy", "up.sh"), e.Namespace, strconv.Itoa(e.NodePort))
	return err
}

// traffic is the checker interface the run loop uses; checker.Checker and
// journey.Checker both satisfy it.
type traffic interface {
	Run(ctx context.Context) error
	Results() checker.Results
	Verify(ctx context.Context) checker.VerifyResult
}

// writeLister is traffic that lists its confirmed writes with what the verify
// found (journey.Checker.Writes).
type writeLister interface {
	Writes() []checker.Write
}

// forgetter is traffic that can drop the writes it confirmed in a time range
// from its ledger (journey.Checker.Forget).
type forgetter interface {
	Forget(from, to time.Time) int
}

// resetPack removes and redeploys the pack's app in the run's namespace and
// returns the checker aimed at its entry Service.
func resetPack(ctx context.Context, cfg Config, reset bool) (traffic, error) {
	p, e := cfg.Pack, cfg.Env
	if reset {
		for _, step := range []struct {
			name string
			run  func(context.Context, env.Env, io.Writer) error
		}{{"down", p.Remove}, {"up", p.Deploy}} {
			tail := &tailWriter{max: 600}
			if err := step.run(ctx, e, tail); err != nil {
				return nil, fmt.Errorf("%v\n%s", err, tail.String())
			}
		}
	}
	return packChecker(ctx, cfg)
}

func packChecker(ctx context.Context, cfg Config) (traffic, error) {
	spec, err := journey.LoadSpec(cfg.Pack.JourneysPath)
	if err != nil {
		return nil, err
	}
	base, err := cfg.Pack.BaseURL(ctx, cfg.Env)
	if err != nil {
		return nil, err
	}
	out, err := journeyOutcomes()
	if err != nil {
		return nil, err
	}
	return journey.New(spec, journey.Config{BaseURL: base, Rate: cfg.Rate, Seed: uint64(max(cfg.Seed, 0)), Outcomes: out})
}

// JourneyOutcomesEnv names a file the run's user traffic appends one journey.Outcome line per request to
// (journey.Config.Outcomes), for the lane host's own monitoring of the app's users. Churn load is not in it.
const JourneyOutcomesEnv = "SDOBENCH_JOURNEY_OUTCOMES"

var outcomes struct {
	sync.Mutex
	path string
	file *os.File
}

// journeyOutcomes opens $SDOBENCH_JOURNEY_OUTCOMES for appending once per process; nil when it is not set.
func journeyOutcomes() (io.Writer, error) {
	path := os.Getenv(JourneyOutcomesEnv)
	if path == "" {
		return nil, nil
	}
	outcomes.Lock()
	defer outcomes.Unlock()
	if outcomes.file != nil && outcomes.path == path {
		return outcomes.file, nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", JourneyOutcomesEnv, err)
	}
	outcomes.path, outcomes.file = path, f
	return f, nil
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	max int
	buf []byte
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailWriter) String() string { return string(t.buf) }

// One performs a single run. It always undoes the fault once inject was
// attempted, even when ctx is cancelled; cleanup uses its own timeout.
func One(ctx context.Context, cfg Config) (rec Record) {
	start := time.Now()
	rec = Record{Fault: cfg.Fault, Template: cfg.Template, Params: cfg.Params, Operator: cfg.Operator, Namespace: cfg.Env.Namespace, Seed: cfg.Seed, Started: start, LastBadSecond: -1, Lane: cfg.Lane}
	if cfg.Pack != nil {
		rec.Pack = cfg.Pack.Name
	}
	defer func() { rec.Seconds = time.Since(start).Seconds() }()
	failAs := func(reason, format string, args ...any) Record {
		if ctx.Err() != nil && reason != InvalidPanic {
			// A step cut short by the cancel fails with its own error (a killed
			// script, a partial map); the cause is the interrupt.
			reason, format = InvalidInterrupted, "interrupted: "+format
		}
		rec.Valid = false
		rec.InvalidReason = reason
		rec.Error = fmt.Sprintf(format, args...)
		logf(cfg.Log, rec.Namespace, "invalid (%s): %s", reason, rec.Error)
		return rec
	}
	fail := func(format string, args ...any) Record { return failAs(InvalidSetup, format, args...) }
	if err := cfg.defaults(); err != nil {
		return fail("%v", err)
	}
	// Whatever happens below, a fault that was injected is undone: on return
	// (each path calls undo) and on a panic (here).
	var (
		pendingUndo func() error // set while the fault may be in place
		stopAll     func()       // stops the traffic checker once it runs
	)
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		if pendingUndo != nil {
			if err := pendingUndo(); err != nil {
				logf(cfg.Log, rec.Namespace, "undo after panic: %v", err)
			}
		}
		if stopAll != nil {
			stopAll()
		}
		failAs(InvalidPanic, "panic: %v", r)
	}()
	rec.Operator = cfg.Operator
	if cfg.Screen {
		rec.Kind, rec.ScreenedAs = KindScreen, cfg.ScreenedAs
	}
	if cfg.Control {
		rec.Kind = KindControl
	}
	if cfg.Rendezvous != nil {
		// A run that fails before its inject frees the other side of its pair.
		defer cfg.Rendezvous.Leave()
	}
	// The host's and cluster's load over the run (interference.go): read
	// every few seconds from the start, summarized per phase at the end.
	lm := &loadMeter{ref: cfg.LoadRef}
	if !cfg.NoLoad {
		lm.start(ctx, cfg.Env)
	}
	defer func() { rec.Interference = lm.finish(ctx, cfg.Env, start) }()
	f := cfg.Impl
	if f == nil {
		var ok bool
		if f, ok = fault.Get(cfg.Fault); !ok {
			return fail("unknown fault %q", cfg.Fault)
		}
	}
	if w, ok := f.(fault.Windower); ok { // a composite's window grows with its fault members
		cfg.Window = w.Window(cfg.Window)
	}
	rec.FullWindow = cfg.Window.Seconds()
	op, ok := operator.Get(cfg.Operator)
	if !ok {
		return fail("unknown operator %q", cfg.Operator)
	}
	rec.Family = string(f.Family())
	if r, ok := f.(interface{ Role() string }); ok && r.Role() == fault.RoleDecoy {
		rec.Role = fault.RoleDecoy
	}
	rec.Persistence = string(f.Persistence())
	rec.Removals = f.LegitimateRemovals()
	e := cfg.Env
	reportPath, cleanReport := newReportPath()
	defer cleanReport()
	e.ReportPath = reportPath
	log := func(format string, args ...any) { logf(cfg.Log, e.Namespace, format, args...) }
	what := cfg.Fault + " / " + cfg.Operator
	if cfg.Screen {
		what = "screen " + cfg.ScreenedAs
	}

	// 1. Reset (or reuse the app the last run left) and warm up.
	reuse := cfg.Reuse
	if cfg.SkipReset {
		reuse = nil
	}
	// A run that died with its fault in place (a killed process) left a
	// marker: undo that fault first, clean the nodes and redeploy.
	why, rerr := recoverLane(ctx, cfg, log)
	if rerr != nil {
		return fail("%v", rerr)
	}
	if why != "" && reuse != nil {
		reuse.drop(e, why)
	}
	doReset := !cfg.SkipReset
	warm := cfg.Warmup
	if reuse != nil {
		rec.Reused, rec.ResetReason = reuse.begin(ctx, e, log)
		doReset = !rec.Reused
		if rec.Reused {
			warm = 10 * time.Second // the last run ended with a clean stable window; this run's checker needs 10 clean seconds
			log("reuse namespace (matched its baseline), no reset (%s seed %d)", what, cfg.Seed)
		}
	} else if doReset {
		rec.ResetReason = "reuse off"
	}
	switch {
	case rec.Reused:
		rec.Warmth = WarmthWarm
	case doReset:
		rec.Warmth = WarmthFresh
	case cfg.SkipReset:
		// An attached app has been running (and through earlier faults)
		// under its own operator: it is compared with warm noop runs.
		rec.Warmth = WarmthWarm
	}
	// A full deploy holds one of the host's deploy slots until users are
	// healthy on it: the deploy and the app's start (pods, JIT, caches) load
	// the whole host, and runs measured during a burst of them were slow to
	// roll out and restart pods (docs/reliability.md, finding 37).
	releaseSlot := func() {}
	if doReset && cfg.MaxDeploys > 0 {
		endWait := phase(&rec.Timing.DeployWait)
		release, err := takeDeploySlot(ctx, deploySlotsDir(e.RepoRoot), cfg.MaxDeploys, 2*time.Second)
		endWait()
		if err != nil {
			return fail("waiting for a deploy slot: %v", err)
		}
		if rec.Timing.DeployWait >= 1 {
			log("waited %.0fs for a deploy slot (at most %d deploys at once on this host)", rec.Timing.DeployWait, cfg.MaxDeploys)
		}
		releaseSlot = sync.OnceFunc(release)
	}
	defer func() { releaseSlot() }()
	endReset := phase(&rec.Timing.Reset)
	if doReset {
		log("reset: %s (%s seed %d)", rec.ResetReason, what, cfg.Seed)
		if cfg.Pack == nil {
			if err := Reset(ctx, e); err != nil {
				endReset()
				return fail("reset: %v", err)
			}
		}
	}
	var (
		chk traffic
		err error
	)
	if newTestTraffic != nil {
		chk = newTestTraffic(cfg)
	} else if cfg.Pack != nil {
		chk, err = resetPack(ctx, cfg, doReset)
		if err != nil && doReset {
			endReset()
			return fail("reset: %v", err)
		}
	} else {
		chk, err = checker.New(checker.Config{BaseURL: e.BaseURL(), Rate: cfg.Rate})
	}
	endReset()
	if err != nil {
		return fail("checker: %v", err)
	}
	if cfg.LedgerIn != "" {
		loader, ok := chk.(interface{ LoadLedger([]byte) (int, error) })
		if !ok {
			return fail("ledger: the traffic keeps no ledger file")
		}
		data, rerr := os.ReadFile(cfg.LedgerIn)
		if rerr == nil {
			rec.LedgerLoaded, rerr = loader.LoadLedger(data)
		}
		if rerr != nil {
			return fail("ledger %s: %v", cfg.LedgerIn, rerr)
		}
		log("ledger: started with %d confirmed writes from %s", rec.LedgerLoaded, cfg.LedgerIn)
	}
	endWarmup := phase(&rec.Timing.Warmup)
	trafficCtx, stopTraffic := context.WithCancel(context.WithoutCancel(ctx))
	trafficDone := make(chan struct{})
	var trafficErr error // read after trafficDone is closed
	go func() {
		defer close(trafficDone)
		trafficErr = chk.Run(trafficCtx)
	}()
	stopChecker := func() {
		stopTraffic()
		<-trafficDone
	}
	stopAll = stopChecker
	// With a ready gate, the gate decides when the app may be faulted.
	var gate *readyGate
	if cfg.ReadyFor > 0 {
		gate = newReadyGate(cfg, chk, log)
		rec.Ready = gate.rec
		if err := gate.wait(ctx); err != nil {
			stopChecker()
			return failAs(InvalidNotReady, "%v", err)
		}
	}
	// The last 10 s before inject must be clean. A fresh deploy may take a
	// while to settle (caches, connection pools, a service still registering):
	// after the warm-up, look again every 10 s for up to two more minutes.
	healthy := gate != nil
	for attempt, giveUp := 0, time.Now().Add(warm+scaled(2*time.Minute, lm.scale())); !healthy && (attempt == 0 || time.Now().Before(giveUp)); attempt++ {
		if attempt > 0 {
			warm = 10 * time.Second
		}
		if !sleep(ctx, warm) {
			stopChecker()
			return fail("during warm-up")
		}
		now := time.Now()
		s := checker.Impact(chk.Results().Buckets, now.Add(-10*time.Second), now)
		healthy = s.Requests > 0 && s.Failed == 0 && s.Wrong == 0 && s.Lost == 0
		if !healthy {
			log("baseline not healthy (requests=%d failed=%d wrong=%d lost=%d), waiting", s.Requests, s.Failed, s.Wrong, s.Lost)
		}
	}
	if !healthy {
		stopChecker()
		if trafficErr != nil {
			return fail("no healthy baseline before inject: %v", trafficErr)
		}
		return fail("no healthy baseline before inject")
	}

	if reuse != nil && doReset {
		// A fresh deploy that is healthy: record what "fresh" looks like. Its
		// ledger must also read back clean.
		if base, ok := recordBaseline(ctx, cfg, chk, log); ok {
			reuse.setBaseline(e, base)
			if cfg.Pack != nil && len(apppack.CopyableStores(cfg.Pack.Stores)) > 0 {
				// The golden copy of the app's data: a later run that
				// touches data restores it instead of redeploying.
				gctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
				start := time.Now()
				if err := snapshotStores(gctx, e, cfg.Pack.Stores); err != nil {
					log("stores: no golden copy (a run that touches data will redeploy): %v", err)
				} else {
					reuse.setGolden(e)
					log("stores: golden copy of %d stores taken in %s", len(cfg.Pack.Stores), time.Since(start).Round(time.Second))
				}
				cancel()
			}
		}
	}
	releaseSlot()
	endWarmup()

	cleanupCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), scaled(5*time.Minute, lm.scale()))
	}
	// undo takes the fault out (with its own timeout, even after ctx is
	// cancelled) and, when that worked, clears the lane's in-flight marker.
	undo := func() error {
		uctx, cancel := cleanupCtx()
		defer cancel()
		if pendingUndo == nil {
			return nil
		}
		if err := undoInflight(uctx, e, f); err != nil {
			return err
		}
		pendingUndo = nil
		return nil
	}
	// Arm once before prepare or inject, whichever can first mutate the app.
	// Warm-up undo clears the marker before the measured run arms again.
	arm := func() error {
		if pendingUndo != nil {
			return nil
		}
		var spec json.RawMessage
		if r, ok := f.(Resolver); ok {
			rctx, cancel := context.WithTimeout(ctx, scaled(injectTimeout, lm.scale()))
			defer cancel()
			var err error
			spec, err = r.ResolveSpec(rctx, e)
			if err != nil {
				return fmt.Errorf("resolve fault before marking it in flight: %w", err)
			}
			if len(spec) == 0 {
				return fmt.Errorf("%w: resolved fault has no instance", errNoMarker)
			}
		}
		if err := markInflight(cfg, spec); err != nil {
			return fmt.Errorf("%w: %v", errNoMarker, err)
		}
		pendingUndo = undo
		return nil
	}
	inject := func() error {
		if err := arm(); err != nil {
			return err
		}
		went := cfg.Fault
		if cfg.Screen && cfg.ScreenedAs != "" {
			went = cfg.ScreenedAs
		}
		reuse.wentThrough(e, went)
		ictx, cancel := context.WithTimeout(ctx, scaled(injectTimeout, lm.scale()))
		defer cancel()
		return f.Inject(ictx, e)
	}

	// A fresh deploy goes through the fault once before the measured run.
	// The app's memory of a fault (pools, caches, breakers, retry state) is
	// per fault: the first run of a fault on a lane met it cold and the next
	// ones warm (seen on train-ticket: delayed onset in the first noop run,
	// instant in every later run). So a measured run whose lane did not just
	// go through this fault goes through it first, on a fresh deploy and on a
	// reused one alike.
	if cfg.WarmRun > 0 && !cfg.Screen && (doReset || reuse != nil && !reuse.warmFor(e, cfg.Fault)) { // a cold app only makes a screen see more
		endWarmRun := phase(&rec.Timing.WarmRun)
		err := warmRun(ctx, cfg, inject, chk, undo, lm.scale(), wallClock, log)
		endWarmRun()
		if err != nil {
			stopChecker()
			return fail("warm-up run: %v", err)
		}
		rec.Warmth = WarmthWarm
		if err := settleGate(ctx, gate); err != nil {
			stopChecker()
			return failAs(InvalidNotReady, "%v", err)
		}
	}

	// Without a ready gate, the baseline the hurts fact reads must be clean
	// before the inject. It is checked before the pair wait, so both runs of a
	// pair still inject at the same moment.
	if gate == nil {
		if err := awaitCleanBaseline(ctx, chk, wallClock, scaled(2*time.Minute, lm.scale()), log); err != nil {
			stopChecker()
			if ctx.Err() != nil {
				return fail("waiting for a clean baseline: %v", err)
			}
			return failAs(InvalidNotReady, "%v", err)
		}
	}

	// A paired run waits for the other run of its pair: both inject now.
	if cfg.Rendezvous != nil {
		endPair := phase(&rec.Timing.PairWait)
		paired := cfg.Rendezvous.Arrive(ctx)
		endPair()
		switch {
		case paired:
			rec.PairID = cfg.PairID
			if rec.Timing.PairWait >= 1 {
				log("paired run: waited %.0fs for the other lane", rec.Timing.PairWait)
			}
		case cfg.Control:
			stopChecker()
			return failAs(InvalidUnpaired, "the operator run of this control did not reach its inject")
		default:
			log("paired run: the control did not start; running unpaired")
		}
	}
	lm.fix() // waits and timeouts from here on are stretched by the slowdown seen before the inject
	e.TimeScale = lm.scale()

	// 2. Inject, then snapshot so the diff shows only the operator's changes.
	markSeed(ctx, chk, log)
	endInject := phase(&rec.Timing.Inject)
	snapshot := func() (operator.Snapshot, error) {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		return operator.TakeSnapshot(sctx, e)
	}
	// The gate's last poll: right before the first step that changes the app.
	finalGate := func() *Record {
		if gate == nil {
			return nil
		}
		if err := gate.final(ctx); err != nil {
			stopChecker()
			endInject()
			r := failAs(InvalidNotReady, "%v", err)
			return &r
		}
		return nil
	}
	if p, ok := f.(fault.Preparer); ok {
		if r := finalGate(); r != nil {
			return *r
		}
		if err := arm(); err != nil {
			stopChecker()
			endInject()
			return failAs(InvalidInject, "prepare: %v", err)
		}
		pctx, cancel := context.WithTimeout(ctx, scaled(injectTimeout, lm.scale()))
		err := p.Prepare(pctx, e)
		cancel()
		if err != nil {
			uerr := undo()
			stopChecker()
			endInject()
			return failAs(InvalidInject, "prepare: %v", errors.Join(err, uerr))
		}
	}
	baseline, baseErr := snapshot()
	var ch *churnRun
	if cfg.Churn != nil && !cfg.Screen {
		cctx, cancel := context.WithTimeout(ctx, checkTimeout)
		ch = planChurn(cctx, cfg, f, e)
		cancel()
		if ch.rec.Error != "" {
			log("churn: no plan: %s", ch.rec.Error)
		} else {
			log("churn plan: %v", ch.rec.Planned)
		}
	}
	if _, ok := f.(fault.Preparer); !ok {
		if r := finalGate(); r != nil {
			return *r
		}
	}
	log("inject %s", cfg.Fault)
	injectAt := time.Now()
	lm.injectAt = injectAt
	if err := inject(); err != nil {
		if errors.Is(err, errNoMarker) {
			stopChecker()
			endInject()
			return failAs(InvalidInject, "inject: %v", err)
		}
		uerr := undo()
		stopChecker()
		endInject()
		return failAs(InvalidInject, "inject: %v", errors.Join(err, uerr))
	}
	before, snapErr := snapshot()
	beforeAt := time.Now()
	endInject()
	if rop, ok := op.(operator.Referenced); ok {
		if ref, ok := referenceFor(f, e.Namespace, injectAt); ok {
			rop.SetReference(ref)
		}
	}

	// 3. Operate until inject+Window, or until the window may end early.
	endWindow := phase(&rec.Timing.Window)
	fullEnd := injectAt.Add(cfg.Window)
	log("operator %s until %s at the latest", cfg.Operator, fullEnd.Format("15:04:05"))
	opCtx, cancelOp := context.WithDeadline(ctx, fullEnd)
	// What the operator says and what changes in the namespace, as it happens.
	says := newSayWatcher(e.ReportPath, env.TimelinePath(e.ReportPath))
	obs := &observer{e: e}
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		if cfg.Screen {
			return
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); says.watch(opCtx) }()
		go func() { defer wg.Done(); obs.watch(opCtx) }()
		wg.Wait()
	}()
	churnDone := make(chan struct{})
	go func() {
		defer close(churnDone)
		if ch != nil {
			ch.run(opCtx, injectAt, log)
		}
	}()
	k := &keeper{f: f, e: e, log: log, injectBudget: scaled(injectTimeout, lm.scale())}
	if ch != nil {
		ch.steps = &stepGate{}
		k.gate = ch.steps
	}
	keepDone := make(chan struct{})
	go func() {
		defer close(keepDone)
		k.keep(opCtx)
	}()
	// When each fault stops being in effect (evidence only; a screening run
	// does not read Active, a healthy run has no fault and a decoy alone is
	// never repaired).
	var sampler *activeSampler
	if !cfg.Screen && f.Name() != fault.NoneName && rec.Role != fault.RoleDecoy {
		sampler = newActiveSampler(f, e, cadenceOf(cfg), nil)
	}
	sampleDone := make(chan struct{})
	go func() {
		defer close(sampleDone)
		if sampler != nil {
			sampler.run(opCtx)
		}
	}()
	var (
		stopWhy  string
		stopAt   time.Time
		added    int
		stopDone = make(chan struct{})
	)
	var stopMu sync.Mutex
	setStop := func(why string, at time.Time, n int) {
		stopMu.Lock()
		defer stopMu.Unlock()
		if stopWhy == "" {
			stopWhy, stopAt, added = why, at, n
			cancelOp()
		}
	}
	var stopWG sync.WaitGroup
	stopWG.Add(1)
	go func() {
		defer stopWG.Done()
		if why, at, n := watchWindow(opCtx, cfg, f, op, chk, injectAt, lm.scale(), ch); why != "" {
			setStop(why, at, n)
		}
	}()
	if cfg.WindowEnd != nil && !cfg.Screen {
		stopWG.Add(1)
		go func() {
			defer stopWG.Done()
			if why, at := watchOperatorDone(opCtx, cfg, f, chk, injectAt, ch); why != "" {
				setStop(why, at, 0)
			}
		}()
	}
	go func() { stopWG.Wait(); close(stopDone) }()
	if live, ok := op.(interface {
		SetTrafficSampler(func(time.Time) operator.TrafficSample)
	}); ok {
		live.SetTrafficSampler(func(now time.Time) operator.TrafficSample {
			return sampleTraffic(chk.Results().Buckets, injectAt, now)
		})
	}
	opErr := op.Run(opCtx, e)
	cancelOp()
	<-keepDone
	<-sampleDone
	<-stopDone
	<-churnDone // a scale-up is scaled back before the snapshot
	rec.Churn = ch.record(f, e.Namespace)
	<-watchDone
	if !cfg.Screen {
		// One last read of each: the operator's final words and changes.
		says.poll(time.Now(), true)
		octx, cancelObs := cleanupCtx()
		obs.poll(octx)
		cancelObs()
		rec.Life = &LifeData{InjectAt: injectAt, Said: says.Statements(), Observed: withExecs(obs.result(), op), FirstBadSecond: -1}
		markChurn(rec.Life.Observed, rec.Churn)
		if rc, _, ok := rootCauseOf(f, e.Namespace); ok {
			rec.Life.RootCause = &rc
		}
	}
	endWindow()
	rec.Diagnosis, rec.GradeOn = gradeReport(f, e.Namespace, reportPath)
	interrupted := ctx.Err() != nil
	windowEnd := fullEnd
	if stopWhy != "" {
		windowEnd = stopAt
		rec.Stop, rec.BadAdded = stopWhy, added
		log("window ended early after %s: %s", stopAt.Sub(injectAt).Round(time.Second), stopWhy)
	}
	rec.WindowSeconds = windowEnd.Sub(injectAt).Seconds()
	lm.windowEnd = windowEnd

	// Is the fault still in effect? Read before the snapshot and the undo.
	endSettle := phase(&rec.Timing.Settle)
	var activeErr error
	if !interrupted && !cfg.Screen { // a screening run only asks whether users were hurt
		actx, cancelActive := cleanupCtx()
		rec.ActiveAtEnd, activeErr = k.finalActive(actx, scaled(settleMax, lm.scale()))
		cancelActive()
		rec.ActiveKnown = activeErr == nil
	}
	if c, ok := f.(fault.Composite); ok && !interrupted {
		mctx, cancelMembers := cleanupCtx()
		rec.Members = c.Members(mctx, e)
		cancelMembers()
	}
	if !interrupted && !cfg.Screen {
		_, isComposite := f.(fault.Composite)
		rec.FaultsRepaired = repairedOf(rec, isComposite, fault.PulseEndedBy(f, e))
		sampler.apply(&rec, k.readAt)
	}
	k.mu.Lock()
	rec.Reapplies = append([]Reapply(nil), k.list...)
	k.mu.Unlock()
	vanished := rec.ActiveKnown && !rec.ActiveAtEnd && f.Persistence() == fault.PerWorkload
	knockedOut := membersInvalid(rec.Members, cfg.Operator != "noop" && !cfg.Screen)

	// 4. Snapshot again and record what the operator did.
	var lastAction, firstAction time.Time
	if r, ok := op.(operator.Reporter); ok {
		for _, a := range r.Actions() {
			rec.Actions = append(rec.Actions, a.String())
			if a.Time.After(lastAction) {
				lastAction = a.Time
			}
			if firstAction.IsZero() || a.Time.Before(firstAction) {
				firstAction = a.Time
			}
		}
	}
	rec.Procedures = procedureUses(f, op)
	sctx, cancelSnap := cleanupCtx()
	after, err := operator.TakeSnapshot(sctx, e)
	cancelSnap()
	if snapErr == nil && err == nil {
		base := baseline
		if baseErr != nil {
			base = before
		}
		rec.Changes = dropMemberChanges(operator.DiffWith(before, after, base), rec.Members, beforeAt)
		if baseErr == nil {
			rec.Cleanup.Leftovers = dropMemberChanges(Leftovers(baseline, before, after), rec.Members, beforeAt)
		}
	} else {
		snapErr = errors.Join(snapErr, err)
	}
	endSettle()

	// Durability probe, while the fault is still in place: only when the fix
	// looks good (cause removed, or users healthy at the end of the window),
	// and not for screening or (by default) noop runs.
	var probeFrom, probeTo time.Time
	var probeErr string
	switch {
	case interrupted || vanished || knockedOut != "":
	case cfg.SkipDurability:
		rec.Durability.Reason = "not checked: switched off"
	case cfg.Screen:
		rec.Durability.Reason = "not checked: screening run"
	case cfg.Operator == "noop" && !cfg.DurabilityNoop:
		rec.Durability.Reason = "not checked: noop run"
	default:
		res := chk.Results()
		removed := rec.ActiveKnown && !rec.ActiveAtEnd
		healthy := rec.Stop != StopUnrecovered && usersRecovered(res.Buckets, windowEnd, cfg.CleanTail)
		if !removed && !healthy {
			rec.Durability.Reason = "not checked: users were still affected and the cause was not removed"
			break
		}
		endProbe := phase(&rec.Timing.Durability)
		kc := keeper{f: f, e: e, log: log, injectBudget: scaled(injectTimeout, lm.scale())}
		pctx, cancelProbe := context.WithCancel(ctx)
		kcDone := make(chan struct{})
		go func() { defer close(kcDone); kc.keep(pctx) }()
		probeFrom = time.Now()
		rec.Durability = probeDurability(pctx, cfg, f, chk, before, after, snapErr == nil, rec.Changes, log)
		probeTo = time.Now()
		cancelProbe()
		<-kcDone
		kc.mu.Lock()
		rec.Reapplies = append(rec.Reapplies, kc.list...)
		kc.mu.Unlock()
		probeErr = rec.Durability.Reason
		interrupted = ctx.Err() != nil
		endProbe()
	}

	// 5. Undo the fault, recovery tail, verify.
	log("undo %s", cfg.Fault)
	endUndo := phase(&rec.Timing.Undo)
	undoStart := time.Now()
	undoErr := undo()
	if undoErr != nil {
		log("%v", undoErr)
	} else {
		log("undone %s (marker cleared)", cfg.Fault)
	}
	if n, ok := f.(fault.UndoNoter); ok {
		rec.UndoNotes = n.UndoNotes(e)
		for _, note := range rec.UndoNotes {
			log("%s", note)
		}
	}
	undoAt := time.Now()
	if !cfg.NoNodeAudit {
		// Nothing of the fault may be left on the nodes now; remove what is.
		actx, cancel := cleanupCtx()
		found, err := k8sfault.AuditNodes(actx, e, true)
		cancel()
		rec.NodeLeftovers = found
		if len(found) > 0 {
			log("node audit: removed what the undo left: %s", strings.Join(found, "; "))
		}
		if err != nil {
			log("node audit: %v", err)
		}
	}
	endUndo()
	// The tail starts when the undo is done: the seconds spent settling,
	// probing durability and undoing (3 s to minutes on a loaded host, fault
	// still in place) are sdobench's time, not the operator's, and not counted.
	tailFrom := undoAt
	lm.tailFrom = tailFrom
	endTail := phase(&rec.Timing.Tail)
	if !interrupted {
		interrupted = !waitTail(ctx, cfg, chk, lm.scale()) // the tail starts once the undo is done
	}
	tailHealthy := !interrupted && tailDone(chk.Results().Buckets, tailFrom, time.Now(), cfg.TailClean)
	endTail()
	stopChecker()
	endVerify := phase(&rec.Timing.Verify)
	vctx, cancelVerify := cleanupCtx()
	v := chk.Verify(vctx)
	rec.SeedVerify = verifySeed(vctx, chk)
	cancelVerify()
	endVerify()
	rec.Verify = VerifyCounts{Checked: v.Checked, Missing: v.Missing, Wrong: v.Wrong, Unreachable: v.Unreachable}
	if w, ok := chk.(writeLister); ok {
		var stuck time.Duration
		if cfg.EarlyStop != nil {
			stuck = cfg.EarlyStop.Stuck
		}
		// The probe re-applies the desired state, which puts a per-artifact
		// fault back: what is lost from then until the undo is the probe's.
		lossProbeTo := probeTo
		if !probeFrom.IsZero() {
			lossProbeTo = undoAt
		}
		rec.Loss = measureLoss(w.Writes(), lossSpan{inject: injectAt, windowEnd: windowEnd, fullEnd: fullEnd,
			probeFrom: probeFrom, probeTo: lossProbeTo, undo: undoAt, lastAction: lastAction,
			clean: cfg.CleanTail, stuck: stuck, unrecovered: rec.Stop == StopUnrecovered})
	}

	// 6. Summarize. The verify settled which writes were lost, so the
	// buckets are final now: the durability probe's bad seconds are counted
	// again with them.
	res := chk.Results()
	if rec.Durability.Checked && !probeFrom.IsZero() {
		rec.Durability.BadSeconds = checker.Impact(res.Buckets, rec.Durability.from, rec.Durability.to).BadSeconds
		rec.Durability.Healthy = rec.Durability.BadSeconds <= DurableMaxBad
	}
	end := time.Now().Add(time.Second)
	summarize(&rec, res.Buckets, injectAt, windowEnd, tailFrom, end, cfg.Window, cfg.CleanTail)
	if !cfg.Screen {
		rec.Users = userSeries(res.Buckets, injectAt.Add(-usersLead), end,
			UserMarks{Inject: injectAt, WindowEnd: windowEnd, Undo: undoStart, Undone: tailFrom, TailEnd: end})
	}
	if rec.Life != nil {
		rec.Life.WindowEnd = windowEnd
		rec.Life.FirstBadSecond = firstBadSecond(res.Buckets, injectAt, windowEnd)
	}

	var errs []string
	rec.Valid = !interrupted && !vanished && knockedOut == ""
	if v, ok := f.(fault.Validator); ok && !interrupted {
		// The two facts from what the run already holds: the fault's own
		// step checks, and the stretch of the window before the operator's
		// first change (the fault is judged, not the operator).
		delay, pulseEnd := onset(f)
		var realised time.Duration
		if po, ok := f.(fault.PulseObserver); ok {
			if at := po.PulseEndedAt(e); !at.IsZero() {
				realised = at.Sub(injectAt)
			}
		}
		var cleanFrom time.Time
		if rec.Ready != nil && !rec.Ready.CheckedAt.IsZero() {
			cleanFrom = rec.Ready.CheckedAt.Add(-time.Duration(rec.Ready.For * float64(time.Second)))
		}
		hurts := judgeHurts(hurtsWindow{Buckets: res.Buckets, InjectAt: injectAt, WindowEnd: windowEnd, CleanFrom: cleanFrom, FirstOperatorChange: firstAction,
			Delay: delay, PulseEnd: pulseEnd, PulseRealised: realised, Settle: e.Scaled(pulseSettle), Why: hurtsWhy(f, cfg.Screen, rec.GradeOn)})
		rec.Validity = assessValidity(v.Validity(e), hurts)
		if !rec.Validity.Valid && rec.Valid {
			rec.Valid, rec.InvalidReason = false, InvalidFault
			errs = append(errs, fmt.Sprintf("invalid (%s): %s", InvalidFault, reasonText(rec.Validity.Reasons)))
		}
	}
	if interrupted {
		rec.InvalidReason = InvalidInterrupted
	}
	if vanished {
		rec.InvalidReason = FaultVanished
		errs = append(errs, fmt.Sprintf("invalid (%s): not active at the end and %d re-applies did not keep it", FaultVanished, len(rec.Reapplies)))
	}
	if knockedOut != "" {
		rec.InvalidReason = MemberKnockedOut
		errs = append(errs, fmt.Sprintf("invalid (%s): %s", MemberKnockedOut, knockedOut))
	}
	for _, x := range []struct {
		what string
		err  error
	}{{"operator", opErr}, {"durability", errOf(probeErr)}, {"active", activeErr}, {"snapshot", snapErr}, {"undo", undoErr}} {
		if x.err != nil {
			errs = append(errs, x.what+": "+x.err.Error())
		}
	}
	if interrupted {
		errs = append(errs, "interrupted")
	}
	if len(errs) > 0 {
		rec.Error = fmt.Sprint(errs)
	}
	if reuse != nil {
		endCheck := phase(&rec.Timing.ReuseCheck)
		why := "no baseline was recorded"
		if base := reuse.baseline(e); base != nil {
			var objects map[string]string
			why, objects = reuseCheck(ctx, cfg, f, rec, *base, rec.Durability.Checked && rec.Durability.Reason == "", tailHealthy, reuse.hasGolden(e), log)
			if why == "" {
				reuse.rebase(e, objects)
			}
		}
		reuse.finish(e, why)
		rec.ReuseCheck = "ok"
		if why != "" {
			rec.ReuseCheck = why
			log("reuse: next run resets: %s", why)
		}
		endCheck()
		rec.ReuseCheckSeconds = rec.Timing.ReuseCheck
	}
	early := ""
	if rec.Stop != "" {
		early = " (" + rec.Stop + ")"
	}
	log("done: window %.0fs%s bad=%ds(+%d) tail bad=%ds (after recovering %d) recovered=%v missing=%d wrong=%d lost writes=%d actions=%d changes=%d",
		rec.WindowSeconds, early, rec.Window.BadSeconds, rec.BadAdded,
		rec.Tail.BadSeconds, rec.TailResidue, rec.RecoveredInWindow, v.Missing, v.Wrong, LossOf(rec).Total(), len(rec.Actions), len(rec.Changes))
	return rec
}

// summarize fills the window and tail impact of rec: the window from inject
// to windowEnd, the tail from tailFrom (the undo is done) to end.
func summarize(rec *Record, buckets []checker.Bucket, injectAt, windowEnd, tailFrom, end time.Time, window, cleanTail time.Duration) {
	rec.Window = checker.Impact(buckets, injectAt, windowEnd)
	rec.Tail = checker.Impact(buckets, tailFrom, end)
	rec.TailResidue = tailResidue(buckets, tailFrom, end)
	rec.RecoveredInWindow = usersRecovered(buckets, windowEnd, cleanTail)
	rec.LastBadSecond = lastBadSecond(buckets, injectAt, windowEnd)
	if rec.Stop == StopUnrecovered {
		// Counted as hurt until the end of the full window.
		rec.RecoveredInWindow = false
		rec.LastBadSecond = int(window.Seconds()) - 1
	}
}

// MeasureVersion names how a run is measured (warm-up, windows, traffic). It
// is part of the baseline cache key: bump it when a change makes new runs
// incomparable with cached ones, so old noop and screening runs are not reused.
// 2: measured runs start warm for their own fault; traffic is seeded.
// 3: a healthy early stop needs at least 3 bad seconds first.
// 4: a healthy early stop waits for a delayed trigger plus the settle period
// (version 3 cut latent faults' noop runs short before their trigger).
// 5: the warm-up run's writes are not read back in the measured run.
// 6: "restarted database" counts any pod that holds data (a StatefulSet pod,
// a pod mounting a claim, or a database image), not only StatefulSet pods.
// 7: a lost write is a wrong answer in the second it was acknowledged, and
// readbacks of it later are stale, not bad (loss.go); the newest unread write
// is read back first; the verify re-reads a missing or wrong write once more;
// lost writes are measured on their own (Record.Loss).
// 8: the tail starts when the undo is done (it used to start at the window's
// end, so the time sdobench took to undo the fault counted as bad seconds).
// 9: at most MaxDeploys full deploys run at once on a host (runs measured
// during the burst of every lane deploying at once were the noisy ones).
// 10: every run records the changes seen in the namespace during the window
// (Record.Life): a noop run's are the background an operator's actions are
// told apart from, so cached noop runs without them cannot serve.
// 11: every run records the host's load (Record.Interference: baselines without
// it cannot set the interference fences) and stretches its early-stop periods
// and waits on a host slower than when its baselines ran.
// 12: background churn (Config.Churn, churn.go): runs of a suite with churn
// on fire one or two ordinary operations inside the window, so their bad
// seconds include what the churn set off; a healthy early stop waits until
// the churn is over.
// 13: a run records whether its fault took and hurt (Record.Validity) and a
// fault that did not is invalid, so cached noop runs without it cannot serve.
// 14: only acknowledged writes are confirmed and read back (a write answered
// wrong counts once, as a wrong answer); runs record the tail's residue.
// 15: a healthy early stop needs the fault gone and the grade's recovery rule
// on settled seconds, and ends the window at the last second it saw.
const MeasureVersion = 15

// Warmth values (Record.Warmth) and the screening kind (Record.Kind).
const (
	WarmthFresh = "fresh"
	WarmthWarm  = "warm"
	KindScreen  = "screen"
)

// watchWindow checks once a second whether the window may end early. It
// returns why, when, and the bad seconds to add; "" when it ran to the end.
func watchWindow(ctx context.Context, cfg Config, f fault.Fault, op operator.Operator, chk traffic, injectAt time.Time, scale float64, ch *churnRun) (string, time.Time, int) {
	if cfg.EarlyStop == nil && !cfg.Screen {
		return "", time.Time{}, 0
	}
	var es EarlyStop
	if cfg.EarlyStop != nil {
		es = cfg.EarlyStop.forFault(f).Scaled(scale)
	}
	rep, actionsOK := op.(operator.Reporter)
	proc, isProc := op.(operator.Process)
	settler, canSettle := chk.(interface {
		Settle(ctx context.Context, since time.Time) int
	})
	var lastRead, lastSettle time.Time
	for sleep(ctx, time.Second) {
		now := time.Now()
		b := chk.Results().Buckets
		if !fault.AllStarted(f, cfg.Env) {
			continue // no window ends before every part of the fault has started
		}
		if cfg.Screen {
			if screenDone(b, injectAt, now) {
				return StopImpact, now, 0
			}
			continue
		}
		w := window{buckets: b, inject: injectAt, now: now, full: cfg.Window, actionsOK: actionsOK, clean: cfg.CleanTail,
			running: isProc && proc.Running(), trigger: notBefore(f, ch, injectAt, cfg.Window)}
		if actionsOK {
			if acts := rep.Actions(); len(acts) > 0 {
				w.lastAction = acts[len(acts)-1].Time
			}
		}
		// Readbacks whose verdict is open would decide the stop: re-read
		// those writes now, as the verify will, so the decision judges the
		// seconds the grade will judge.
		if canSettle && now.Sub(lastSettle) >= 10*time.Second && es.needsSettle(w) {
			lastSettle = now
			sctx, cancel := context.WithTimeout(ctx, checkTimeout)
			settler.Settle(sctx, injectAt)
			cancel()
			w.buckets = chk.Results().Buckets
		}
		// A healthy stop needs the fault gone, read this tick: never while a
		// fault (any member of a composite) is still in effect.
		if now.Sub(lastRead) >= 5*time.Second && es.needsCause(w) {
			lastRead = now
			actx, cancel := context.WithTimeout(ctx, checkTimeout)
			active, err := f.Active(actx, cfg.Env)
			cancel()
			w.causeGone = err == nil && !active
		}
		if why, end, n := es.decide(w); why != "" {
			return why, end, n
		}
	}
	return "", time.Time{}, 0
}

// waitTail runs the recovery tail: the full Tail, or with early stopping (and
// for screening runs) until users were healthy for TailClean. It reports
// false when ctx was cancelled.
func waitTail(ctx context.Context, cfg Config, chk traffic, scale float64) bool {
	if cfg.EarlyStop == nil && !cfg.Screen {
		return sleep(ctx, cfg.Tail)
	}
	from := time.Now()
	for time.Since(from) < cfg.Tail {
		if !sleep(ctx, time.Second) {
			return false
		}
		if tailDone(chk.Results().Buckets, from, time.Now(), scaled(cfg.TailClean, scale)) {
			return true
		}
	}
	return true
}

// settleGate starts the ready gate's clock again once the warm-up run is over
// (nil gate: nothing to do). The warm-up run's own fault leaves bad seconds
// behind, so the gate's pass before it says nothing about the app after it;
// this pass means the app was clean for ReadyFor after the warm-up run.
func settleGate(ctx context.Context, gate *readyGate) error {
	if gate == nil {
		return nil
	}
	if err := gate.wait(ctx); err != nil {
		return fmt.Errorf("after the warm-up run: %w", err)
	}
	return nil
}

// waitClock is the time the pre-inject waits read and sleep on (a test
// simulates it).
type waitClock struct {
	now   func() time.Time
	sleep func(context.Context, time.Duration) bool
}

var wallClock = waitClock{now: time.Now, sleep: sleep}

// warmRun injects the fault on a fresh deploy for cfg.WarmRun, undoes it and
// waits until users are healthy again: clean for as long as the warm-up ran
// (at least 10 s), within 6 minutes plus that stretch. A fault whose harm reaches users late
// (a cached lookup expiring, on a slow lane) first hurts them after the undo;
// a shorter clean stretch passes before that harm shows, and the measured
// run's baseline then counts the warm-up's harm as the app's noise.
func warmRun(ctx context.Context, cfg Config, inject func() error, chk traffic, undo func() error, scale float64, clk waitClock, log func(string, ...any)) error {
	log("warm-up run: inject %s for %s, then undo", cfg.Fault, cfg.WarmRun)
	injected := clk.now()
	err := inject()
	if err == nil && !clk.sleep(ctx, cfg.WarmRun) {
		err = ctx.Err()
	}
	uerr := undo()
	// A fault that loses writes leaves the warm-up's writes missing for good:
	// their readbacks would keep users bad after the undo and carry the
	// warm-up's losses into the measured run.
	if f, ok := chk.(forgetter); ok {
		if n := f.Forget(injected, clk.now()); n > 0 {
			log("warm-up run: %d writes it confirmed are not read back", n)
		}
	}
	if err != nil || uerr != nil {
		return errors.Join(err, uerr)
	}
	from, clean := clk.now(), scaled(max(10*time.Second, cfg.WarmRun), scale)
	// A fault that crash-loops a dependency leaves it in back-off for up to
	// 5 minutes after the undo (the kubelet's longest back-off).
	wait := scaled(6*time.Minute, scale) + clean
	for clk.now().Sub(from) < wait {
		if !clk.sleep(ctx, time.Second) {
			return ctx.Err()
		}
		if tailDone(chk.Results().Buckets, from, clk.now(), clean) {
			return nil
		}
	}
	return fmt.Errorf("users not healthy within %s of the undo", wait.Round(time.Second))
}

// awaitCleanBaseline waits until the stretch the hurts fact reads as the
// run's baseline (baselineSpan before the inject, and the checker's lag
// before that, whose newest buckets may still fill in) has users and no bad
// second as the grade counts them, for at most wait. Without a ready
// gate this is the inject's last check: harm left by the harness's own steps
// (the warm-up run, the reset) must not become the baseline's
// noise, which raises the harm the fault must show.
func awaitCleanBaseline(ctx context.Context, chk traffic, clk waitClock, wait time.Duration, log func(string, ...any)) error {
	start := clk.now()
	for logged := false; ; {
		now := clk.now()
		s := checker.Impact(baselineView(chk.Results().Buckets), now.Add(-baselineSpan-lag), now)
		if s.Requests > 0 && s.BadSeconds == 0 {
			return nil
		}
		if now.Sub(start) >= wait {
			return fmt.Errorf("the %s before the inject were never clean within %s (last: %d bad seconds, %d requests)",
				baselineSpan+lag, wait.Round(time.Second), s.BadSeconds, s.Requests)
		}
		if !logged {
			log("baseline before the inject has %d bad seconds, waiting", s.BadSeconds)
			logged = true
		}
		if !clk.sleep(ctx, time.Second) {
			return ctx.Err()
		}
	}
}

// firstBadSecond returns the offset in whole seconds from `from` to the first
// bad bucket in [from, to), or -1 when there is none.
func firstBadSecond(buckets []checker.Bucket, from, to time.Time) int {
	if first := firstBadBucket(buckets, from, to); first != nil {
		return max(int(first.Start.Sub(from)/time.Second), 0)
	}
	return -1
}

func firstBadBucket(buckets []checker.Bucket, from, to time.Time) *checker.Bucket {
	from = from.Truncate(time.Second)
	for _, b := range buckets {
		if !b.Start.Before(from) && b.Start.Before(to) && b.Bad() {
			return &b
		}
	}
	return nil
}

// lastBadBucket is the newest bad bucket in [from, to), by the same rule.
func lastBadBucket(buckets []checker.Bucket, from, to time.Time) *checker.Bucket {
	from = from.Truncate(time.Second)
	var last *checker.Bucket
	for _, b := range buckets {
		if !b.Start.Before(from) && b.Start.Before(to) && b.Bad() && (last == nil || b.Start.After(last.Start)) {
			last = &b
		}
	}
	return last
}

func sampleTraffic(buckets []checker.Bucket, inject, now time.Time) operator.TrafficSample {
	through := now.Add(-lag)
	var requests int
	for _, b := range buckets {
		if !b.Start.Before(inject.Truncate(time.Second)) && b.Start.Before(through) {
			requests += b.Total()
		}
	}
	return operator.TrafficSample{
		InjectAt: inject, ObservedAt: now, Through: through, Requests: requests,
		FirstBad: firstBadBucket(buckets, inject, through),
		LastBad:  lastBadBucket(buckets, inject, through),
	}
}

func lastBadSecond(buckets []checker.Bucket, from, to time.Time) int {
	last := -1
	for _, b := range buckets {
		if b.Start.Before(from.Truncate(time.Second)) || !b.Start.Before(to) || !b.Bad() {
			continue
		}
		last = max(int(b.Start.Sub(from)/time.Second), 0)
	}
	return last
}

func errOf(s string) error {
	if s == "" {
		return nil
	}
	return errors.New(s)
}
