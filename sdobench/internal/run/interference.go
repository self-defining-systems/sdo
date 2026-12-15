package run

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Interference is what the host and the cluster were like during a run,
// measured from outside the app: how much the CPU, memory and disk were
// contended, how fast a fixed piece of work ran, how long the API server and
// the kubelets took to answer, and how long pods took to be scheduled and
// started. A host shared with other work (a CI server) is slower at some
// times than at others; a run measured while it is much slower than when its
// baselines were measured is not comparable with them (grading: interfered).
type Interference struct {
	// Before is the reset and warm-up up to the inject, Window the operator
	// window, Tail the recovery tail; Measured is inject to the end of the
	// tail, the part whose bad seconds are graded.
	Before   LoadStats `json:"before"`
	Window   LoadStats `json:"window"`
	Tail     LoadStats `json:"tail"`
	Measured LoadStats `json:"measured"`
	// Pods: scheduling and start latency of the pods created in the run's
	// namespace during the run (seconds).
	Pods PodLatency `json:"pods"`
	// TimeScale is the factor the run's waits and timeouts were stretched by
	// (1: none; at most MaxTimeScale), from the slowdown seen before inject
	// compared with the reference the suite passed (Config.LoadRef).
	TimeScale float64 `json:"time_scale,omitempty"`
	// Interfered and Why are set by grading (and by the suite when it decides
	// to run a job again): the run's load was above what the baselines saw.
	Interfered bool   `json:"interfered,omitempty"`
	Why        string `json:"why,omitempty"`
}

// LoadStats summarizes the samples of one span, signal by signal.
type LoadStats struct {
	Samples int `json:"samples"`
	// Host-wide: CPU, memory and IO pressure (PSI "some" avg10, %), load
	// average per CPU, busy and steal (% of all CPU time).
	HostCPU  Stat `json:"host_cpu_psi"`
	HostMem  Stat `json:"host_mem_psi"`
	HostIO   Stat `json:"host_io_psi"`
	LoadCPU  Stat `json:"load_per_cpu"`
	Busy     Stat `json:"busy"`
	Steal    Stat `json:"steal"`
	NodeCPU  Stat `json:"node_cpu_psi"` // the kind node containers' own cgroups (highest node)
	NodeMem  Stat `json:"node_mem_psi"`
	NodeIO   Stat `json:"node_io_psi"`
	Probe    Stat `json:"probe_ms"`   // a fixed CPU work unit in this process (ms)
	API      Stat `json:"api_ms"`     // API server /readyz round trip through kubectl (ms)
	Kubelet  Stat `json:"kubelet_ms"` // a kubelet's /healthz through the API server proxy (ms)
	Failures int  `json:"probe_failures,omitempty"`
}

// Stat is one signal over a span. N is 0 when the signal was not available.
type Stat struct {
	N    int     `json:"n,omitempty"`
	Mean float64 `json:"mean,omitempty"`
	P50  float64 `json:"p50,omitempty"`
	P90  float64 `json:"p90,omitempty"`
	Max  float64 `json:"max,omitempty"`
}

// PodLatency is the scheduling (created to scheduled) and start (scheduled
// to the first container running) latency of pods created during a run.
type PodLatency struct {
	Pods     int     `json:"pods,omitempty"`
	SchedP50 float64 `json:"sched_p50,omitempty"`
	SchedMax float64 `json:"sched_max,omitempty"`
	StartP50 float64 `json:"start_p50,omitempty"`
	StartMax float64 `json:"start_max,omitempty"`
}

// LoadSample is one reading of every signal; a signal that could not be read
// is NaN.
type LoadSample struct {
	At                       time.Time
	HostCPU, HostMem, HostIO float64
	LoadCPU, Busy, Steal     float64
	NodeCPU, NodeMem, NodeIO float64
	Probe, API, Kubelet      float64
}

