package run

import (
	"fmt"
	"io"
	"sort"
)

// writeInterference is the "Interference" section: the host's fences, the
// load each kind of run saw, and which runs the host interfered with.
func writeInterference(w io.Writer, records []Record, r Rules) {
	marked := r.markInterference(records)
	measured := 0
	for _, rec := range marked {
		if rec.Interference != nil && rec.Interference.Measured.Samples > 0 {
			measured++
		}
	}
	if measured == 0 {
		return
	}
	fmt.Fprintf(w, "## Interference\n\nHost and cluster load over each run's measured span (inject to the end of the tail), %d runs with readings. A run is interfered when a judged signal is above its host's fence (and above its fault's other baseline runs); see the rules.\n\n", measured)
	fences := r.fences(marked)
	var hosts []string
	for h := range fences {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	if len(hosts) > 0 {
		fmt.Fprintf(w, "| host | signal | baseline runs | q1 | q3 | fence |\n|---|---|---|---|---|---|\n")
		for _, h := range hosts {
			for _, f := range fences[h] {
				fmt.Fprintf(w, "| %s | %s | %d | %.1f | %.1f | %.1f |\n", h, f.Signal, f.Runs, f.Q1, f.Q3, f.At)
			}
		}
		fmt.Fprintln(w)
	} else {
		fmt.Fprintf(w, "Fewer than %d baseline runs with readings per host: no run is judged.\n\n", MinFenceRuns)
	}
	type group struct {
		runs, interfered, paired, reruns int
		probe, api, kubelet, node, host  []float64
		scale                            float64
	}
	groups := map[string]*group{}
	order := []string{"baseline noop", "operator", "control", "screen"}
	pairs := map[string]bool{}
	for _, rec := range marked {
		if rec.Kind == KindControl && rec.Valid {
			pairs[rec.PairID] = true
		}
	}
	for _, rec := range marked {
		if rec.Interference == nil || rec.Interference.Measured.Samples == 0 || !rec.Valid {
			continue
		}
		k := "operator"
		switch {
		case rec.Kind == KindScreen:
			k = "screen"
		case rec.Kind == KindControl:
			k = "control"
		case rec.Operator == "noop":
			k = "baseline noop"
		}
		g := groups[k]
		if g == nil {
			g = &group{}
			groups[k] = g
		}
		m := rec.Interference.Measured
		g.runs++
		g.reruns += rec.InterferenceReruns
		if rec.Interference.Interfered {
			g.interfered++
		}
		if k == "operator" && rec.PairID != "" && pairs[rec.PairID] {
			g.paired++
		}
		g.probe = append(g.probe, m.Probe.P50)
		g.api = append(g.api, m.API.P50)
		g.kubelet = append(g.kubelet, m.Kubelet.P50)
		g.node = append(g.node, m.NodeCPU.Mean)
		g.host = append(g.host, m.HostCPU.Mean)
		g.scale = max(g.scale, rec.Interference.TimeScale)
	}
	med := func(v []float64) string {
		s := statOf(v)
		return fmt.Sprintf("%.1f (max %.1f)", s.P50, s.Max)
	}
	fmt.Fprintf(w, "| runs | count | interfered | paired with a control | thrown away and rerun | probe ms | api ms | kubelet ms | node cpu psi | host cpu psi | largest time scale |\n|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, k := range order {
		g := groups[k]
		if g == nil {
			continue
		}
		fmt.Fprintf(w, "| %s | %d | %d | %d | %d | %s | %s | %s | %s | %s | %.2f |\n", k, g.runs, g.interfered, g.paired, g.reruns,
			med(g.probe), med(g.api), med(g.kubelet), med(g.node), med(g.host), g.scale)
	}
	fmt.Fprintln(w)
	for _, rec := range marked {
		if interfered(rec) && rec.Valid {
			fmt.Fprintf(w, "- interfered: %s / %s seed %d%s: %s\n", rec.Fault, rec.Operator, rec.Seed, kindNote(rec), rec.Interference.Why)
		}
	}
	fmt.Fprintln(w)
}

func kindNote(r Record) string {
	if r.Kind != "" {
		return " (" + r.Kind + ")"
	}
	return ""
}
