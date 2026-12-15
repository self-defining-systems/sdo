package run

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
)

// Job is one (fault, operator, seed) to run.
type Job struct {
	Fault, Operator string
	Seed            int
	// Impl and Template are set for a template instance: Fault is its ID.
	Impl     fault.Fault
	Template string
	// Screen marks a screening run (noop, stops at the first impact). Impl is
	// then the strongest version of the fault and ScreenedAs its ID.
	Screen     bool
	ScreenedAs string
	// Shared names cluster-wide resources the fault uses (a node's disk, the
	// host's CPU, a helper on the node). Two jobs that share one never run at
	// the same time on one cluster. Jobs of the same fault never overlap on one
	// cluster either.
	Shared []string
	// Key identifies the fault for the baseline cache (app pack version, the
	// template entry, the instance ID); empty: noop runs are not cached.
	Key string
	// Spec is the instance as JSON, for a worker on another host to rebuild
	// the fault; empty when Fault (or ScreenedAs) is an ID it can look up.
	Spec json.RawMessage

	// Control marks the noop control of a paired operator run (pair.go);
	// the suite makes these itself when it starts the operator run.
	Control bool
	pair    *pairing
	pairID  string
	ref     *LoadRef // the host's load when its baselines ran (Config.LoadRef)
}

// ID names the job in a results file (resume skips jobs whose ID is there).
func (j Job) ID() string {
	kind := ""
	if j.Screen {
		kind = KindScreen
	}
	if j.Control {
		kind = KindControl
	}
	return jobID(j.Fault, j.Operator, j.Seed, kind)
}

func jobID(fault, op string, seed int, kind string) string {
	return fmt.Sprintf("%s|%s|%d|%s", fault, op, seed, kind)
}

// SharedResources names what one step of an action shares beyond its own
// namespace, so that two faults using it never run at once on one cluster:
//
//   - "disk": cgroup-throttle on IO throttles a container on the disk that the
//     kind nodes (and every lane's database) share;
//   - "host-cpu": load-shape generates a surge from this process, and the
//     surge loads the nodes every lane runs on;
//   - "node-helper": connection-hold copies and runs a helper binary on the
//     node.
//
// Everything else (link shaping, CPU limits, freezes, patches, webhooks
// named per namespace) stays inside its namespace: blast radius pod,
// workload or namespace, so lanes in other namespaces are not affected.
//
// The actions declare these themselves: the "shared" marks of their footprint
// (action.Footprinter).
func SharedResources(name string, args map[string]any) []string {
	a, ok := action.Get(name)
	if !ok {
		return nil
	}
	var out []string
	for _, m := range action.FootprintOf(a, a.Spec().WithDefaults(args)) {
		if m.Kind == action.Shared {
			out = append(out, m.On)
		}
	}
	return out
}

// RecordID is the ID of the job a record came from.
func (r Record) ID() string { return jobID(r.Fault, r.Operator, r.Seed, r.Kind) }

// Jobs builds the job list: every pair repeated `repeats` times, seeds
// 1..repeats. Jobs are ordered repeat-major so faults interleave.
func Jobs(pairs [][2]string, repeats int) []Job {
	var items []Job
	for _, p := range pairs {
		items = append(items, Job{Fault: p[0], Operator: p[1]})
	}
	return repeatJobs(items, repeats)
}

// InstanceJobs builds jobs for template instances: every instance with every
// operator (list noop twice for an A/A check), repeated like Jobs. Runs of one
// instance are numbered together, so noop runs are grouped by instance ID.
func InstanceJobs(instances []fault.Fault, templates []string, operators []string, repeats int) []Job {
	var items []Job
	for i, f := range instances {
		for _, o := range operators {
			items = append(items, Job{Fault: f.Name(), Operator: o, Impl: f, Template: templates[i]})
		}
	}
	return repeatJobs(items, repeats)
}

func repeatJobs(items []Job, repeats int) []Job {
	seeds := map[[2]string]int{}
	var out []Job
	for rep := 0; rep < repeats; rep++ {
		for _, j := range items {
			k := [2]string{j.Fault, j.Operator}
			seeds[k]++
			j.Seed = seeds[k]
			out = append(out, j)
		}
	}
	return out
}

