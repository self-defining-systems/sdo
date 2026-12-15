package targets

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

type portProbe struct {
	Proto, Via, Reply string
	Err               string
}

type linkKey struct {
	Client, Dest string
	Port         int
	DestWorkload string
	Via          string
}

type linkStat struct {
	Samples int // samples in which the link was seen
	Conns   int // sum of established connections over all samples
	Pods    map[string]bool
	Sample  string // example remote
}

type discoverer struct {
	e    env.Env
	opt  Options
	snap *snapshot
	res  *resolver

	podWL   map[string]*workload // pod name -> workload
	runPods []pod
	probes  map[string]portProbe // svc/port -> result
	probeWL map[string]string    // svc/port -> workload ref serving it
	probePT map[string]int       // svc/port -> target port on the pod
	links   map[linkKey]*linkStat
	pids    map[string]int
	// runtimes: "<workload>/<container>" -> language runtime of its main process ("go", "java", ...).
	runtimes map[string]string
	samples  int
	notes    []string
}

// Discover builds the target map for e.Namespace.
func Discover(ctx context.Context, e env.Env, opt Options) (*Map, error) {
	e = e.WithDefaults()
	if opt.Interval <= 0 {
		opt.Interval = 2 * time.Second
	}
	out, err := e.Kubectl(ctx, "get", "deploy,sts,ds,svc,ingress,pvc,pods,cm,secrets,roles,rolebindings", "-o", "json")
	if err != nil {
		return nil, err
	}
	snap, err := parseSnapshot(out)
	if err != nil {
		return nil, err
	}
	d := &discoverer{e: e, opt: opt, snap: snap, podWL: map[string]*workload{}, probes: map[string]portProbe{},
		probeWL: map[string]string{}, probePT: map[string]int{}, links: map[linkKey]*linkStat{}, pids: map[string]int{}, runtimes: map[string]string{}}
	d.res = newResolver(e.Namespace, snap.Services, snap.Pods)
	for _, p := range snap.Pods {
		if p.Status.Phase != "Running" || p.Status.PodIP == "" || p.Spec.NodeName == "" {
			continue
		}
		for i := range snap.Workloads {
			if snap.Workloads[i].selects(p.Metadata.Labels) {
				d.podWL[p.Metadata.Name] = &snap.Workloads[i]
				d.runPods = append(d.runPods, p)
				break
			}
		}
	}
	sort.Slice(d.runPods, func(i, j int) bool { return d.runPods[i].Metadata.Name < d.runPods[j].Metadata.Name })
	d.probeServices(ctx)
	d.detectRuntimes(ctx)
	d.sample(ctx)
	if err := ctx.Err(); err != nil {
		// Probes and samples cut short give a partial map: targets missing or
		// lacking what a template needs. Say why instead.
		return nil, fmt.Errorf("discover %s: %w", e.Namespace, err)
	}
	m := &Map{Namespace: e.Namespace, GeneratedAt: time.Now().UTC(), SampleSecs: opt.Sample.Seconds(), Samples: d.samples, Notes: d.notes}
	m.Targets = d.build()
	return m, nil
}

func svcPortKey(svc string, port int) string { return fmt.Sprintf("%s:%d", svc, port) }

// probeParallel bounds the node commands discovery runs at once.
const probeParallel = 8

// each runs f(i) for i in 0..n-1, at most probeParallel at a time.
func each(n int, f func(i int)) {
	sem := make(chan struct{}, probeParallel)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer func() { <-sem; wg.Done() }()
			f(i)
		}(i)
	}
	wg.Wait()
}

// probeServices handshakes every Service port against one running backing
// pod. The handshakes run in parallel (each waits for a reply or a timeout).
func (d *discoverer) probeServices(ctx context.Context) {
	type job struct {
		key, node, ip string
		port          int
	}
	var jobs []job
	for _, s := range d.snap.Services {
		var backend *pod
		for i := range d.runPods {
			if s.selects(d.runPods[i].Metadata.Labels) {
				backend = &d.runPods[i]
				break
			}
		}
		if backend == nil {
			continue
		}
		w := d.podWL[backend.Metadata.Name]
		for i, p := range s.Spec.Ports {
			if p.Protocol != "" && p.Protocol != "TCP" {
				continue
			}
			tp := s.targetPort(i, w)
			key := svcPortKey(s.Metadata.Name, p.Port)
			d.probePT[key] = tp
			d.probeWL[key] = w.ref()
			jobs = append(jobs, job{key, backend.Spec.NodeName, backend.Status.PodIP, tp})
		}
	}
	results := make([]portProbe, len(jobs))
	each(len(jobs), func(i int) {
		j := jobs[i]
		proto, via, reply, err := classify(nodeSender(ctx, d.e, j.node, j.ip, j.port))
		if err != nil {
			results[i] = portProbe{Err: err.Error()}
			return
		}
		results[i] = portProbe{Proto: proto, Via: via, Reply: reply}
	})
	for i, j := range jobs {
		d.probes[j.key] = results[i]
	}
}