// loadSignals names the signals of a LoadStats with accessors, in a fixed
// order (the report and the interference test go through them).
var loadSignals = []struct {
	Name string
	Of   func(*LoadStats) *Stat
	In   func(LoadSample) float64
}{
	{"host cpu psi", func(s *LoadStats) *Stat { return &s.HostCPU }, func(x LoadSample) float64 { return x.HostCPU }},
	{"host mem psi", func(s *LoadStats) *Stat { return &s.HostMem }, func(x LoadSample) float64 { return x.HostMem }},
	{"host io psi", func(s *LoadStats) *Stat { return &s.HostIO }, func(x LoadSample) float64 { return x.HostIO }},
	{"load per cpu", func(s *LoadStats) *Stat { return &s.LoadCPU }, func(x LoadSample) float64 { return x.LoadCPU }},
	{"busy %", func(s *LoadStats) *Stat { return &s.Busy }, func(x LoadSample) float64 { return x.Busy }},
	{"steal %", func(s *LoadStats) *Stat { return &s.Steal }, func(x LoadSample) float64 { return x.Steal }},
	{"node cpu psi", func(s *LoadStats) *Stat { return &s.NodeCPU }, func(x LoadSample) float64 { return x.NodeCPU }},
	{"node mem psi", func(s *LoadStats) *Stat { return &s.NodeMem }, func(x LoadSample) float64 { return x.NodeMem }},
	{"node io psi", func(s *LoadStats) *Stat { return &s.NodeIO }, func(x LoadSample) float64 { return x.NodeIO }},
	{"probe ms", func(s *LoadStats) *Stat { return &s.Probe }, func(x LoadSample) float64 { return x.Probe }},
	{"api ms", func(s *LoadStats) *Stat { return &s.API }, func(x LoadSample) float64 { return x.API }},
	{"kubelet ms", func(s *LoadStats) *Stat { return &s.Kubelet }, func(x LoadSample) float64 { return x.Kubelet }},
}

// statOf summarizes values (NaN left out).
func statOf(vals []float64) Stat {
	var v []float64
	for _, x := range vals {
		if !math.IsNaN(x) {
			v = append(v, x)
		}
	}
	if len(v) == 0 {
		return Stat{}
	}
	sort.Float64s(v)
	sum := 0.0
	for _, x := range v {
		sum += x
	}
	return Stat{N: len(v), Mean: round2(sum / float64(len(v))), P50: round2(quantile(v, 0.5)), P90: round2(quantile(v, 0.9)), Max: round2(v[len(v)-1])}
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

// quantile of sorted values, linear between the two nearest ranks.
func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	pos := q * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	return sorted[lo] + (sorted[hi]-sorted[lo])*(pos-float64(lo))
}

// summarizeLoad summarizes the samples taken in [from, to).
func summarizeLoad(samples []LoadSample, from, to time.Time) LoadStats {
	var in []LoadSample
	for _, s := range samples {
		if !s.At.Before(from) && s.At.Before(to) {
			in = append(in, s)
		}
	}
	out := LoadStats{Samples: len(in)}
	for _, sig := range loadSignals {
		vals := make([]float64, len(in))
		for i, s := range in {
			vals[i] = sig.In(s)
		}
		*sig.Of(&out) = statOf(vals)
	}
	return out
}

// LoadRef is what the host was like when the baselines were measured: the
// upper quartile, over the baseline runs, of each run's median probe time
// and API round trip before inject (the upper quartile, so the ordinary
// spread of the baselines does not stretch anything). A run compares its own readings with it to know
// how much slower the host is now (Config.LoadRef, TimeScale).
type LoadRef struct {
	Probe float64 `json:"probe_ms"`
	API   float64 `json:"api_ms"`
	Runs  int     `json:"runs"`
}

// MaxTimeScale bounds how far waits and timeouts are stretched on a slow
// host: a hang must still end.
const MaxTimeScale = 3.0

// timeScale is the slowdown now against ref, bounded to [1, MaxTimeScale]:
// the API round trip's p50 over the recent samples against the reference.
// Rollouts, restarts and undos wait on the control plane, which is what the
// API round trip measures; the CPU probe is recorded but not used here (it
// is two-valued on a large host: ~11 or ~36 ms depending on the core). With
// no reference or no recent samples it is 1.
func timeScale(ref *LoadRef, recent LoadStats) float64 {
	if ref == nil {
		return 1
	}
	s := 1.0
	if ref.API > 0 && recent.API.N > 0 {
		s = max(s, recent.API.P50/ref.API)
	}
	return math.Round(min(s, MaxTimeScale)*100) / 100
}

// scaled stretches d by the factor s (at least 1).
func scaled(d time.Duration, s float64) time.Duration {
	if s <= 1 {
		return d
	}
	return time.Duration(float64(d) * s)
}

// LoadRefOf is the reference of the baseline runs in records on one host
// (the lane's first component; "" any): valid noop runs with load readings
// before their inject that were not themselves interfered.
func LoadRefOf(records []Record, host string) *LoadRef {
	var probe, api []float64
	for _, r := range records {
		if r.Operator != "noop" || r.Kind != "" || !r.Valid || r.Interference == nil || r.Interference.Interfered {
			continue
		}
		if host != "" && hostOf(r) != host {
			continue
		}
		b := r.Interference.Before
		if b.Probe.N > 0 {
			probe = append(probe, b.Probe.P50)
		}
		if b.API.N > 0 {
			api = append(api, b.API.P50)
		}
	}
	if len(probe) == 0 && len(api) == 0 {
		return nil
	}
	sort.Float64s(probe)
	sort.Float64s(api)
	ref := &LoadRef{Runs: max(len(probe), len(api))}
	if len(probe) > 0 {
		ref.Probe = round2(quantile(probe, 0.75))
	}
	if len(api) > 0 {
		ref.API = round2(quantile(api, 0.75))
	}
	return ref
}

