package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

// Sim is a small simulated cluster behind a fake command runner. It
// understands the kubectl, docker exec, crictl, cgroup-file and tc commands
// that internal/k8sfault and the actions use, so every action can be checked
// against the rules without a cluster. Commands it does not know go to
// Handlers; an unknown command is an error.
type Sim struct {
	Namespace string
	// Objects: "kind/name" for objects in Namespace, "cluster/kind/name" for
	// cluster-scoped ones. Kinds are short (deploy, sts, svc, pod, rs, cm, secret,
	// validatingwebhookconfiguration).
	Objects map[string]map[string]any
	// Files: "node:path" -> content (cgroup control files, pid files).
	Files map[string]string
	// Tc: host pid -> description of the qdisc on eth0 of its network namespace.
	Tc map[int]string
	// Extra is free state for Handlers (a fake table, a running helper); it is
	// part of State.
	Extra map[string]string
	// Handlers get every command first; handled=false passes it on.
	Handlers []Handler
	Calls    []string

	failAt int // fail the failAt-th call from now (1-based); 0 = never
}

// Handler fakes a command the Sim does not know.
type Handler func(s *Sim, stdin []byte, name string, args []string) (out []byte, err error, handled bool)

// NewSim returns an empty Sim for namespace ns.
func NewSim(ns string) *Sim {
	return &Sim{Namespace: ns, Objects: map[string]map[string]any{}, Files: map[string]string{}, Tc: map[int]string{}, Extra: map[string]string{}}
}

// Pod describes a running pod to add.
type Pod struct {
	Name, Node, Container string
	Labels                map[string]string
	PID                   int
	CPULimit              string            // "500m"; "" = none
	Mounts                map[string]string // container path -> node path
}

// AddPod adds a running pod object and its node-side container (pid, cgroup files).
func (s *Sim) AddPod(p Pod) {
	if p.Container == "" {
		p.Container = "main"
	}
	if p.Node == "" {
		p.Node = "node1"
	}
	cid := fmt.Sprintf("containerd://%064d", p.PID)
	labels := map[string]any{}
	for k, v := range p.Labels {
		labels[k] = v
	}
	res := map[string]any{}
	if p.CPULimit != "" {
		res["limits"] = map[string]any{"cpu": p.CPULimit}
	}
	s.Objects["pod/"+p.Name] = map[string]any{
		"metadata": map[string]any{"name": p.Name, "labels": labels},
		"spec":     map[string]any{"nodeName": p.Node, "containers": []any{map[string]any{"name": p.Container, "resources": res}}},
		"status": map[string]any{"phase": "Running", "containerStatuses": []any{map[string]any{
			"name": p.Container, "containerID": cid, "state": map[string]any{"running": map[string]any{}}}}},
	}
	var mounts []any
	keys := make([]string, 0, len(p.Mounts))
	for k := range p.Mounts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		mounts = append(mounts, map[string]any{"destination": k, "source": p.Mounts[k]})
	}
	inspect, _ := json.Marshal(map[string]any{"info": map[string]any{"pid": p.PID, "runtimeSpec": map[string]any{"mounts": mounts}}})
	s.Extra["crictl:"+fmt.Sprintf("%064d", p.PID)] = string(inspect)
	dir := fmt.Sprintf("/sys/fs/cgroup/kubepods/pod%d", p.PID)
	s.Files[fmt.Sprintf("%s:/proc/%d/cgroup", p.Node, p.PID)] = "0::" + strings.TrimPrefix(dir, "/sys/fs/cgroup")
	cpu := "max 100000"
	if p.CPULimit != "" {
		m, _ := strconv.Atoi(strings.TrimSuffix(p.CPULimit, "m"))
		cpu = fmt.Sprintf("%d 100000", m*100)
	}
	s.Files[p.Node+":"+dir+"/cpu.max"] = cpu
	s.Files[p.Node+":"+dir+"/io.max"] = ""
	s.Files[p.Node+":"+dir+"/cgroup.freeze"] = "0"
	s.Tc[p.PID] = ""
}

