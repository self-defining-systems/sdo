package bench

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// HostOps is how the manager reaches one host: start a step there detached,
// see how the host's steps stand, and bring a finished step's files home.
type HostOps interface {
	// Start writes the step into <staging>/<lane>/<id>/step.json and starts it detached.
	Start(ctx context.Context, s Step) error
	// Probe reports how the given steps stand (lane -> step id), the host's
	// 5-minute load and the in-flight markers in the given sdobench checkouts.
	Probe(ctx context.Context, steps map[string]string, sdobench []string) (Probe, error)
	// Fetch copies a finished step's directory to dest and checks it against its manifest.
	Fetch(ctx context.Context, lane, id, dest string) error
	// Salvage copies what a step that ended without a result left to dest, beside what is there already (an entry that
	// exists is kept). A step directory that is gone is no error.
	Salvage(ctx context.Context, lane, id, dest string) error
	// Put copies directory src of the root to run/ in the directory of a step that is about to start.
	Put(ctx context.Context, lane, id, src string) error
	// Clean removes a step's staging directory (only after Fetch or Salvage).
	Clean(ctx context.Context, lane, id string) error
	// Kill ends a running step (its process group): TERM, then KILL after a few seconds. A step that is not there
	// is no error.
	Kill(ctx context.Context, lane, id string) error
	// Stage makes an input of the root available on the host and returns its path there.
	Stage(ctx context.Context, root Root, in Input) (string, error)
	// GC removes from the host's staging every lane directory, step directory and staged input not in
	// keep (paths relative to the staging directory) and returns what it removed.
	GC(ctx context.Context, keep []string) ([]string, error)
	// ReconcileLedger releases the host's lane-ledger entries whose lane left the inventory or whose cluster is gone
	// (a ledger entry is held only while its owner exists) and returns the lanes released.
	ReconcileLedger(ctx context.Context, req LedgerReq) ([]string, error)
}

// LedgerReq is what a host needs to reconcile its lane ledger: the ledger's place and the lanes that exist.
type LedgerReq struct {
	State  string        // the ledger directory ("": the user's default on the host)
	Shared bool          // the directory is shared on purpose
	Lanes  []string      // every lane of the inventory on this host
	Grace  time.Duration // entries younger than this are kept
}

// kindClusters lists the kind clusters on this machine; env is KEY=VALUE added to the environment.
func kindClusters(env []string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), clusterCheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kind", "get", "clusters")
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, n := range strings.Fields(string(out)) {
		live[n] = true
	}
	return live, nil
}

// reconcileLedger runs the reconciliation on this machine (the host's own verb and the local transport).
func reconcileLedger(req LedgerReq, env []string, log func(string, ...any)) ([]string, error) {
	known := map[string]bool{}
	for _, l := range req.Lanes {
		known[l] = true
	}
	a := CPUAllocator{Dir: req.State, Shared: req.Shared, Log: log, Live: func() (map[string]bool, error) { return kindClusters(env) }}
	return a.ReconcileLanes(known, req.Grace)
}

// Step states a probe reports.
const (
	StepRunning  = "running"  // the step holds its lane's step lock
	StepFinished = "finished" // result.json is written
	StepDead     = "dead"     // no result and nobody holds the lock: it was killed
)

// Probe is what a host's probe returns.
type Probe struct {
	Load5 float64 `json:"load5"`
	// Cores is the host's CPU count (0: not reported); a host whose steps run on the manager's machine is gated by its
	// load per core.
	Cores int `json:"cores,omitempty"`
	// CPUPressure is the machine's CPU pressure, "some" avg300 in percent (/proc/pressure/cpu); nil when the kernel has
	// no PSI (or the host binary predates the reading). It gates an eks host's manager machine (ManagerGate).
	CPUPressure *float64          `json:"cpu_psi_some_avg300,omitempty"`
	Free        int64             `json:"free_bytes"`
	Steps       map[string]string `json:"steps"`
	Inflight    []string          `json:"inflight,omitempty"`
	// Phases is the latest phase of each step (phase.json); a host binary from before phases reports none.
	Phases map[string]*Phase `json:"phases,omitempty"`
	// Canary is the host health reading (hosthealth.go); nil when the transport takes none.
	Canary *Canary `json:"canary,omitempty"`
}