// hostOf is the host a record ran on: the first part of its lane name.
func hostOf(r Record) string {
	h, _, _ := strings.Cut(r.Lane, "/")
	if h == "" {
		return "local"
	}
	return h
}

// loadEvery is how often the sampler reads the signals (a var for tests).
var loadEvery = 5 * time.Second

// loadSampler reads the load signals every loadEvery until stopped.
type loadSampler struct {
	src loadSource
	mu  sync.Mutex
	all []LoadSample
}

// loadSource reads one sample (hostLoad; tests fake it).
type loadSource interface {
	sample(ctx context.Context) LoadSample
}

func (s *loadSampler) run(ctx context.Context) {
	for {
		x := s.src.sample(ctx)
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		s.all = append(s.all, x)
		s.mu.Unlock()
		if !sleep(ctx, loadEvery) {
			return
		}
	}
}

func (s *loadSampler) samples() []LoadSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]LoadSample(nil), s.all...)
}

// recent summarizes the samples of the last d.
func (s *loadSampler) recent(d time.Duration) LoadStats {
	now := time.Now()
	return summarizeLoad(s.samples(), now.Add(-d), now.Add(time.Second))
}

// hostLoad reads the signals of the host this process runs on and of the
// lane's kind cluster. The kind nodes are containers on this host (sdobench
// runs next to its cluster: locally or as a worker on the remote host), so
// /proc and the nodes' cgroups are read directly; the API server and a
// kubelet are asked through kubectl.
type hostLoad struct {
	e     env.Env
	root  string // "/" in production; a fake tree in tests
	nodes []string
	next  int
	prevT []float64 // last /proc/stat cpu line
	cg    []string  // cgroup directories of the kind node containers
	probe func() float64
}

func newHostLoad(ctx context.Context, e env.Env) *hostLoad {
	h := &hostLoad{e: e, root: "/", probe: cpuProbe}
	nctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if out, err := e.Exec(nctx, "docker", "ps", "-q", "--no-trunc", "--filter", "label=io.x-k8s.kind.cluster="+e.WithDefaults().KindCluster); err == nil {
		for _, id := range strings.Fields(string(out)) {
			if d := h.cgroupOf(id); d != "" {
				h.cg = append(h.cg, d)
			}
		}
	}
	if out, err := e.Exec(nctx, "kubectl", "--context", e.WithDefaults().KubeContext, "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}"); err == nil {
		h.nodes = strings.Fields(string(out))
	}
	return h
}

// cgroupOf finds the cgroup v2 directory of a docker container (systemd or
// cgroupfs driver); "" when there is none to read.
func (h *hostLoad) cgroupOf(id string) string {
	for _, p := range []string{
		filepath.Join(h.root, "sys/fs/cgroup/system.slice", "docker-"+id+".scope"),
		filepath.Join(h.root, "sys/fs/cgroup/docker", id),
	} {
		if _, err := os.Stat(filepath.Join(p, "cpu.pressure")); err == nil {
			return p
		}
	}
	return ""
}