// AddWorkload adds a Deployment or StatefulSet whose selector matches labels.
func (s *Sim) AddWorkload(ref string, labels map[string]string, containers ...map[string]any) {
	sel := map[string]any{}
	for k, v := range labels {
		sel[k] = v
	}
	cs := []any{}
	for _, c := range containers {
		cs = append(cs, c)
	}
	name := ref[strings.Index(ref, "/")+1:]
	s.Objects[ref] = map[string]any{
		"metadata": map[string]any{"name": name, "labels": sel},
		"spec": map[string]any{"replicas": float64(1), "selector": map[string]any{"matchLabels": sel},
			"template": map[string]any{"metadata": map[string]any{"labels": sel}, "spec": map[string]any{"containers": cs}}},
	}
}

// FailNext makes the n-th command from now fail (n >= 1).
func (s *Sim) FailNext(n int) { s.failAt = n }

// State renders everything the Sim holds, deterministically.
func (s *Sim) State() string {
	b, _ := json.Marshal(map[string]any{"objects": s.Objects, "files": s.Files, "tc": s.Tc, "extra": s.Extra})
	return string(b)
}

// NamespaceObjects lists the objects in the app namespace.
func (s *Sim) NamespaceObjects() []string {
	var out []string
	for k := range s.Objects {
		if !strings.HasPrefix(k, "cluster/") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// Runner is the env.Runner of the Sim.
func (s *Sim) Runner(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	s.Calls = append(s.Calls, name+" "+strings.Join(args, " "))
	if s.failAt > 0 {
		s.failAt--
		if s.failAt == 0 {
			return nil, errors.New("sim: injected failure")
		}
	}
	for _, h := range s.Handlers {
		if out, err, ok := h(s, stdin, name, args); ok {
			return out, err
		}
	}
	switch name {
	case "kubectl":
		return s.kubectl(stdin, stripKubeFlags(args))
	case "docker":
		if len(args) >= 3 && args[0] == "exec" {
			rest := args[1:]
			if rest[0] == "-i" {
				rest = rest[1:]
			}
			return s.node(stdin, rest[0], rest[1:])
		}
	}
	return nil, fmt.Errorf("sim: unhandled command %s %s", name, strings.Join(args, " "))
}

func stripKubeFlags(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if (args[i] == "--context" || args[i] == "-n") && i+1 < len(args) {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

var kindAlias = map[string]string{"deployment": "deploy", "deployments": "deploy", "deployment.apps": "deploy", "statefulset": "sts", "statefulsets": "sts",
	"service": "svc", "services": "svc", "pods": "pod", "replicaset": "rs", "replicasets": "rs", "configmap": "cm", "configmaps": "cm",
	"secrets": "secret", "validatingwebhookconfigurations": "validatingwebhookconfiguration",
	"mutatingwebhookconfigurations": "mutatingwebhookconfiguration"}

func shortKind(k string) string {
	k = strings.ToLower(k)
	if a, ok := kindAlias[k]; ok {
		return a
	}
	return k
}

func clusterScoped(kind string) bool {
	return kind == "validatingwebhookconfiguration" || kind == "mutatingwebhookconfiguration"
}

// key turns "deploy/api" or ("deploy", "api") into an Objects key.
func (s *Sim) key(kind, name string) string {
	if name == "" {
		kind, name, _ = strings.Cut(kind, "/")
	}
	kind = shortKind(kind)
	if clusterScoped(kind) {
		return "cluster/" + kind + "/" + name
	}
	return kind + "/" + name
}

func notFound(k string) ([]byte, error) {
	return []byte("Error from server (NotFound): " + k + " not found"), errors.New("exit status 1")
}

// objectArgs splits "get deploy api ..." or "get deploy/api ..." into key and the rest.
func (s *Sim) objectArgs(args []string) (string, []string) {
	if strings.Contains(args[0], "/") {
		return s.key(args[0], ""), args[1:]
	}
	if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		return s.key(args[0], args[1]), args[2:]
	}
	return "", args
}

func flag(args []string, name string) (string, bool) {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1], true
		}
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v, true
		}
	}
	return "", false
}

func has(args []string, f string) bool {
	for _, a := range args {
		if a == f {
			return true
		}
	}
	return false
}