// startGrace is how long a step that does not hold its lock yet counts as starting, not dead (a var for tests).
var startGrace = 30 * time.Second

// procDir is where the probe reads the kernel's load and pressure (a var for tests).
var procDir = "/proc"

// ProbeStaging reads the steps' states under staging on this machine.
func ProbeStaging(staging string, steps map[string]string, sdobench []string) Probe {
	p := Probe{Steps: map[string]string{}, Cores: runtime.NumCPU()}
	for lane, id := range steps {
		dir := filepath.Join(staging, lane, id)
		switch {
		case fileExists(filepath.Join(dir, "manifest.json")):
			p.Steps[lane] = StepFinished
		case lockHeld(filepath.Join(staging, lane, "step.lock")):
			p.Steps[lane] = StepRunning
		case fileExists(filepath.Join(dir, "step.json")) && time.Since(modTime(filepath.Join(dir, "step.json"))) < startGrace:
			p.Steps[lane] = StepRunning // just started, not holding its lock yet
		default:
			p.Steps[lane] = StepDead
		}
		var ph Phase
		if p.Steps[lane] != StepFinished && readJSON(filepath.Join(dir, phaseFile), &ph) == nil {
			if p.Phases == nil {
				p.Phases = map[string]*Phase{}
			}
			p.Phases[lane] = &ph
		}
	}
	var fs syscall.Statfs_t
	if err := os.MkdirAll(staging, 0o755); err == nil && syscall.Statfs(staging, &fs) == nil {
		p.Free = int64(fs.Bavail) * int64(fs.Bsize)
	}
	if b, err := os.ReadFile(filepath.Join(procDir, "loadavg")); err == nil {
		if f := strings.Fields(string(b)); len(f) >= 2 {
			p.Load5, _ = strconv.ParseFloat(f[1], 64)
		}
	}
	p.CPUPressure = readCPUPressure(filepath.Join(procDir, "pressure", "cpu"))
	for _, fz := range sdobench {
		ms, _ := filepath.Glob(filepath.Join(fz, "results", "state", "inflight", "*.json"))
		for _, m := range ms {
			p.Inflight = append(p.Inflight, strings.TrimSuffix(filepath.Base(m), ".json"))
		}
	}
	return p
}