func (h *hostLoad) sample(ctx context.Context) LoadSample {
	nan := math.NaN()
	x := LoadSample{At: time.Now(), HostCPU: nan, HostMem: nan, HostIO: nan, LoadCPU: nan, Busy: nan, Steal: nan,
		NodeCPU: nan, NodeMem: nan, NodeIO: nan, Probe: nan, API: nan, Kubelet: nan}
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(h.root, p))
		if err != nil {
			return ""
		}
		return string(b)
	}
	x.HostCPU = psiSome(read("proc/pressure/cpu"))
	x.HostMem = psiSome(read("proc/pressure/memory"))
	x.HostIO = psiSome(read("proc/pressure/io"))
	if f := strings.Fields(read("proc/loadavg")); len(f) > 0 {
		if l, err := strconv.ParseFloat(f[0], 64); err == nil {
			x.LoadCPU = round2(l / float64(runtime.NumCPU()))
		}
	}
	if t := cpuTimes(read("proc/stat")); t != nil {
		if h.prevT != nil {
			x.Busy, x.Steal = cpuShares(h.prevT, t)
		}
		h.prevT = t
	}
	for i, file := range []string{"cpu.pressure", "memory.pressure", "io.pressure"} {
		v := nan
		for _, d := range h.cg {
			b, err := os.ReadFile(filepath.Join(d, file))
			if err != nil {
				continue
			}
			if p := psiSome(string(b)); !math.IsNaN(p) && (math.IsNaN(v) || p > v) {
				v = p
			}
		}
		switch i {
		case 0:
			x.NodeCPU = v
		case 1:
			x.NodeMem = v
		case 2:
			x.NodeIO = v
		}
	}
	if h.probe != nil {
		x.Probe = h.probe()
	}
	ctxName := h.e.WithDefaults().KubeContext
	timed := func(args ...string) float64 {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		t0 := time.Now()
		if _, err := h.e.Exec(cctx, "kubectl", append([]string{"--context", ctxName}, args...)...); err != nil {
			return nan
		}
		return round2(float64(time.Since(t0).Microseconds()) / 1000)
	}
	x.API = timed("get", "--raw", "/readyz")
	if len(h.nodes) > 0 {
		n := h.nodes[h.next%len(h.nodes)]
		h.next++
		x.Kubelet = timed("get", "--raw", "/api/v1/nodes/"+n+"/proxy/healthz")
	}
	return x
}

// psiSome reads "some avg10=X" from a pressure file; NaN when absent.
func psiSome(s string) float64 {
	for _, line := range strings.Split(s, "\n") {
		if !strings.HasPrefix(line, "some ") {
			continue
		}
		for _, f := range strings.Fields(line) {
			if v, ok := strings.CutPrefix(f, "avg10="); ok {
				if x, err := strconv.ParseFloat(v, 64); err == nil {
					return x
				}
			}
		}
	}
	return math.NaN()
}

// cpuTimes is the aggregate "cpu" line of /proc/stat (user nice system idle
// iowait irq softirq steal ...), nil when absent.
func cpuTimes(stat string) []float64 {
	for _, line := range strings.Split(stat, "\n") {
		f := strings.Fields(line)
		if len(f) < 9 || f[0] != "cpu" {
			continue
		}
		var out []float64
		for _, v := range f[1:] {
			x, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return nil
			}
			out = append(out, x)
		}
		return out
	}
	return nil
}

// cpuShares is the busy and steal share (%) of the CPU time between two
// /proc/stat readings. Idle is idle + iowait.
func cpuShares(prev, cur []float64) (busy, steal float64) {
	if len(prev) < 8 || len(cur) < 8 {
		return math.NaN(), math.NaN()
	}
	var total float64
	for i := 0; i < 8; i++ {
		total += cur[i] - prev[i]
	}
	if total <= 0 {
		return math.NaN(), math.NaN()
	}
	idle := (cur[3] - prev[3]) + (cur[4] - prev[4])
	st := cur[7] - prev[7]
	return round2(100 * (total - idle - st) / total), round2(100 * st / total)
}

// cpuProbe times a fixed piece of CPU work (hashing 1 MiB, three times, the
// median in ms) on a locked OS thread. On an idle host it takes a few ms; it
// grows with CPU contention (run-queue waits), lower clocks and memory
// bandwidth taken by others.
func cpuProbe() float64 {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	buf := make([]byte, 1<<20)
	var t [3]float64
	for i := range t {
		t0 := time.Now()
		for j := 0; j < 4; j++ {
			sum := sha256.Sum256(buf)
			buf[j] = sum[0]
		}
		t[i] = float64(time.Since(t0).Microseconds()) / 1000
	}
	sort.Float64s(t[:])
	return round2(t[1])
}

// podLatency reads the pods of the namespace and summarizes the scheduling
// and start latency of those created in [from, to).
func podLatency(ctx context.Context, e env.Env, from, to time.Time) PodLatency {
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := e.Kubectl(cctx, "get", "pods", "-o", "json")
	if err != nil {
		return PodLatency{}
	}
	return podLatencyOf(out, from, to)
}