func (s *Sim) kubectl(stdin []byte, args []string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("sim: kubectl without args")
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "get":
		if sel, ok := flag(rest, "-l"); ok {
			return s.list(shortKind(rest[0]), sel, rest)
		}
		k, more := s.objectArgs(rest)
		if k == "" && len(rest) > 0 { // no name: every object of the kind
			return s.list(shortKind(rest[0]), "", rest)
		}
		doc, ok := s.Objects[k]
		if !ok {
			if has(more, "--ignore-not-found") {
				return nil, nil
			}
			return notFound(k)
		}
		return render(k, doc, more)
	case "patch":
		k, more := s.objectArgs(rest)
		doc, ok := s.Objects[k]
		if !ok {
			return notFound(k)
		}
		p, _ := flag(more, "-p")
		return nil, jsonPatch(doc, p)
	case "apply":
		var doc map[string]any
		if err := json.Unmarshal(stdin, &doc); err != nil {
			return nil, fmt.Errorf("sim: apply: %w", err)
		}
		md, _ := doc["metadata"].(map[string]any)
		name, _ := md["name"].(string)
		kind, _ := doc["kind"].(string)
		s.Objects[s.key(kind, name)] = doc
		return nil, nil
	case "replace":
		var doc map[string]any
		if err := json.Unmarshal(stdin, &doc); err != nil {
			return nil, fmt.Errorf("sim: replace: %w", err)
		}
		md, _ := doc["metadata"].(map[string]any)
		name, _ := md["name"].(string)
		kind, _ := doc["kind"].(string)
		k := s.key(kind, name)
		if _, ok := s.Objects[k]; !ok {
			return notFound(k)
		}
		s.Objects[k] = doc
		return nil, nil
	case "delete":
		k, more := s.objectArgs(rest)
		if _, ok := s.Objects[k]; !ok {
			if has(more, "--ignore-not-found") {
				return nil, nil
			}
			return notFound(k)
		}
		delete(s.Objects, k)
		return nil, nil
	case "annotate":
		k, more := s.objectArgs(rest)
		doc, ok := s.Objects[k]
		if !ok {
			return notFound(k)
		}
		md, _ := doc["metadata"].(map[string]any)
		ann, _ := md["annotations"].(map[string]any)
		if ann == nil {
			ann = map[string]any{}
		}
		for _, a := range more {
			if strings.HasPrefix(a, "-") {
				continue
			}
			if kk, v, ok := strings.Cut(a, "="); ok {
				ann[kk] = v
			} else if kk, ok := strings.CutSuffix(a, "-"); ok {
				delete(ann, kk)
			}
		}
		if len(ann) == 0 {
			delete(md, "annotations")
		} else {
			md["annotations"] = ann
		}
		return nil, nil
	case "rollout":
		return nil, nil
	}
	return nil, fmt.Errorf("sim: unhandled kubectl %s", strings.Join(args, " "))
}

func labelsMatch(doc map[string]any, sel string) bool {
	if sel == "" {
		return true
	}
	md, _ := doc["metadata"].(map[string]any)
	labels, _ := md["labels"].(map[string]any)
	for _, kv := range strings.Split(sel, ",") {
		k, v, _ := strings.Cut(kv, "=")
		if labels[k] != v {
			return false
		}
	}
	return true
}