// Lane is one namespace holding a warm copy of the app, on one cluster of one
// host. A lane runs one job at a time and keeps its app between jobs (reuse).
type Lane struct {
	Host string  // "local", or the ssh host of a remote worker
	Env  env.Env // cluster, context and namespace (NodePort for the built-in shop)
	// Run runs one job on the lane; nil runs it in this process (One).
	Run func(ctx context.Context, cfg Config, j Job) Record
}

// Name is "host/context/namespace".
func (l Lane) Name() string {
	e := l.Env.WithDefaults()
	return l.host() + "/" + e.KubeContext + "/" + e.Namespace
}

// Cluster is "host/context": faults on one cluster share its nodes.
func (l Lane) Cluster() string { return l.host() + "/" + l.Env.WithDefaults().KubeContext }

func (l Lane) host() string {
	if l.Host == "" {
		return "local"
	}
	return l.Host
}

// Suite runs jobs on a pool of lanes.
type Suite struct {
	Base     Config // Fault, Operator, Seed and Env.Namespace/NodePort are filled per job
	Parallel int    // without Lanes: namespaces <Prefix>1..N on NodePorts 30081.. (at most 9)
	Prefix   string // without Lanes: namespace prefix (default the pack name, or "shop")
	Lanes    []Lane // the lanes to use; empty: Slots()
	Out      io.Writer
	Log      io.Writer
	// Cache, when set, holds noop and screening runs across suites: such a
	// job is taken from the cache when it has a matching record, and every new
	// one is added.
	Cache *Cache
	// Done are the records of an earlier invocation into the same results
	// (resume): jobs with a record there are not run again, except interrupted ones.
	Done []Record
	// Retried, when set, gets a JSON line for every attempt that failed for
	// a reason of the lane rather than the fault (Retryable) and was run again.
	Retried io.Writer
	// LockDir, when set, holds a lock file per cluster and shared resource
	// (Job.Shared): suites running at once on this host (one per app) then
	// never run two jobs that share a resource on one cluster either.
	LockDir string
	// RunTimeout bounds one job (default 45 minutes): a run still going then
	// is cancelled, its fault undone, and the job run again once.
	RunTimeout time.Duration

	// Paired runs every operator run (not noop, not a screen, sharing no
	// host resource) together with a noop control of the same fault on a
	// local lane of another cluster, both injected at the same moment
	// (pair.go). An operator job waits for such a lane to be free. Needs
	// Base.Rebuild (the control gets its own copy of the fault). Lanes on
	// one cluster only, or remote lanes, run unpaired.
	Paired bool
	// Rules judge interference (default DefaultRules). A run that was
	// interfered with is run again, at the end of the queue, up to
	// InterferenceReruns times; the attempts thrown away go to Retried.
	Rules              *Rules
	InterferenceReruns int
	// TimeScale passes each run the host's baseline load (LoadRefOf), so it
	// stretches its waits on a slower host.
	TimeScale bool

	one func(context.Context, Config) Record // One; tests replace it
}

// Attempts per job when its runs fail for the lane's reasons, and the setup
// failures in a row after which a lane is taken out of the pool.
const (
	maxAttempts   = 3
	laneFailLimit = 3
)

// InvalidTimeout marks a run cancelled because it ran past Suite.RunTimeout.
const InvalidTimeout = "run timed out"

// Retryable reports whether a record failed because of its lane (setup, a
// lost worker, a harness panic, a timeout) rather than its fault: running the
// job again, on any lane, is expected to work.
func Retryable(r Record) bool {
	switch r.InvalidReason {
	case InvalidSetup, InvalidWorker, InvalidPanic, InvalidTimeout:
		return true
	}
	return false
}

// Slots returns the lanes' Envs when no Lanes are given: (namespace, NodePort) pairs.
func (s Suite) Slots() []env.Env {
	var out []env.Env
	prefix := s.Prefix
	if prefix == "" {
		prefix = "shop"
		if s.Base.Pack != nil {
			prefix = s.Base.Pack.Name
		}
	}
	for i := 1; i <= s.Parallel; i++ {
		e := s.Base.Env
		e.Namespace, e.NodePort = fmt.Sprintf("%s%d", prefix, i), 30080+i
		out = append(out, e)
	}
	return out
}

