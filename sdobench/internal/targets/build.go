package targets

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

func probeSummary(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var p struct {
		HTTPGet *struct {
			Path string          `json:"path"`
			Port json.RawMessage `json:"port"`
		} `json:"httpGet"`
		TCPSocket *struct {
			Port json.RawMessage `json:"port"`
		} `json:"tcpSocket"`
		Exec    *struct{} `json:"exec"`
		GRPC    *struct{} `json:"grpc"`
		Period  int       `json:"periodSeconds"`
		Failure int       `json:"failureThreshold"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return "unparsed"
	}
	var s string
	switch {
	case p.HTTPGet != nil:
		s = fmt.Sprintf("httpGet %s:%s", p.HTTPGet.Path, strings.Trim(string(p.HTTPGet.Port), `"`))
	case p.TCPSocket != nil:
		s = "tcpSocket:" + strings.Trim(string(p.TCPSocket.Port), `"`)
	case p.Exec != nil:
		s = "exec"
	case p.GRPC != nil:
		s = "grpc"
	}
	if p.Period > 0 {
		s += fmt.Sprintf(" period=%ds", p.Period)
	}
	if p.Failure > 0 {
		s += fmt.Sprintf(" failures=%d", p.Failure)
	}
	return s
}

func (d *discoverer) build() []Target {
	var ts []Target
	add := func(id, kind string, attrs map[string]any, ev ...string) *Target {
		ts = append(ts, Target{ID: id, Kind: kind, Attrs: attrs, Evidence: ev})
		return &ts[len(ts)-1]
	}

	// external exposure
	external := map[string]string{}
	for _, s := range d.snap.Services {
		if s.Spec.Type == "NodePort" || s.Spec.Type == "LoadBalancer" {
			external[s.Metadata.Name] = strings.ToLower(s.Spec.Type)
		}
	}
	for _, ig := range d.snap.Ingresses {
		for _, r := range ig.Spec.Rules {
			for _, p := range r.HTTP.Paths {
				if n := p.Backend.Service.Name; n != "" {
					external[n] = "ingress/" + ig.Metadata.Name
				}
			}
		}
	}

	// entry
	for _, s := range d.snap.Services {
		var ports []map[string]any
		for i, p := range s.Spec.Ports {
			key := svcPortKey(s.Metadata.Name, p.Port)
			m := map[string]any{"name": p.Name, "port": p.Port, "protocol": p.Protocol}
			if p.NodePort != 0 {
				m["node_port"] = p.NodePort
			}
			var w *workload
			for j := range d.runPods {
				if s.selects(d.runPods[j].Metadata.Labels) {
					w = d.podWL[d.runPods[j].Metadata.Name]
					break
				}
			}
			m["target_port"] = s.targetPort(i, w)
			if pr, ok := d.probes[key]; ok {
				if pr.Err != "" {
					m["handshake"] = "unreachable"
				} else {
					m["handshake"] = pr.Proto
				}
			}
			ports = append(ports, m)
		}
		var backing []string
		seen := map[string]bool{}
		for _, p := range d.snap.Pods {
			if w := d.podWL[p.Metadata.Name]; w != nil && s.selects(p.Metadata.Labels) && !seen[w.ref()] {
				seen[w.ref()] = true
				backing = append(backing, w.ref())
			}
		}
		sort.Strings(backing)
		keys := make([]string, 0, len(s.Spec.Selector))
		for k := range s.Spec.Selector {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		attrs := map[string]any{"type": s.Spec.Type, "cluster_ip": s.Spec.ClusterIP, "ports": ports, "selector": s.Spec.Selector, "selector_keys": keys, "workloads": backing, "external": external[s.Metadata.Name] != "",
			"headless": s.Spec.ClusterIP == "None", "manifest": s.manifest()}
		if sel, others := d.broadSelector(s); sel != nil {
			attrs["broad_selector"], attrs["broad_workloads"] = sel, others
		}
		ev := []string{"service " + s.Metadata.Name + " type " + s.Spec.Type}
		if v := external[s.Metadata.Name]; v != "" {
			attrs["external_via"] = v
			ev = append(ev, "externally exposed via "+v)
		}
		add("entry:svc/"+s.Metadata.Name, KindEntry, attrs, ev...)
	}
	for _, ig := range d.snap.Ingresses {
		var routes []string
		for _, r := range ig.Spec.Rules {
			for _, p := range r.HTTP.Paths {
				routes = append(routes, fmt.Sprintf("%s%s -> %s", r.Host, p.Path, p.Backend.Service.Name))
			}
		}
		add("entry:ingress/"+ig.Metadata.Name, KindEntry, map[string]any{"routes": routes, "external": true}, "ingress "+ig.Metadata.Name)
	}

	// links (needed before dependency decision)
	linkedFrom := map[string][]string{} // dest workload -> clients
	clientRefs := map[string][]string{} // dest workload -> client workload refs
	var lkeys []linkKey
	for k := range d.links {
		lkeys = append(lkeys, k)
	}
	sort.Slice(lkeys, func(i, j int) bool {
		a, b := lkeys[i], lkeys[j]
		return fmt.Sprint(a) < fmt.Sprint(b)
	})
	for _, k := range lkeys {
		st := d.links[k]
		linkedFrom[k.DestWorkload] = append(linkedFrom[k.DestWorkload], name(k.Client))
		clientRefs[k.DestWorkload] = append(clientRefs[k.DestWorkload], k.Client)
		pr := d.probes[svcPortKey(k.Dest, k.Port)]
		var pods []string
		for p := range st.Pods {
			pods = append(pods, p)
		}
		sort.Strings(pods)
		attrs := map[string]any{"client": k.Client, "destination": k.Dest, "port": k.Port, "dest_workload": k.DestWorkload,
			"dest_protocol": pr.Proto, "client_name": name(k.Client), "dest_pod_port": podPort(d.probePT, k.Dest, k.Port), "via": k.Via, "samples_seen": st.Samples, "samples_total": d.samples, "connections": st.Conns, "client_pods": pods}
		add(fmt.Sprintf("link:%s->%s:%d", name(k.Client), k.Dest, k.Port), KindLink, attrs,
			fmt.Sprintf("ESTABLISHED to %s seen in %d/%d samples (%d connection observations) in /proc/net/tcp of pods %s", st.Sample, st.Samples, d.samples, st.Conns, strings.Join(pods, ",")))
	}

	// process, delivery, platform, config, data, dependency
	pvcMounts := map[string][]string{}
	pvcPath := map[string][2]string{} // pvc -> first mounting container and its mount path
	pvcVolume := map[string]string{}  // pvc -> volume name in the first mounting pod template
	mountOf := func(w *workload, pvc, volume string) {
		pvcMounts[pvc] = append(pvcMounts[pvc], w.ref())
		if _, ok := pvcPath[pvc]; ok {
			return
		}
		pvcVolume[pvc] = volume
		for _, c := range w.Spec.Template.Spec.Containers {
			for _, m := range c.VolumeMounts {
				if m.Name == volume {
					pvcPath[pvc] = [2]string{c.Name, m.MountPath}
					return
				}
			}
		}
	}
	for i := range d.snap.Workloads {
		w := &d.snap.Workloads[i]
		for _, v := range w.Spec.Template.Spec.Volumes {
			if v.PVC != nil {
				mountOf(w, v.PVC.ClaimName, v.Name)
			}
		}
		for _, t := range w.Spec.VolumeClaimTemplates {
			for _, p := range d.snap.PVCs {
				if strings.HasPrefix(p.Metadata.Name, t.Metadata.Name+"-"+w.Metadata.Name+"-") {
					mountOf(w, p.Metadata.Name, t.Metadata.Name)
				}
			}
		}
	}
	stateful := map[string]bool{}
	for _, ws := range pvcMounts {
		for _, w := range ws {
			stateful[w] = true
		}
	}
	for _, p := range d.snap.PVCs {
		attrs := map[string]any{"workloads": pvcMounts[p.Metadata.Name], "storage": p.Spec.Resources.Requests["storage"], "storage_class": p.Spec.StorageClassName}
		if m, ok := pvcPath[p.Metadata.Name]; ok {
			attrs["container"], attrs["mount_path"] = m[0], m[1]
			attrs["volume"] = pvcVolume[p.Metadata.Name]
		}
		for _, rp := range d.runPods { // the node a mounting pod runs on (a local volume lives there)
			if w := d.podWL[rp.Metadata.Name]; w != nil && slices.Contains(pvcMounts[p.Metadata.Name], w.ref()) && rp.Spec.NodeName != "" {
				attrs["node"] = rp.Spec.NodeName
				break
			}
		}
		add("data:pvc/"+p.Metadata.Name, KindData, attrs, "PersistentVolumeClaim "+p.Metadata.Name+" mounted by "+strings.Join(pvcMounts[p.Metadata.Name], ","))
	}

	for i := range d.snap.Workloads {
		w := &d.snap.Workloads[i]
		replicas := 1
		if w.Spec.Replicas != nil {
			replicas = *w.Spec.Replicas
		}
		revision := w.Metadata.Annotations["deployment.kubernetes.io/revision"]
		if w.Kind == "StatefulSet" {
			revision = w.Status.UpdateRevision
		}
		if w.Kind == "DaemonSet" {
			revision = fmt.Sprintf("generation-%d", w.Metadata.Generation)
		}
		nodes := map[string]int{}
		for _, p := range d.runPods {
			if d.podWL[p.Metadata.Name] == w {
				nodes[p.Spec.NodeName]++
			}
		}
		add("platform:"+w.ref(), KindPlatform, map[string]any{"nodes": nodes, "replicas": replicas, "update_strategy": w.updateStrategy(), "pod_selector": w.podSelector()}, "pod placement from pods of "+w.ref())
		for _, c := range w.Spec.Template.Spec.Containers {
			id := w.ref() + "/" + c.Name
			var ports []int
			for _, p := range c.Ports {
				ports = append(ports, p.ContainerPort)
			}
			add("process:"+id, KindProcess, map[string]any{
				"workload": w.ref(), "container": c.Name, "image": c.Image, "replicas": replicas, "ready_replicas": w.Status.ReadyReplicas,
				"ports": ports, "readiness": probeSummary(c.ReadinessProbe), "liveness": probeSummary(c.LivenessProbe), "startup": probeSummary(c.StartupProbe),
				"requests": c.Resources.Requests, "limits": c.Resources.Limits, "stateful": stateful[w.ref()],
				"update_strategy": w.updateStrategy(), "pod_selector": w.podSelector(), "init_containers": len(w.Spec.Template.Spec.InitContainers),
			}, "pod template of "+w.ref())
			if cp := w.containerCopy(c.Name); cp != nil {
				ts[len(ts)-1].Attrs["container_copy"] = cp
			}
			if rt := d.runtimes[id]; rt != "" {
				ts[len(ts)-1].Attrs["runtime"] = rt
			}
			add("delivery:"+id, KindDelivery, map[string]any{"workload": w.ref(), "container": c.Name, "image": c.Image, "revision": revision, "pod_selector": w.podSelector()}, "image from pod template, revision from workload metadata/status")
			d.configTargets(w, c, add)
		}
		d.rbacTargets(w, add)
	}

	// dependencies: one per (workload, pod port) probed through a Service
	holds := map[string]bool{} // workloads that serve a data store
	var pkeys []string
	for k := range d.probes {
		pkeys = append(pkeys, k)
	}
	sort.Strings(pkeys)
	for _, k := range pkeys {
		pr := d.probes[k]
		if pr.Err != "" {
			continue
		}
		wl := d.probeWL[k]
		svc, port := k[:strings.LastIndex(k, ":")], 0
		fmt.Sscanf(k[strings.LastIndex(k, ":")+1:], "%d", &port)
		isExt := external[svc] != ""
		linked := len(linkedFrom[wl]) > 0
		dep := isDatastore(pr.Proto) || (pr.Proto == ProtoTCP && !isExt) || (pr.Proto == ProtoHTTP && linked && !isExt)
		if !dep {
			continue
		}
		clients := dedupe(linkedFrom[wl])
		attrs := map[string]any{"workload": wl, "service": svc, "port": port, "pod_port": d.probePT[k], "kind": pr.Proto,
			"stateful": stateful[wl], "clients": clients, "client_workloads": dedupe(clientRefs[wl])}
		ev := []string{fmt.Sprintf("handshake %s on %s: reply 0x%s -> %s", pr.Via, k, pr.Reply, pr.Proto)}
		if cr, ok := d.clientCredentials(svc, dedupe(clientRefs[wl])); ok {
			attrs["app_user"], attrs["app_database"] = cr.User, cr.Database
			if cr.PasswordSecret != "" {
				attrs["app_password_secret"], attrs["app_password_in"] = cr.PasswordSecret, cr.PasswordIn
			}
			ev = append(ev, fmt.Sprintf("clients connect as user %q (credentials found in their environment)", cr.User))
		}
		if stateful[wl] {
			ev = append(ev, "workload mounts a PersistentVolumeClaim")
		}
		add(fmt.Sprintf("dependency:%s:%d", wl, port), KindDependency, attrs, ev...)
		if isDatastore(pr.Proto) || stateful[wl] {
			holds[wl] = true
		}
	}
	// holds_data on a workload's process, delivery and platform targets: it
	// serves a data store or mounts a claim, so replacing its pods is not
	// harmless (a cache loses its entries). Decoys stay off such workloads.
	for i := range ts {
		wl, _ := ts[i].Attrs["workload"].(string)
		if ts[i].Kind == KindPlatform {
			wl = strings.TrimPrefix(ts[i].ID, KindPlatform+":")
		}
		switch ts[i].Kind {
		case KindProcess, KindDelivery, KindPlatform:
			ts[i].Attrs["holds_data"] = holds[wl] || stateful[wl]
		}
	}

	sort.Slice(ts, func(i, j int) bool { return ts[i].ID < ts[j].ID })
	return ts
}

func name(ref string) string { return ref[strings.Index(ref, "/")+1:] }

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

type adder func(id, kind string, attrs map[string]any, ev ...string) *Target

// Summary renders a compact human summary.
func Summary(m *Map) string {
	var b strings.Builder
	fmt.Fprintf(&b, "namespace %s: %d targets, %d samples over %.0fs\n", m.Namespace, len(m.Targets), m.Samples, m.SampleSecs)
	counts := map[string]int{}
	for _, t := range m.Targets {
		counts[t.Kind]++
	}
	for _, k := range []string{KindEntry, KindProcess, KindDependency, KindLink, KindData, KindConfig, KindDelivery, KindPlatform} {
		fmt.Fprintf(&b, "%s (%d)\n", k, counts[k])
		for _, t := range m.Targets {
			if t.Kind != k || k == KindConfig {
				continue
			}
			extra := ""
			switch k {
			case KindDependency:
				extra = fmt.Sprintf("  kind=%v", t.Attrs["kind"])
			case KindLink:
				extra = fmt.Sprintf("  seen %v/%v samples, %v connections", t.Attrs["samples_seen"], t.Attrs["samples_total"], t.Attrs["connections"])
			case KindEntry:
				if t.Attrs["external"] == true {
					extra = "  external"
				}
			}
			fmt.Fprintf(&b, "  %s%s\n", t.ID, extra)
		}
		if k == KindConfig {
			for _, t := range m.Targets {
				if t.Kind == k && t.Attrs["looks_like"] != nil {
					fmt.Fprintf(&b, "  %s  looks_like=%v (guess)\n", t.ID, t.Attrs["looks_like"])
				}
			}
		}
	}
	for _, n := range m.Notes {
		fmt.Fprintf(&b, "note: %s\n", n)
	}
	return b.String()
}

// podPort is the port the destination pods listen on for a Service port.
func podPort(pt map[string]int, svc string, port int) int {
	if p, ok := pt[svcPortKey(svc, port)]; ok && p > 0 {
		return p
	}
	return port
}