// readCPUPressure is the "some" avg300 of a PSI file (percent); nil when it cannot be read.
func readCPUPressure(path string) *float64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) == 0 || f[0] != "some" {
			continue
		}
		for _, kv := range f[1:] {
			if v, ok := strings.CutPrefix(kv, "avg300="); ok {
				if x, err := strconv.ParseFloat(v, 64); err == nil {
					return &x
				}
			}
		}
	}
	return nil
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func modTime(p string) time.Time {
	st, err := os.Stat(p)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

func lockHeld(p string) bool {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// NewStepID names a step: <kind>-<UTC time>-<random>.
func NewStepID(kind string) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%s-%s", kind, time.Now().UTC().Format("20060102T150405"), hex.EncodeToString(b))
}

// detach is the shell line that starts a step so that it outlives whoever started it.
func detach(bin, stepPath string, prefix ...string) string {
	dir := filepath.Dir(stepPath)
	// setsid -f forks at once and every descriptor of the step is redirected, so the caller (an ssh session)
	// returns while the step runs; no part of the line is left in the background holding the caller's output.
	return fmt.Sprintf("cd %s && setsid -f %s%s step %s > %s 2>&1 < /dev/null", shellQuote(dir), strings.Join(prefix, ""), shellQuote(bin), shellQuote(stepPath), shellQuote(filepath.Join(dir, "runner.out")))
}

// localHost runs steps on the manager's machine.
type localHost struct {
	staging  string
	bin      string // sdobench-bench (the manager's own executable)
	health   HealthThresholds
	mins     map[string]int64 // kernel minimums to read (kernelmin.go)
	env      []string         // KEY=VALUE of the host's env
	noCanary bool             // an eks host has no kernel to probe (eks.go)
}

func (h localHost) Start(ctx context.Context, s Step) error {
	dir := filepath.Join(h.staging, s.Lane, s.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	platform, err := InstallPlatformScripts(h.staging)
	if err != nil {
		return err
	}
	s.Platform = platform
	p := filepath.Join(dir, "step.json")
	if err := writeJSON(p, s); err != nil {
		return err
	}
	return exec.CommandContext(ctx, "sh", "-c", detach(h.bin, p, laneExecPrefix(s))).Run()
}

func (h localHost) Kill(ctx context.Context, lane, id string) error {
	return exec.CommandContext(ctx, "sh", "-c", killScript(filepath.Join(h.staging, lane, id, "step.json"), stepKillGrace)).Run()
}

func (h localHost) Probe(ctx context.Context, steps map[string]string, sdobench []string) (Probe, error) {
	p := ProbeStaging(h.staging, steps, sdobench)
	if !h.noCanary {
		p.Canary, _ = localCanary(ctx, h.health.ProbeTimeout, h.mins)
	}
	return p, nil
}

func (h localHost) Fetch(_ context.Context, lane, id, dest string) error {
	return fetchDir(filepath.Join(h.staging, lane, id), dest)
}

// fetchDir copies src to dest through a temporary directory and checks the copy against src's manifest.
func fetchDir(src, dest string) error {
	var m []ManifestEntry
	if err := readJSON(filepath.Join(src, "manifest.json"), &m); err != nil {
		return err
	}
	tmp := dest + ".partial"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := copyTree(src, tmp, true); err != nil {
		return err
	}
	if err := VerifyManifest(tmp, m); err != nil {
		return fmt.Errorf("copy of %s: %w", src, err)
	}
	_ = os.RemoveAll(dest)
	return os.Rename(tmp, dest)
}

func (h localHost) Put(_ context.Context, lane, id, src string) error {
	return copyTree(src, filepath.Join(h.staging, lane, id, "run"), true)
}

func (h localHost) Salvage(_ context.Context, lane, id, dest string) error {
	src := filepath.Join(h.staging, lane, id)
	if _, err := os.Stat(src); os.IsNotExist(err) {
		return nil
	}
	tmp := dest + ".partial"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := copyTree(src, tmp, true); err != nil {
		return err
	}
	return mergeInto(tmp, dest)
}

// mergeInto moves the entries of src into dest, keeping the ones dest has already, and removes src.
func mergeInto(src, dest string) error {
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	for _, e := range ents {
		to := filepath.Join(dest, e.Name())
		if _, err := os.Lstat(to); err == nil {
			continue
		}
		if err := os.Rename(filepath.Join(src, e.Name()), to); err != nil {
			return err
		}
	}
	return os.RemoveAll(src)
}

func (h localHost) Clean(_ context.Context, lane, id string) error {
	return os.RemoveAll(filepath.Join(h.staging, lane, id))
}

func (h localHost) Stage(_ context.Context, root Root, in Input) (string, error) {
	return root.path(in.Path), nil
}

// GCStaging removes under staging every <lane>/<entry> and inputs/<sha> not in keep; keep may name a whole lane.
func GCStaging(staging string, keep []string) []string {
	kept := map[string]bool{}
	for _, k := range keep {
		kept[k] = true
	}
	var removed []string
	lanes, _ := os.ReadDir(staging)
	for _, l := range lanes {
		if !l.IsDir() || isPlatformEntry(l.Name()) || kept[l.Name()] {
			continue
		}
		ents, _ := os.ReadDir(filepath.Join(staging, l.Name()))
		for _, e := range ents {
			rel := filepath.Join(l.Name(), e.Name())
			if kept[rel] {
				continue
			}
			if l.Name() == "inputs" && strings.HasSuffix(e.Name(), ".partial") {
				continue
			}
			if os.RemoveAll(filepath.Join(staging, rel)) == nil {
				removed = append(removed, rel)
			}
		}
	}
	return removed
}

func (h localHost) ReconcileLedger(_ context.Context, req LedgerReq) ([]string, error) {
	return reconcileLedger(req, h.env, nil)
}

func (h localHost) GC(_ context.Context, keep []string) ([]string, error) {
	return GCStaging(h.staging, keep), nil
}