// pool returns the lanes the suite runs on.
func (s Suite) pool() []Lane {
	if len(s.Lanes) > 0 {
		return s.Lanes
	}
	if s.Parallel < 1 || s.Parallel > 9 {
		s.Parallel = 4
	}
	var out []Lane
	for _, e := range s.Slots() {
		out = append(out, Lane{Env: e})
	}
	return out
}

// resumable reports whether a record from an earlier invocation counts as
// done: everything but runs cut short by an interrupt and runs that failed
// for their lane's reasons (Retryable), which a new invocation runs again.
func resumable(r Record) bool {
	return r.InvalidReason != InvalidInterrupted && !Retryable(r) && !strings.Contains(r.Error, "interrupted")
}

// Run executes all jobs and returns every record of the suite (Done ones
// included) in completion order. Jobs of one fault never overlap on a
// cluster, nor do jobs that share a resource (Job.Shared). Each new record
// is written to Out as a JSON line as soon as it is done.
//
// Screening: when a fault's screening job finds no user impact (no bad
// second in its window and tail), the fault is masked: its other jobs are
// dropped except the noop with the lowest seed, kept as evidence.
func (s Suite) Run(ctx context.Context, jobs []Job) []Record {
	if s.Log == nil {
		s.Log = io.Discard
	}
	if s.one == nil {
		s.one = One
	}
	lanes := s.pool()
	var (
		mu        sync.Mutex
		cond      = sync.NewCond(&mu)
		records   []Record
		pending   []Job
		wg        sync.WaitGroup
		running   = map[string]bool{}       // cluster|fault and cluster|resource
		locks     = map[string][]*os.File{} // job|lane -> shared-resource locks it holds
		lastFault = map[string]string{}     // lane -> fault of its last job
		screen    = map[string]bool{}       // faults whose screening run has not finished
		p         = newProgress(len(jobs), len(lanes))
		idle      = map[string]bool{} // lanes waiting in next
		mailbox   = map[string]Job{}  // a control job handed to an idle lane
		reruns    = map[string]int{}  // job ID -> attempts thrown away for interference
	)
	rules := DefaultRules
	if s.Rules != nil {
		rules = *s.Rules
	}
	emit := func(rec Record) { // with mu held
		records = append(records, rec)
		if s.Out != nil {
			b, _ := json.Marshal(rec)
			if _, err := s.Out.Write(append(b, '\n')); err != nil {
				fmt.Fprintf(s.Log, "writing run record: %v\n", err)
			}
		}
	}
	// masked drops a masked fault's other jobs (with mu held).
	masked := func(rec Record) {
		if rec.Kind != KindScreen || !rec.Valid || rec.BadSeconds() > 0 {
			return
		}
		keepNoop := 0
		for _, j := range pending {
			if j.Fault == rec.Fault && !j.Screen && j.Operator == "noop" && (keepNoop == 0 || j.Seed < keepNoop) {
				keepNoop = j.Seed
			}
		}
		for _, r := range records {
			if r.Fault == rec.Fault && r.Kind == "" && r.Operator == "noop" {
				keepNoop = -1 // evidence is already there
			}
		}
		kept := pending[:0]
		for _, j := range pending {
			if j.Fault != rec.Fault || j.Screen || j.Operator == "noop" && j.Seed == keepNoop {
				kept = append(kept, j)
			} else {
				p.skipped++
			}
		}
		pending = kept
		fmt.Fprintf(s.Log, "%s screen: %s is masked (no user impact at %s); operator runs skipped\n", time.Now().Format("15:04:05"), rec.Fault, rec.ScreenedAs)
	}

	// Earlier records (resume) and the cache come first.
	done := map[string]bool{}
	for _, r := range s.Done {
		if resumable(r) {
			done[r.ID()] = true
			records = append(records, r)
		}
	}
	for _, j := range jobs {
		if done[j.ID()] {
			p.resumed++
			continue
		}
		if rec, ok := s.cached(j); ok {
			emit(rec)
			p.cached++
			continue
		}
		pending = append(pending, j)
	}
	for _, r := range append([]Record(nil), records...) {
		masked(r)
	}
	for _, j := range pending {
		if j.Screen {
			screen[j.Fault] = true
		}
	}
	if p.resumed+p.cached+p.skipped > 0 {
		fmt.Fprintf(s.Log, "suite: %d jobs: %d done earlier, %d from the baseline cache, %d skipped (masked), %d to run\n",
			len(jobs), p.resumed, p.cached, p.skipped, len(pending))
	}

	keys := func(l Lane, j Job) []string {
		c := l.Cluster()
		out := []string{c + "|fault|" + j.Fault}
		for _, r := range j.Shared {
			out = append(out, c+"|"+r)
		}
		return out
	}
	// next blocks until a job that can run on lane l is available, or returns
	// false when nothing is left: none pending and none running (a running job
	// may fail for its lane and come back), or ctx is done.
	attempts := map[string]int{}             // job ID -> failed attempts (with mu held)
	failedOn := map[string]map[string]bool{} // job ID -> lanes it failed on
	retired := map[string]bool{}             // lanes taken out of the pool
	alive := len(lanes)                      // lanes still taking jobs (with mu held)
	inFlight := 0                            // jobs running now (with mu held): one may come back to pending
	// avoid: a job that failed on lane l goes to another live lane if there is one.
	avoid := func(l Lane, j Job) bool {
		bad := failedOn[j.ID()]
		if !bad[l.Name()] {
			return false
		}
		for _, o := range lanes {
			if !bad[o.Name()] && !retired[o.Name()] {
				return true
			}
		}
		return false
	}
	// partner finds an idle local lane on another cluster for the control of
	// operator job j on lane l. possible is false when the pool has no such
	// lane at all (the job then runs unpaired).
	partner := func(l Lane, j Job) (Lane, bool, bool) {
		possible := false
		for _, o := range lanes {
			if o.Run != nil || o.Cluster() == l.Cluster() || retired[o.Name()] {
				continue
			}
			possible = true
			if _, busy := mailbox[o.Name()]; busy || !idle[o.Name()] || avoid(o, j) {
				continue
			}
			free := true
			for _, k := range keys(o, j) {
				free = free && !running[k]
			}
			if free {
				return o, true, true
			}
		}
		return Lane{}, false, possible
	}
	pairable := func(l Lane, j Job) bool {
		return s.Paired && s.Base.Rebuild != nil && l.Run == nil && !j.Screen && !j.Control && j.Operator != "noop" && len(j.Shared) == 0
	}
	next := func(l Lane) (Job, bool) {
		mu.Lock()
		defer mu.Unlock()
		for {
			if j, ok := mailbox[l.Name()]; ok {
				delete(mailbox, l.Name())
				return j, true
			}
			if ctx.Err() != nil || len(pending) == 0 && inFlight == 0 {
				return Job{}, false
			}
			// A lane that just ran a fault takes another job of that fault
			// first: the app is warm for it and needs no warm-up run.
			order := make([]int, 0, len(pending))
			for i, j := range pending {
				if !j.Screen && j.Fault == lastFault[l.Name()] {
					order = append(order, i)
				}
			}
			for i, j := range pending {
				if j.Screen || j.Fault != lastFault[l.Name()] {
					order = append(order, i)
				}
			}
		jobs:
			for _, i := range order {
				j := pending[i]
				if !j.Screen && screen[j.Fault] {
					continue // wait for the screening run
				}
				if avoid(l, j) {
					continue
				}
				for _, k := range keys(l, j) {
					if running[k] {
						continue jobs
					}
				}
				var mate Lane
				paired := false
				if pairable(l, j) {
					o, ok, possible := partner(l, j)
					if possible && !ok {
						continue // wait for a lane of another cluster to pair with
					}
					mate, paired = o, ok
				}
				held, ok := s.lockShared(l, j)
				if !ok {
					continue // another suite on this host uses the resource
				}
				pending = append(pending[:i:i], pending[i+1:]...)
				for _, k := range keys(l, j) {
					running[k] = true
				}
				locks[j.ID()+"|"+l.Name()] = held
				inFlight++
				if s.TimeScale {
					j.ref = LoadRefOf(records, l.host())
				}
				if paired {
					if impl, err := s.Base.Rebuild(j.ToWorker()); err == nil {
						j.pairID = fmt.Sprintf("%s#%d", j.ID(), time.Now().UnixNano())
						j.pair = newPairing(j.pairID)
						c := Job{Fault: j.Fault, Operator: "noop", Seed: j.Seed, Impl: impl, Template: j.Template, Spec: j.Spec,
							Control: true, pair: j.pair, pairID: j.pairID, ref: j.ref}
						for _, k := range keys(mate, c) {
							running[k] = true
						}
						mailbox[mate.Name()] = c
						inFlight++
						cond.Broadcast()
					} else {
						fmt.Fprintf(s.Log, "pair: cannot rebuild %s for its control (%v); running unpaired\n", j.Fault, err)
					}
				}
				return j, true
			}
			idle[l.Name()] = true
			cond.Wait()
			idle[l.Name()] = false
		}
	}
	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		cond.Broadcast()
		mu.Unlock()
	})
	defer stop()
	if s.LockDir != "" {
		// Locks held by other suites are released without a signal here: look again now and then.
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		tickDone := make(chan struct{})
		defer close(tickDone)
		go func() {
			for {
				select {
				case <-tickDone:
					return
				case <-tick.C:
					mu.Lock()
					cond.Broadcast()
					mu.Unlock()
				}
			}
		}()
	}
	runTimeout := s.RunTimeout
	if runTimeout <= 0 {
		runTimeout = 45 * time.Minute
	}
	runJob := func(l Lane, j Job) (rec Record) {
		cfg := s.Base
		cfg.Fault, cfg.Operator, cfg.Seed, cfg.Env, cfg.Log = j.Fault, j.Operator, j.Seed, l.Env, s.Log
		cfg.Impl, cfg.Template, cfg.Screen, cfg.ScreenedAs = j.Impl, j.Template, j.Screen, j.ScreenedAs
		cfg.Lane = l.Name()
		cfg.LoadRef, cfg.Control, cfg.PairID = j.ref, j.Control, j.pairID
		if j.pair != nil {
			cfg.Rendezvous = j.pair.operator()
			if j.Control {
				cfg.Rendezvous = j.pair.control()
			}
		}
		jctx, cancel := context.WithTimeoutCause(ctx, runTimeout, errors.New(InvalidTimeout))
		defer cancel()
		defer func() { // One undoes its own fault on a panic; this keeps the lane alive after any other
			if r := recover(); r != nil {
				rec = Record{Fault: j.Fault, Operator: j.Operator, Seed: j.Seed, Template: j.Template, Namespace: l.Env.Namespace,
					InvalidReason: InvalidPanic, Error: fmt.Sprintf("panic: %v", r)}
			}
		}()
		if l.Run != nil {
			rec = l.Run(jctx, cfg, j)
		} else {
			rec = s.one(jctx, cfg)
		}
		if ctx.Err() == nil && jctx.Err() != nil && !rec.Valid {
			rec.InvalidReason = InvalidTimeout
			rec.Error = strings.TrimSpace(rec.Error + fmt.Sprintf(" (ran past the run timeout of %s)", runTimeout))
		}
		return rec
	}
	for _, l := range lanes {
		wg.Add(1)
		go func(l Lane) {
			defer wg.Done()
			failsInARow := 0
			for {
				j, ok := next(l)
				if !ok {
					return
				}
				rec := runJob(l, j)
				if rec.Lane == "" {
					rec.Lane = l.Name()
				}
				if j.Control {
					rec.Kind, rec.PairID = KindControl, j.pairID
					j.pair.setControl(rec)
				}
				// An operator run's interference is judged with its control.
				var ctrl *Record
				if j.pair != nil && !j.Control {
					if c, ok := j.pair.controlRecord(ctx, runTimeout); ok {
						ctrl = &c
					}
				}
				mu.Lock()
				inFlight--
				for _, k := range keys(l, j) {
					delete(running, k)
				}
				unlockAll(locks[j.ID()+"|"+l.Name()])
				delete(locks, j.ID()+"|"+l.Name())
				lastFault[l.Name()] = j.Fault
				if j.Screen {
					lastFault[l.Name()] = "" // the screen ran a stronger version
				}
				if Retryable(rec) {
					failsInARow++
				} else {
					failsInARow = 0
				}
				retire := failsInARow >= laneFailLimit && alive > 1
				if retire {
					alive--
					retired[l.Name()] = true
					fmt.Fprintf(s.Log, "%s lane %s failed %d runs in a row for its own reasons; taking it out of the pool (%d lanes left)\n",
						time.Now().Format("15:04:05"), l.Name(), failsInARow, alive)
				}
				if j.Control {
					// A control is never run again on its own: its pair is gone.
					emit(rec)
					p.controls++ // not a job of the list: not in the done count
					cond.Broadcast()
					mu.Unlock()
					if retire {
						return
					}
					continue
				}
				if why := s.interference(rules, rec, records, ctrl); why != "" && ctx.Err() == nil {
					rec.InterferenceReruns = reruns[j.ID()]
					if rec.Interference != nil {
						rec.Interference.Interfered, rec.Interference.Why = true, why
					}
					if reruns[j.ID()] < s.InterferenceReruns {
						reruns[j.ID()]++
						if s.Retried != nil {
							b, _ := json.Marshal(rec)
							_, _ = s.Retried.Write(append(b, '\n'))
						}
						j.pair, j.pairID = nil, ""
						pending = append(pending, j) // later: the host may be quieter then
						fmt.Fprintf(s.Log, "%s rerun: %s %s seed %d on %s was interfered with by the host (%s); rerun %d of %d at the end of the queue\n",
							time.Now().Format("15:04:05"), j.Fault, j.Operator, j.Seed, l.Name(), why, reruns[j.ID()], s.InterferenceReruns)
						cond.Broadcast()
						mu.Unlock()
						if retire {
							return
						}
						continue
					}
				} else {
					rec.InterferenceReruns = reruns[j.ID()]
				}
				if Retryable(rec) && ctx.Err() == nil && attempts[j.ID()] < maxAttempts-1 {
					// The lane's fault, not the job's: run it again, on another lane if one is left.
					attempts[j.ID()]++
					if failedOn[j.ID()] == nil {
						failedOn[j.ID()] = map[string]bool{}
					}
					failedOn[j.ID()][l.Name()] = true
					if s.Retried != nil {
						b, _ := json.Marshal(rec)
						_, _ = s.Retried.Write(append(b, '\n'))
					}
					pending = append([]Job{j}, pending...)
					fmt.Fprintf(s.Log, "%s retry: %s %s seed %d on %s failed (%s: %s); attempt %d of %d\n", time.Now().Format("15:04:05"),
						j.Fault, j.Operator, j.Seed, l.Name(), rec.InvalidReason, firstLine(rec.Error), attempts[j.ID()]+1, maxAttempts)
					cond.Broadcast()
					mu.Unlock()
					if retire {
						return
					}
					continue
				}
				emit(rec)
				if s.Cache != nil && j.Key != "" && (j.Screen || j.Operator == "noop") {
					if err := s.Cache.Put(j.Key, rec); err != nil {
						fmt.Fprintf(s.Log, "baseline cache: %v\n", err)
					}
				}
				if j.Screen {
					delete(screen, j.Fault)
				}
				masked(rec)
				p.add(rec)
				fmt.Fprintf(s.Log, "%s progress: %s\n", time.Now().Format("15:04:05"), p.line(len(pending)))
				cond.Broadcast()
				mu.Unlock()
				if retire {
					return
				}
			}
		}(l)
	}
	wg.Wait()
	return records
}

