package targets

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// detectRuntimes finds the language runtime of each workload container from the
// node: a Go binary carries the "Go buildinf:" marker; otherwise the executable's
// base name says (java, python, node, ...). One running pod per workload is read.
// A container that cannot be read gets no runtime; nothing here uses image names.
func (d *discoverer) detectRuntimes(ctx context.Context) {
	done := map[string]bool{}
	for _, p := range d.runPods {
		w := d.podWL[p.Metadata.Name]
		if w == nil || done[w.ref()] {
			continue
		}
		done[w.ref()] = true
		for _, cs := range p.Status.ContainerStatuses {
			i := strings.Index(cs.ContainerID, "://")
			if i < 0 {
				continue
			}
			rt, err := d.containerRuntime(ctx, p.Spec.NodeName, cs.ContainerID[i+3:])
			if err != nil {
				d.noteOnce(fmt.Sprintf("runtime of %s/%s not detected: %v", w.ref(), cs.Name, err))
				continue
			}
			d.runtimes[w.ref()+"/"+cs.Name] = rt
		}
	}
}

func (d *discoverer) containerRuntime(ctx context.Context, node, id string) (string, error) {
	out, err := d.e.NodeExec(ctx, node, "crictl", "inspect", "-o", "json", id)
	if err != nil {
		return "", err
	}
	var v struct {
		Info struct {
			PID int `json:"pid"`
		} `json:"info"`
	}
	if err := json.Unmarshal(out, &v); err != nil || v.Info.PID <= 0 {
		return "", fmt.Errorf("no pid in crictl inspect")
	}
	script := fmt.Sprintf(`if grep -qa 'Go buildinf:' /proc/%[1]d/exe 2>/dev/null; then echo go; else basename "$(readlink /proc/%[1]d/exe)"; fi`, v.Info.PID)
	out, err = d.e.NodeExec(ctx, node, "sh", "-c", script)
	if err != nil {
		return "", err
	}
	return normalizeRuntime(string(out)), nil
}

var versionSuffix = regexp.MustCompile(`[0-9.]+$`)

// normalizeRuntime turns an executable base name into a runtime word
// ("python3.11" -> "python"); "" for output that is not a plain name.
func normalizeRuntime(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || strings.ContainsAny(s, " \t\n/") {
		return ""
	}
	if t := versionSuffix.ReplaceAllString(s, ""); t != "" {
		s = t
	}
	return s
}

// ignoredSelectorLabels are labels controllers add that are unique per workload revision or pod.
var ignoredSelectorLabels = map[string]bool{
	"pod-template-hash": true, "controller-revision-hash": true,
	"statefulset.kubernetes.io/pod-name": true, "apps.kubernetes.io/pod-index": true,
}

// broadSelector finds, for a Service that selects some pods, one label shared by all
// of them that other workloads' pods carry too: a selector reduced to it still
// matches the Service's pods but also theirs. nil when no such label exists.
func (d *discoverer) broadSelector(s service) (map[string]string, []string) {
	var own []pod
	for _, p := range d.snap.Pods {
		if s.selects(p.Metadata.Labels) {
			own = append(own, p)
		}
	}
	if len(own) == 0 {
		return nil, nil
	}
	type cand struct {
		k, v   string
		others map[string]bool
		n      int
	}
	var best *cand
	keys := make([]string, 0, len(own[0].Metadata.Labels))
	for k := range own[0].Metadata.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := own[0].Metadata.Labels[k]
		if ignoredSelectorLabels[k] {
			continue
		}
		shared := true
		for _, p := range own[1:] {
			if p.Metadata.Labels[k] != v {
				shared = false
			}
		}
		if !shared || (len(s.Spec.Selector) == 1 && s.Spec.Selector[k] == v) {
			continue
		}
		c := cand{k: k, v: v, others: map[string]bool{}}
		for _, p := range d.snap.Pods {
			if p.Metadata.Labels[k] != v || s.selects(p.Metadata.Labels) {
				continue
			}
			c.n++
			for i := range d.snap.Workloads {
				if d.snap.Workloads[i].selects(p.Metadata.Labels) {
					c.others[d.snap.Workloads[i].ref()] = true
				}
			}
		}
		if c.n > 0 && len(c.others) > 0 && (best == nil || c.n > best.n) {
			cc := c
			best = &cc
		}
	}
	if best == nil {
		return nil, nil
	}
	others := make([]string, 0, len(best.others))
	for o := range best.others {
		others = append(others, o)
	}
	sort.Strings(others)
	return map[string]string{best.k: best.v}, others
}