func (s *Sim) list(kind, sel string, args []string) ([]byte, error) {
	var keys []string
	for k, doc := range s.Objects {
		if strings.HasPrefix(k, kind+"/") && labelsMatch(doc, sel) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out, _ := flag(args, "-o")
	switch {
	case out == "name":
		return []byte(strings.Join(keys, "\n")), nil
	case out == "json":
		items := []any{}
		for _, k := range keys {
			items = append(items, s.Objects[k])
		}
		return json.Marshal(map[string]any{"items": items})
	case strings.HasPrefix(out, "jsonpath="):
		var names []string
		for _, k := range keys {
			names = append(names, k[strings.Index(k, "/")+1:])
		}
		return []byte(strings.Join(names, " ")), nil
	}
	return nil, fmt.Errorf("sim: list output %q", out)
}

func render(k string, doc map[string]any, args []string) ([]byte, error) {
	out, _ := flag(args, "-o")
	switch {
	case out == "json":
		return json.Marshal(doc)
	case out == "name":
		return []byte(k), nil
	case strings.HasPrefix(out, "jsonpath="):
		return jsonPath(doc, strings.TrimPrefix(out, "jsonpath="))
	}
	return nil, fmt.Errorf("sim: output %q", out)
}

// jsonPath evaluates the simple forms {.a.b}, {.a[0].b}.
func jsonPath(doc any, expr string) ([]byte, error) {
	expr = strings.TrimSuffix(strings.TrimPrefix(expr, "{"), "}")
	cur := doc
	for _, part := range splitPath(expr) {
		name, idx := part, -1
		if i := strings.Index(part, "["); i >= 0 {
			idx, _ = strconv.Atoi(strings.TrimSuffix(part[i+1:], "]"))
			name = part[:i]
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, nil
		}
		cur = m[strings.ReplaceAll(name, `\.`, ".")]
		if idx >= 0 {
			l, ok := cur.([]any)
			if !ok || idx >= len(l) {
				return nil, nil
			}
			cur = l[idx]
		}
	}
	switch v := cur.(type) {
	case nil:
		return nil, nil
	case string:
		return []byte(v), nil
	default:
		return json.Marshal(v)
	}
}

// splitPath splits ".a.b\.c[0].d" on unescaped dots.
func splitPath(expr string) []string {
	var parts []string
	var cur strings.Builder
	for i := 0; i < len(expr); i++ {
		switch {
		case expr[i] == '\\' && i+1 < len(expr):
			cur.WriteString(expr[i : i+2])
			i++
		case expr[i] == '.':
			if cur.Len() > 0 {
				parts = append(parts, cur.String())
			}
			cur.Reset()
		default:
			cur.WriteByte(expr[i])
		}
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

// jsonPatch applies an RFC 6902 patch (add, replace, remove) in place.
func jsonPatch(doc map[string]any, patch string) error {
	var ops []struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}
	if err := json.Unmarshal([]byte(patch), &ops); err != nil {
		return fmt.Errorf("sim: patch: %w", err)
	}
	for _, op := range ops {
		toks := strings.Split(op.Path[1:], "/")
		var parent any = doc
		for _, t := range toks[:len(toks)-1] {
			t = strings.ReplaceAll(strings.ReplaceAll(t, "~1", "/"), "~0", "~")
			switch p := parent.(type) {
			case map[string]any:
				parent = p[t]
			case []any:
				i, _ := strconv.Atoi(t)
				if i >= len(p) {
					return fmt.Errorf("sim: patch path %s", op.Path)
				}
				parent = p[i]
			}
			if parent == nil {
				return fmt.Errorf("sim: patch path %s missing", op.Path)
			}
		}
		last := strings.ReplaceAll(strings.ReplaceAll(toks[len(toks)-1], "~1", "/"), "~0", "~")
		switch p := parent.(type) {
		case map[string]any:
			_, ok := p[last]
			switch op.Op {
			case "test":
				if !ok || !reflect.DeepEqual(p[last], op.Value) {
					return fmt.Errorf("sim: test failed at %s", op.Path)
				}
			case "remove":
				if !ok {
					return fmt.Errorf("sim: remove of missing %s", op.Path)
				}
				delete(p, last)
			case "replace":
				if !ok {
					return fmt.Errorf("sim: replace of missing %s", op.Path)
				}
				p[last] = op.Value
			case "add":
				p[last] = op.Value
			}
		case []any:
			i, err := strconv.Atoi(last)
			if err != nil || i >= len(p) || op.Op == "remove" {
				return fmt.Errorf("sim: unsupported array op %s %s", op.Op, op.Path)
			}
			p[i] = op.Value
		default:
			return fmt.Errorf("sim: patch path %s", op.Path)
		}
	}
	return nil
}

var (
	dportRE = regexp.MustCompile(`dport (\d+) `)
	netemRE = regexp.MustCompile(`netem ([^&]*?)(?: &&|$)`)
)

// node fakes commands run inside a kind node.
func (s *Sim) node(stdin []byte, node string, args []string) ([]byte, error) {
	switch {
	case args[0] == "crictl" && len(args) >= 2 && args[1] == "inspect":
		id := args[len(args)-1]
		if v, ok := s.Extra["crictl:"+id]; ok {
			return []byte(v), nil
		}
		return nil, errors.New("sim: no such container")
	case args[0] == "cat" && len(args) == 2:
		v, ok := s.Files[node+":"+args[1]]
		if !ok {
			return []byte("cat: " + args[1] + ": No such file or directory"), errors.New("exit status 1")
		}
		return []byte(v + "\n"), nil
	case args[0] == "test" && len(args) == 3 && args[1] == "-e":
		if _, ok := s.Files[node+":"+args[2]]; ok {
			return nil, nil
		}
		return nil, errors.New("exit status 1")
	case args[0] == "sh" && len(args) == 5 && args[2] == `echo "$0" > "$1"`:
		f := node + ":" + args[4]
		if _, ok := s.Files[f]; !ok {
			return []byte("No such file"), errors.New("exit status 1")
		}
		if strings.HasSuffix(f, "/io.max") {
			s.Files[f] = ioMaxWrite(s.Files[f], args[3])
		} else {
			s.Files[f] = args[3]
		}
		return nil, nil
	case args[0] == "nsenter":
		pid, _ := strconv.Atoi(args[2])
		if _, ok := s.Tc[pid]; !ok {
			return []byte("nsenter: No such process"), errors.New("exit status 1")
		}
		return s.tc(pid, args[4:])
	}
	return nil, fmt.Errorf("sim: unhandled node command %s", strings.Join(args, " "))
}

func (s *Sim) tc(pid int, args []string) ([]byte, error) {
	line := strings.Join(args, " ")
	if args[0] == "sh" {
		line = args[2]
	}
	switch {
	case strings.Contains(line, "tc qdisc add dev eth0 root handle 1: prio"):
		port := dportRE.FindStringSubmatch(line)
		ne := netemRE.FindStringSubmatch(line)
		if port == nil || ne == nil {
			return nil, fmt.Errorf("sim: link script %q", line)
		}
		s.Tc[pid] = "port " + port[1] + " netem " + strings.TrimSpace(ne[1])
		return nil, nil
	case strings.HasPrefix(line, "tc qdisc replace dev eth0 root netem"):
		s.Tc[pid] = "netem " + strings.TrimPrefix(line, "tc qdisc replace dev eth0 root netem ")
		return nil, nil
	case line == "tc qdisc show dev eth0; echo ---; tc filter show dev eth0":
		q, f := s.tcShow(pid)
		return []byte(q + "\n---\n" + f), nil
	case line == "tc qdisc show dev eth0":
		q, _ := s.tcShow(pid)
		return []byte(q), nil
	case line == "tc qdisc del dev eth0 root":
		if s.Tc[pid] == "" {
			return []byte("Error: Cannot delete qdisc with handle of zero."), errors.New("exit status 2")
		}
		s.Tc[pid] = ""
		return nil, nil
	}
	return nil, fmt.Errorf("sim: unhandled tc %q", line)
}

func (s *Sim) tcShow(pid int) (qdisc, filter string) {
	st := s.Tc[pid]
	switch {
	case st == "":
		return "qdisc noqueue 0: root refcnt 2", ""
	case strings.HasPrefix(st, "port "):
		f := strings.Fields(st)
		port, _ := strconv.Atoi(f[1])
		return "qdisc prio 1: root refcnt 2\nqdisc netem 30: parent 1:3 limit 1000 " + k8sfault.TcShowNetem(strings.Join(f[3:], " ")),
			fmt.Sprintf("filter parent 1: protocol ip pref 3 u32 chain 0 fh 800::800 order 2048 key ht 800 bkt 0 flowid 1:3\n  match %08x/0000ffff at 20", port)
	case strings.HasPrefix(st, "netem "):
		// What tc really prints: its own time units, two spaces before the jitter.
		return "qdisc netem 8001: root refcnt 2 limit 1000 " + k8sfault.TcShowNetem(strings.TrimPrefix(st, "netem ")), ""
	default:
		return "qdisc " + st + " 8001: root refcnt 2", ""
	}
}

// ioMaxWrite models the kernel: io.max holds one line per device; writing a
// line sets that device's limits, and a line with every limit "max" removes it.
func ioMaxWrite(cur, line string) string {
	dev, limits, _ := strings.Cut(strings.TrimSpace(line), " ")
	var out []string
	for _, l := range strings.Split(cur, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, dev+" ") {
			out = append(out, l)
		}
	}
	reset := true
	for _, f := range strings.Fields(limits) {
		if !strings.HasSuffix(f, "=max") {
			reset = false
		}
	}
	if !reset {
		out = append(out, dev+" "+limits)
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}