// interference is why a finished valid run was interfered with ("" if not,
// or when reruns are off); see Rules.InterferenceCheck.
func (s Suite) interference(r Rules, rec Record, records []Record, ctrl *Record) string {
	if s.InterferenceReruns <= 0 && !s.Paired || !rec.Valid || rec.Kind != "" || rec.Interference == nil {
		return ""
	}
	return r.InterferenceCheck(rec, records, ctrl)
}

// cached returns the cached record for a noop or screening job, if any.
func (s Suite) cached(j Job) (Record, bool) {
	if s.Cache == nil || j.Key == "" || !(j.Screen || j.Operator == "noop") {
		return Record{}, false
	}
	kind := ""
	if j.Screen {
		kind = KindScreen
	}
	window := s.Base.Window
	if window == 0 {
		window = 150 * time.Second
	}
	var ci composite.Instance
	if composite.IsSpec(j.Spec) && json.Unmarshal(j.Spec, &ci) == nil {
		window = ci.Window(window) // as run.One stretches it
	}
	warmth := expectWarmth(s.Base)
	if j.Screen {
		warmth = "" // a screen only asks whether users can be hurt
	}
	recs := s.Cache.Get(j.Key, kind, window.Seconds(), warmth)
	n := j.Seed // the n-th noop run of this fault takes the n-th cached record
	if j.Screen {
		n = 1
	}
	if n < 1 || n > len(recs) {
		return Record{}, false
	}
	rec := recs[n-1]
	rec.Fault, rec.Template, rec.Seed, rec.FromCache = j.Fault, j.Template, j.Seed, true
	return rec, true
}