func podLatencyOf(podsJSON []byte, from, to time.Time) PodLatency {
	var list struct {
		Items []struct {
			Metadata struct {
				CreationTimestamp time.Time `json:"creationTimestamp"`
			} `json:"metadata"`
			Status struct {
				Conditions []struct {
					Type               string    `json:"type"`
					Status             string    `json:"status"`
					LastTransitionTime time.Time `json:"lastTransitionTime"`
				} `json:"conditions"`
				ContainerStatuses []struct {
					RestartCount int `json:"restartCount"`
					State        struct {
						Running *struct {
							StartedAt time.Time `json:"startedAt"`
						} `json:"running"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if json.Unmarshal(podsJSON, &list) != nil {
		return PodLatency{}
	}
	from = from.Truncate(time.Second)
	var sched, start []float64
	for _, p := range list.Items {
		c := p.Metadata.CreationTimestamp
		if c.Before(from) || !c.Before(to) {
			continue
		}
		var at time.Time
		for _, cond := range p.Status.Conditions {
			if cond.Type == "PodScheduled" && cond.Status == "True" {
				at = cond.LastTransitionTime
			}
		}
		if at.IsZero() {
			continue
		}
		sched = append(sched, at.Sub(c).Seconds())
		var first time.Time
		for _, cs := range p.Status.ContainerStatuses {
			if cs.RestartCount == 0 && cs.State.Running != nil && (first.IsZero() || cs.State.Running.StartedAt.Before(first)) {
				first = cs.State.Running.StartedAt
			}
		}
		if !first.IsZero() {
			start = append(start, first.Sub(at).Seconds())
		}
	}
	s1, s2 := statOf(sched), statOf(start)
	return PodLatency{Pods: len(sched), SchedP50: s1.P50, SchedMax: s1.Max, StartP50: s2.P50, StartMax: s2.Max}
}

// String is a one-line summary for logs: "probe 4.1 ms, api 62 ms, node cpu psi 3.2".
func (s LoadStats) String() string {
	return fmt.Sprintf("probe %.1f ms, api %.0f ms, kubelet %.0f ms, host cpu psi %.1f, node cpu psi %.1f, io psi %.1f",
		s.Probe.P50, s.API.P50, s.Kubelet.P50, s.HostCPU.Mean, s.NodeCPU.Mean, s.HostIO.Mean)
}

// WatchLoad reads the load signals of the host and of e's cluster every
// `every` until ctx ends, calling f with each sample (`sdobench load`).
func WatchLoad(ctx context.Context, e env.Env, every time.Duration, f func(LoadSample)) {
	h := newHostLoad(ctx, e)
	for {
		x := h.sample(ctx)
		if ctx.Err() != nil {
			return
		}
		f(x)
		if !sleep(ctx, every) {
			return
		}
	}
}

// loadMeter samples the load for one run, knows its phase marks and the
// time scale the run uses.
type loadMeter struct {
	ref  *LoadRef
	s    *loadSampler
	stop func()

	mu    sync.Mutex
	fixed float64 // the scale fixed at the inject (0: not yet)
	used  float64 // the largest scale used

	injectAt, windowEnd, tailFrom time.Time
}

// scaleWindow is how far back the slowdown is read before the inject.
const scaleWindow = 60 * time.Second

func (m *loadMeter) start(ctx context.Context, e env.Env) {
	m.s = &loadSampler{src: newHostLoad(ctx, e)}
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() { defer close(done); m.s.run(sctx) }()
	m.stop = func() { cancel(); <-done }
}

// scale is the factor to stretch waits and timeouts by: live before the
// inject, fixed from then on (fix).
func (m *loadMeter) scale() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fixed > 0 {
		return m.fixed
	}
	s := 1.0
	if m.s != nil {
		s = timeScale(m.ref, m.s.recent(scaleWindow))
	}
	m.used = max(m.used, s)
	return s
}

// fix keeps the current scale for the rest of the run.
func (m *loadMeter) fix() {
	s := m.scale()
	m.mu.Lock()
	m.fixed = s
	m.mu.Unlock()
}

// finish stops the sampler and summarizes the run's load (nil when nothing
// was sampled).
func (m *loadMeter) finish(ctx context.Context, e env.Env, start time.Time) *Interference {
	if m.s == nil {
		return nil
	}
	m.stop()
	end := time.Now().Add(time.Second)
	all := m.s.samples()
	used := m.used
	if m.fixed > 0 {
		used = m.fixed // the scale of the measured run (the warm-up may have used more)
	}
	in := &Interference{TimeScale: max(used, 1)}
	if m.injectAt.IsZero() {
		in.Before = summarizeLoad(all, start, end)
		return in
	}
	in.Before = summarizeLoad(all, start, m.injectAt)
	wend := m.windowEnd
	if wend.IsZero() {
		wend = end
	}
	in.Window = summarizeLoad(all, m.injectAt, wend)
	if !m.tailFrom.IsZero() {
		in.Tail = summarizeLoad(all, m.tailFrom, end)
	}
	in.Measured = summarizeLoad(all, m.injectAt, end)
	in.Pods = podLatency(context.WithoutCancel(ctx), e, start, end)
	return in
}
