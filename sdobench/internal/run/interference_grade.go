package run

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// InconclusiveInterference is the grade of a pair whose runs were all
// interfered with by the host (more load than the baselines saw) and had no
// concurrent control to be graded against: they are not graded at all.
const InconclusiveInterference = "inconclusive (host interference)"

// judgedSignal is a load signal that decides whether a run was interfered
// with: one number per run, over its measured span (inject to the end of
// the tail). Each is something a slow cluster shows directly: the API
// server and kubelets answering slower, the kind nodes' own processes
// waiting for CPU. Recorded but not judged: the host-wide PSI and load
// figures (on a large shared host they move with work that never touches
// the cluster) and the CPU probe (two-valued on a large host, ~11 or ~15-36
// ms by core, so its median over a run flips between the two).
type judgedSignal struct {
	Name string
	Of   func(LoadStats) Stat
	Get  func(Stat) float64
	// Floor is the signal's resolution: a fence is never closer to the
	// baselines' upper quartile than this (a steady baseline has an IQR of 0).
	Floor float64
}

var judgedSignals = []judgedSignal{
	{"api p50 ms", func(s LoadStats) Stat { return s.API }, func(s Stat) float64 { return s.P50 }, 10},
	{"kubelet p50 ms", func(s LoadStats) Stat { return s.Kubelet }, func(s Stat) float64 { return s.P50 }, 10},
	{"node cpu psi mean", func(s LoadStats) Stat { return s.NodeCPU }, func(s Stat) float64 { return s.Mean }, 1},
}

// judgedValue is a run's value of a signal; ok is false when it was not measured.
func judgedValue(r Record, sig judgedSignal) (float64, bool) {
	if r.Interference == nil || r.Interference.Measured.Samples == 0 {
		return 0, false
	}
	st := sig.Of(r.Interference.Measured)
	if st.N == 0 {
		return 0, false
	}
	return sig.Get(st), true
}

// Fence is the upper limit of one signal the baselines of a host saw: the
// upper quartile plus InterferenceFence interquartile ranges (Tukey's fence
// for outliers; 3 is his "far out"), over the measured spans of the host's
// valid baseline noop runs.
type Fence struct {
	Signal     string
	Runs       int
	Q1, Q3, At float64
}

// MinFenceRuns is how many baseline runs with load readings a host needs
// before any run on it is judged (fewer: no run is called interfered).
const MinFenceRuns = 8

// fences computes the fences of every judged signal per host from the
// baseline noop runs in records.
func (r Rules) fences(records []Record) map[string][]Fence {
	if r.InterferenceFence <= 0 {
		return nil
	}
	vals := map[string][][]float64{}
	for _, rec := range records {
		if !isBaseline(rec) {
			continue
		}
		h := hostOf(rec)
		if vals[h] == nil {
			vals[h] = make([][]float64, len(judgedSignals))
		}
		for i, sig := range judgedSignals {
			if v, ok := judgedValue(rec, sig); ok {
				vals[h][i] = append(vals[h][i], v)
			}
		}
	}
	out := map[string][]Fence{}
	for h, per := range vals {
		for i, v := range per {
			if len(v) < MinFenceRuns {
				continue
			}
			sort.Float64s(v)
			q1, q3 := quantile(v, 0.25), quantile(v, 0.75)
			at := q3 + max(r.InterferenceFence*(q3-q1), judgedSignals[i].Floor)
			out[h] = append(out[h], Fence{Signal: judgedSignals[i].Name, Runs: len(v), Q1: round2(q1), Q3: round2(q3), At: round2(at)})
		}
	}
	return out
}

func isBaseline(r Record) bool { return r.Operator == "noop" && r.Kind == "" && r.Valid }

// interferedWhy says why rec was interfered with ("" when it was not, or
// when its host has too few baseline readings to say): one of its judged
// signals is above both the host's fence and the highest value of the
// fault's other baseline runs (a fault that loads the host by itself, such
// as a load surge, raises its own limit).
func interferedWhy(rec Record, fences []Fence, records []Record) string {
	if len(fences) == 0 || rec.Interference == nil {
		return ""
	}
	var why []string
	for _, f := range fences {
		var sig judgedSignal
		for _, s := range judgedSignals {
			if s.Name == f.Signal {
				sig = s
			}
		}
		v, ok := judgedValue(rec, sig)
		if !ok || v <= f.At {
			continue
		}
		own := math.Inf(-1)
		for _, o := range records {
			if o.Fault != rec.Fault || !isBaseline(o) || hostOf(o) != hostOf(rec) || sameRun(o, rec) {
				continue
			}
			if x, ok := judgedValue(o, sig); ok {
				own = max(own, x)
			}
		}
		if v <= own {
			continue
		}
		why = append(why, fmt.Sprintf("%s %.1f above %.1f", f.Signal, v, max(f.At, own)))
	}
	return strings.Join(why, "; ")
}

func sameRun(a, b Record) bool { return a.ID() == b.ID() && a.Started.Equal(b.Started) }

// markInterference sets Interference.Interfered and Why on a copy of every
// record with load readings, judged against the baselines in records.
func (r Rules) markInterference(records []Record) []Record {
	fences := r.fences(records)
	out := make([]Record, len(records))
	for i, rec := range records {
		if rec.Interference != nil {
			in := *rec.Interference
			in.Interfered, in.Why = false, ""
			if why := interferedWhy(rec, fences[hostOf(rec)], records); why != "" {
				in.Interfered, in.Why = true, why
			}
			rec.Interference = &in
		}
		out[i] = rec
	}
	return out
}

// interfered reports whether a (marked) record was interfered with.
func interfered(r Record) bool { return r.Interference != nil && r.Interference.Interfered }

// pairMatched reports whether an operator run and its control saw the same
// host: on every judged signal both are on the same side of the fence (both
// above it, or both at or below it). A pair where only one side was
// interfered with (one lane's cluster was busier) cancels nothing. How far
// above the fence each run was is not compared: under heavy interference
// the signals spread far more than the baselines do.
func pairMatched(run, ctrl Record, fences []Fence) bool {
	for _, f := range fences {
		var sig judgedSignal
		for _, s := range judgedSignals {
			if s.Name == f.Signal {
				sig = s
			}
		}
		a, okA := judgedValue(run, sig)
		b, okB := judgedValue(ctrl, sig)
		if okA && okB && (a > f.At) != (b > f.At) {
			return false
		}
	}
	return true
}

// InterferenceCheck is the suite's check of a finished run, before it is
// written: why it was interfered with ("" if it was not), judged against the
// baselines among the records so far. A paired run whose control saw the
// same host is never called interfered: the control cancels it.
func (r Rules) InterferenceCheck(rec Record, records []Record, ctrl *Record) string {
	fences := r.fences(records)[hostOf(rec)]
	why := interferedWhy(rec, fences, records)
	if why == "" || ctrl != nil && ctrl.Valid && rec.PairID != "" && ctrl.PairID == rec.PairID && pairMatched(rec, *ctrl, fences) {
		return ""
	}
	return why
}

// Interfered lists the records the host interfered with, judged against the
// baseline noop runs among records (the same judgement Grade makes), with
// Interference.Why set.
func (r Rules) Interfered(records []Record) []Record {
	var out []Record
	for _, rec := range r.markInterference(records) {
		if interfered(rec) {
			out = append(out, rec)
		}
	}
	return out
}