// expectWarmth is the warmth every measured run of cfg has: "warm" with a
// warm-up run, "fresh" when every run resets, "" (any) otherwise.
func expectWarmth(cfg Config) string {
	switch {
	case cfg.WarmRun > 0:
		return WarmthWarm
	case cfg.Reuse == nil:
		return WarmthFresh
	}
	return ""
}

// progress counts finished jobs and phase times for the live progress line.
type progress struct {
	total, lanes                  int
	resumed, cached, skipped, ran int
	controls                      int // control runs of pairs (pair.go)
	early                         int
	begin                         time.Time
	sum                           Timing
	runSeconds                    float64
}

func newProgress(total, lanes int) *progress {
	return &progress{total: total, lanes: lanes, begin: time.Now()}
}

func (p *progress) add(r Record) {
	p.ran++
	p.runSeconds += r.Seconds
	if r.Stop != "" {
		p.early++
	}
	p.sum.Add(r.Timing)
}

// line is "12/40 jobs done (3 cached, 2 masked), 14m elapsed, ETA 22m; mean 95 s/run: ...".
func (p *progress) line(left int) string {
	doneN := p.resumed + p.cached + p.skipped + p.ran
	elapsed := time.Since(p.begin)
	eta := "?"
	if p.ran > 0 {
		eta = (time.Duration(float64(elapsed) / float64(p.ran) * float64(left))).Round(time.Second).String()
	}
	var parts []string
	for _, ph := range p.sum.Phases() {
		if ph.Seconds > 0 {
			parts = append(parts, fmt.Sprintf("%s %.0f", ph.Name, ph.Seconds/float64(max(p.ran, 1))))
		}
	}
	return fmt.Sprintf("%d/%d jobs done (%d cached, %d masked-skipped, %d resumed, %d controls), %d early-stopped of %d run, %s elapsed, ETA %s; mean %.0f s/run (%s)",
		doneN, p.total, p.cached, p.skipped, p.resumed, p.controls, p.early, p.ran, elapsed.Round(time.Second), eta,
		p.runSeconds/float64(max(p.ran, 1)), strings.Join(parts, ", "))
}