func (d *discoverer) podPID(ctx context.Context, p pod) (int, error) {
	if pid, ok := d.pids[p.Metadata.Name]; ok {
		return pid, nil
	}
	if len(p.Status.ContainerStatuses) == 0 {
		return 0, fmt.Errorf("pod %s has no container status", p.Metadata.Name)
	}
	id := p.Status.ContainerStatuses[0].ContainerID
	i := strings.Index(id, "://")
	if i < 0 {
		return 0, fmt.Errorf("pod %s: container id %q", p.Metadata.Name, id)
	}
	out, err := d.e.NodeExec(ctx, p.Spec.NodeName, "crictl", "inspect", "-o", "json", id[i+3:])
	if err != nil {
		return 0, err
	}
	var v struct {
		Info struct {
			PID int `json:"pid"`
		} `json:"info"`
	}
	if err := json.Unmarshal(out, &v); err != nil || v.Info.PID <= 0 {
		return 0, fmt.Errorf("pod %s: no pid in crictl inspect", p.Metadata.Name)
	}
	d.pids[p.Metadata.Name] = v.Info.PID
	return v.Info.PID, nil
}

func (d *discoverer) sample(ctx context.Context) {
	n := 1
	if d.opt.Sample > 0 {
		n = int(d.opt.Sample/d.opt.Interval) + 1
	}
	for i := 0; i < n; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(d.opt.Interval):
			}
		}
		d.sampleOnce(ctx)
		d.samples++
	}
}

func (d *discoverer) sampleOnce(ctx context.Context) {
	seen := map[linkKey]bool{}
	// Read every pod's connection table in parallel, then use them in order.
	pids := make([]int, len(d.runPods))
	outs := make([][]byte, len(d.runPods))
	errs := make([]error, len(d.runPods))
	for i, p := range d.runPods {
		pids[i], errs[i] = d.podPID(ctx, p)
	}
	each(len(d.runPods), func(i int) {
		if errs[i] == nil {
			p := d.runPods[i]
			outs[i], errs[i] = d.e.NodeExec(ctx, p.Spec.NodeName, "nsenter", "-t", fmt.Sprint(pids[i]), "-n", "cat", "/proc/net/tcp", "/proc/net/tcp6")
			if errs[i] != nil {
				errs[i] = fmt.Errorf("connections: %w", errs[i])
			}
		}
	})
	for i, p := range d.runPods {
		out, err := outs[i], errs[i]
		if err != nil {
			if !strings.HasPrefix(err.Error(), "connections: ") {
				err = fmt.Errorf("pid: %w", err)
			}
			d.noteOnce(err.Error())
			continue
		}
		conns, _ := parseProcNetTCP(string(out))
		client := d.podWL[p.Metadata.Name]
		for _, c := range conns {
			k, ok := d.resolveRemote(client, c)
			if !ok {
				continue
			}
			st := d.links[k]
			if st == nil {
				st = &linkStat{Pods: map[string]bool{}, Sample: fmt.Sprintf("%s:%d", c.RemoteIP, c.RemotePort)}
				d.links[k] = st
			}
			st.Conns++
			st.Pods[p.Metadata.Name] = true
			if !seen[k] {
				seen[k] = true
				st.Samples++
			}
		}
	}
}

func (d *discoverer) noteOnce(s string) {
	for _, n := range d.notes {
		if n == s {
			return
		}
	}
	d.notes = append(d.notes, s)
}

// resolveRemote maps a connection's remote address to a Service or workload.
func (d *discoverer) resolveRemote(client *workload, c conn) (linkKey, bool) {
	for _, s := range d.snap.Services {
		if s.Spec.ClusterIP == c.RemoteIP {
			for _, p := range s.Spec.Ports {
				if p.Port == c.RemotePort {
					dest := d.probeWL[svcPortKey(s.Metadata.Name, p.Port)]
					if dest == client.ref() {
						return linkKey{}, false
					}
					return linkKey{Client: client.ref(), Dest: s.Metadata.Name, Port: p.Port, DestWorkload: dest, Via: "cluster-ip"}, true
				}
			}
			return linkKey{}, false
		}
	}
	for _, p := range d.snap.Pods {
		if p.Status.PodIP != c.RemoteIP {
			continue
		}
		w := d.podWL[p.Metadata.Name]
		if w == nil || w.ref() == client.ref() {
			return linkKey{}, false
		}
		for _, s := range d.snap.Services {
			if !s.selects(p.Metadata.Labels) {
				continue
			}
			for i, sp := range s.Spec.Ports {
				if s.targetPort(i, w) == c.RemotePort {
					return linkKey{Client: client.ref(), Dest: s.Metadata.Name, Port: sp.Port, DestWorkload: w.ref(), Via: "pod-ip"}, true
				}
			}
		}
		return linkKey{Client: client.ref(), Dest: w.Metadata.Name, Port: c.RemotePort, DestWorkload: w.ref(), Via: "pod-ip"}, true
	}
	return linkKey{}, false
}