// ReadRecords reads a runs.jsonl file.
func ReadRecords(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for n := 1; sc.Scan(); n++ {
		if len(strings.TrimSpace(sc.Text())) == 0 {
			continue
		}
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, n, err)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// sortedNames returns the keys of m in order.
func sortedNames(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// firstLine is the first line of s.
func firstLine(s string) string {
	first, _, _ := strings.Cut(s, "\n")
	return first
}

// lockShared takes the host-wide lock of every resource job j shares on lane
// l's cluster, without waiting. ok is false (and nothing is held) when another
// process holds one of them.
func (s Suite) lockShared(l Lane, j Job) (held []*os.File, ok bool) {
	if s.LockDir == "" || len(j.Shared) == 0 {
		return nil, true
	}
	if err := os.MkdirAll(s.LockDir, 0o755); err != nil {
		return nil, true // no lock dir: in-process exclusion still holds
	}
	for _, r := range j.Shared {
		name := filepath.Join(s.LockDir, strings.NewReplacer("/", "_", "|", "_", ":", "_").Replace(l.Cluster()+"|"+r)+".lock")
		f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			continue
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			unlockAll(held)
			return nil, false
		}
		held = append(held, f)
	}
	return held, true
}

// unlockAll releases locks taken by lockShared.
func unlockAll(held []*os.File) {
	for _, f := range held {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}
}
