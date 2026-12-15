package run

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// A fault's validity for one run, like the steady-state hypothesis of a chaos
// experiment. Two facts, both read from what the run computes anyway:
//
//   - takes: each injected step's own check (the action's Active, the step's
//     `check`) read the damage right after the step ran;
//   - hurts: the journeys the run already collects degraded, from the inject
//     to the operator's first change, against the pre-inject baseline of the
//     same run (the fault is judged, never the operator: a window too short to
//     judge is unchecked).
//
// A run whose fault fails any of them is invalid (Valid=false, InvalidReason
// InvalidFault, Validity.Reasons has the machine-readable causes), so grading
// leaves it out: it counts neither for nor against an operator. Nothing here
// starts a journey pass or adds a probe beyond the one check per step.

// InvalidFault is the InvalidReason of a run whose fault failed its own
// validity (Record.Validity says which fact and why).
const InvalidFault = "fault invalid"

// Fact statuses.
const (
	FactOK        = "ok"
	FactFailed    = "failed"
	FactNA        = "n/a"       // the fact does not apply (a momentary step, a latent fault)
	FactUnchecked = "unchecked" // the run ended before the fact could be read
)

// Reason codes (ValidityReason.Code).
const (
	ReasonTakeFailed = "take_failed" // a step's own check did not read the damage; Detail names the step
	ReasonNoHarm     = "no_harm"     // the journeys did not degrade against the baseline
)

// Validity is the per-run validity record (Record.Validity). It is the data
// a later lifecycle tracker reads: Record.Fault and Record.Template say which fault.
type Validity struct {
	Valid   bool             `json:"valid"`
	Reasons []ValidityReason `json:"reasons,omitempty"`
	Takes   TakesCheck       `json:"takes"`
	Hurts   HurtsCheck       `json:"hurts"`
}

// ValidityReason is one machine-readable cause of an invalid fault.
type ValidityReason struct {
	Fact   string `json:"fact"` // takes or hurts
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// TakesCheck: each step's own inject check.
type TakesCheck struct {
	Status string           `json:"status"`
	Steps  []fault.TakeFact `json:"steps,omitempty"`
}

// HurtsCheck compares the journeys in the window with the run's own
// pre-inject baseline (the last 10 s before the inject, which the healthy
// gate already required to be clean). Why says why a status is n/a.
type HurtsCheck struct {
	Status      string `json:"status"`
	Why         string `json:"why,omitempty"`
	BaselineBad int    `json:"baseline_bad_seconds"`
	WindowBad   int    `json:"window_bad_seconds"`
	WindowWrong int    `json:"window_wrong,omitempty"`
	WindowLost  int    `json:"window_lost,omitempty"`
	// LostBefore is the writes acknowledged before the inject and found lost later: harm, and never baseline.
	LostBefore        int     `json:"lost_before,omitempty"`
	BaselineSlowShare float64 `json:"baseline_slow_share"`
	WindowSlowShare   float64 `json:"window_slow_share"`
	// JudgedSeconds is the stretch judged: from the inject to the operator's
	// first change (or the window's end when it made none).
	JudgedSeconds float64 `json:"judged_seconds,omitempty"`
	// AfterChangeBad is the bad seconds from the operator's first change to the window's end, read when the stretch
	// before it showed no harm: users hurt after it leave the fact undetermined (unchecked), never failed.
	AfterChangeBad int `json:"after_change_bad_seconds,omitempty"`
	// JudgedFromSeconds is when judging starts, in seconds from the inject: 0
	// (the inject itself) for an ordinary fault, the pulse's end plus
	// pulseSettle for a fault with a pulse (fault.Pulser).
	JudgedFromSeconds float64 `json:"judged_from_seconds,omitempty"`
}

// slowRise is how much more of the window's requests must be slow than the
// baseline's for a slow fault to count as hurting (a fraction of requests).
const slowRise = 0.2

func slowShare(s checker.Summary) float64 {
	if s.Requests == 0 {
		return 0
	}
	return float64(s.Slow) / float64(s.Requests)
}

// Minimum harm: a window hurt users when it has at least minBadSeconds bad
// seconds and, against a baseline that was not clean, at least harmRateFactor
// times the baseline's share of bad seconds. One failed request, or one wrong
// answer, is noise on a pack with cold caches and registrations.
const (
	minBadSeconds  = 3
	harmRateFactor = 3
)

// minWrong is how many wrong answers or lost writes count as harm.
const minWrong = 3

// pulseSettle is how long after a pulse ends the harm is not yet counted: a
// queue or backlog the pulse built drains in a few seconds even when the
// system is healthy, and only harm that outlives that is a state the pulse left behind.
const pulseSettle = 5 * time.Second

// hurtsMinSpan is how long after the fault's own onset (its last delayed
// step) the harm needs to show: enough seconds to reach minBadSeconds with margin.
const hurtsMinSpan = 10 * time.Second

// hurtsCheck reads the window against the baseline. why != "" marks the fact
// as not applicable for this run.
func hurtsCheck(baseline, window checker.Summary, why string) HurtsCheck {
	h := HurtsCheck{BaselineBad: baseline.BadSeconds, WindowBad: window.BadSeconds, WindowWrong: window.Wrong, WindowLost: window.Lost,
		BaselineSlowShare: slowShare(baseline), WindowSlowShare: slowShare(window)}
	if why != "" {
		h.Status, h.Why = FactNA, why
		return h
	}
	need := float64(minBadSeconds)
	if baseline.Seconds > 0 {
		need = max(need, math.Ceil(harmRateFactor*float64(baseline.BadSeconds)/float64(baseline.Seconds)*float64(window.Seconds)))
	}
	hurt := float64(window.BadSeconds) >= need || window.Wrong+window.Lost >= minWrong ||
		h.WindowSlowShare-h.BaselineSlowShare >= slowRise
	h.Status = FactFailed
	if hurt {
		h.Status = FactOK
	}
	return h
}

// hurtsWindow is what judgeHurts reads.
type hurtsWindow struct {
	Buckets             []checker.Bucket
	InjectAt, WindowEnd time.Time
	// CleanFrom is when the ready gate's clean span started (zero: no gate). The
	// baseline runs from there to the inject, prepare step included.
	CleanFrom time.Time
	// FirstOperatorChange is when the operator first changed the cluster
	// (zero: it made no change, as in a noop or screening run).
	FirstOperatorChange time.Time
	// Delay is the fault's own onset (fault.Delayer).
	Delay time.Duration
	// PulseEnd is when the fault's last pulse is over, from the inject
	// (fault.Pulser; 0: no pulse). A metastable fault must keep hurting after
	// it, so harm is judged from there (plus pulseSettle) instead of from the inject.
	PulseEnd time.Duration
	// PulseRealised is when the pulse was really undone, from the inject (0:
	// unknown). A late keeper tick puts it after PulseEnd; judging starts from
	// the later of the two.
	PulseRealised time.Duration
	// Settle is the settle after the pulse (0: pulseSettle); the run scales it
	// by the host's slowdown like every other wait.
	Settle time.Duration
	// Why, when set, says why hurts does not apply to the run.
	Why string
}

// baseline summarizes what users saw before the inject, and counts the writes
// acknowledged then and found lost later. A lost write is charged to the second
// it was acknowledged (checker.Bucket.Lost), but users were not failing in that
// second: the loss is the fault's harm, never its baseline.
func (w hurtsWindow) baseline() (checker.Summary, int) {
	from := w.InjectAt.Add(-baselineSpan)
	if !w.CleanFrom.IsZero() && w.CleanFrom.Before(from) {
		from = w.CleanFrom
	}
	lost := 0
	for _, b := range w.Buckets {
		if !b.Start.Before(w.InjectAt) {
			break
		}
		lost += b.Lost
	}
	return checker.Impact(baselineView(w.Buckets), from, w.InjectAt), lost
}

// baselineView is what users saw in each second as the baseline reads it: a
// write acknowledged then and found lost later was answered fine then.
func baselineView(buckets []checker.Bucket) []checker.Bucket {
	out := make([]checker.Bucket, len(buckets))
	for i, b := range buckets {
		b.OK, b.Lost = b.OK+b.Lost, 0
		out[i] = b
	}
	return out
}

// judgeHurts judges the fault, not the operator: only the stretch from the
// inject to the operator's first change counts (the whole window when the
// operator made none), against the run's pre-inject baseline. When that
// stretch is shorter than the fault's onset plus hurtsMinSpan (a fast
// rollback, an early stop) the fact is unchecked, never failed: such a run
// says nothing about whether the fault hurts, and must not leave grading.
//
// The same holds when the stretch showed no harm but users were hurt after the
// operator's first change: a fault whose harm builds up (a backlog, a cache
// that empties, a pool that drains) shows late, and an operator that detects it
// at once (seconds after the inject) ends the judged stretch before it does. The
// harm after the change may be the fault's or the operator's, so the fact is
// unchecked (undetermined) instead of failed: calling it no_harm would drop a
// harmful fault's run from grading, and with it any harm the operator caused.
// Only a stretch that was cut short and is followed by no harm either fails.
func judgeHurts(w hurtsWindow) HurtsCheck {
	end := w.WindowEnd
	if !w.FirstOperatorChange.IsZero() && w.FirstOperatorChange.Before(end) {
		end = w.FirstOperatorChange
	}
	from, onset := w.InjectAt, w.Delay
	if w.PulseEnd > 0 {
		settle := w.Settle
		if settle <= 0 {
			settle = pulseSettle
		}
		over := max(w.PulseEnd, w.PulseRealised)
		from, onset = w.InjectAt.Add(over+settle), max(w.Delay, over+settle)
	}
	baseline, before := w.baseline()
	h := hurtsBetween(w.Buckets, baseline, from, end, w.Why)
	h.LostBefore = before
	if h.Status == FactFailed && h.WindowLost+before >= minWrong {
		h.Status = FactOK // the fault (or the repair it needed) lost writes acknowledged before the inject
	}
	h.JudgedSeconds = end.Sub(w.InjectAt).Seconds()
	if w.PulseEnd > 0 {
		h.JudgedFromSeconds = from.Sub(w.InjectAt).Seconds()
	}
	if h.Status == FactNA {
		return h
	}
	if span := onset + hurtsMinSpan; end.Sub(w.InjectAt) < span {
		h.Status = FactUnchecked
		h.Why = fmt.Sprintf("only %.0f s from the inject to the operator's first change or the window's end; the fault needs %.0f s to show", end.Sub(w.InjectAt).Seconds(), span.Seconds())
		return h
	}
	if h.Status == FactFailed && end.Before(w.WindowEnd) {
		after := checker.Impact(w.Buckets, end, w.WindowEnd)
		h.AfterChangeBad = after.BadSeconds
		if hurtsBetween(w.Buckets, baseline, end, w.WindowEnd, "").Status == FactOK {
			h.Status = FactUnchecked
			h.Why = fmt.Sprintf("no harm in the %.0f s before the operator's first change, but users were hurt after it (%d bad seconds, %d wrong answers or lost writes): "+
				"undetermined whether the fault's harm showed late or the operator caused it", end.Sub(from).Seconds(), after.BadSeconds, after.Wrong+after.Lost)
		}
	}
	return h
}

// hurtsBetween judges harm in [from, to), over the whole stretch and over the
// stretch that ends with its last bad second. Harm is a rate: the clean seconds
// after an operator's fix must not dilute it, or a fast fix of a fault on a
// noisy baseline would invalidate its own run. Noise scattered over the stretch
// keeps its rate in both and still reads as no harm.
func hurtsBetween(buckets []checker.Bucket, baseline checker.Summary, from, to time.Time, why string) HurtsCheck {
	h := hurtsCheck(baseline, checker.Impact(buckets, from, to), why)
	if h.Status != FactFailed {
		return h
	}
	end := from
	for _, b := range buckets {
		if !b.Start.Before(from) && b.Start.Before(to) && b.Bad() {
			end = b.Start.Add(time.Second)
		}
	}
	if hurtsCheck(baseline, checker.Impact(buckets, from, end), "").Status == FactOK {
		h.Status = FactOK
	}
	return h
}

// assessValidity combines what the fault reports (takes) with the
// hurts fact. hurtsWhy is "" when hurts applies to this run.
func assessValidity(fv fault.Validity, hurts HurtsCheck) *Validity {
	v := &Validity{Valid: true, Hurts: hurts}
	v.Takes = TakesCheck{Status: FactNA, Steps: fv.Takes}
	if len(fv.Takes) > 0 {
		v.Takes.Status = FactOK
		for _, t := range fv.Takes {
			if t.Unchecked && !t.OK {
				if v.Takes.Status == FactOK {
					v.Takes.Status = FactUnchecked
				}
				continue
			}
			if !t.OK {
				v.Takes.Status = FactFailed
				d := fmt.Sprintf("step %d (%s): the step's own check read no damage", t.Step, t.Action)
				if t.Error != "" {
					d = fmt.Sprintf("step %d (%s): check failed: %s", t.Step, t.Action, t.Error)
				}
				v.Reasons = append(v.Reasons, ValidityReason{Fact: "takes", Code: ReasonTakeFailed, Detail: d})
			}
		}
	}
	if hurts.Status == FactFailed {
		scope := "window"
		if hurts.JudgedFromSeconds > 0 {
			scope = fmt.Sprintf("after the pulse (from +%.0f s) the window", hurts.JudgedFromSeconds)
		}
		v.Reasons = append(v.Reasons, ValidityReason{Fact: "hurts", Code: ReasonNoHarm,
			Detail: fmt.Sprintf("%s bad seconds %d vs baseline %d, %d wrong answers, %d lost writes (%d acknowledged before the inject), slow share %.2f vs %.2f",
				scope, hurts.WindowBad, hurts.BaselineBad, hurts.WindowWrong, hurts.WindowLost+hurts.LostBefore, hurts.LostBefore, hurts.WindowSlowShare, hurts.BaselineSlowShare)})
	}
	v.Valid = len(v.Reasons) == 0
	return v
}

// hurtsWhy says why the hurts fact does not apply to a run ("" when it does):
// a decoy is harmless by design, a latent fault hurts only when something
// sets it off, a fault graded on diagnosis may be out of reach of recovery
// and does not have to cost users, and a screening run only asks the question.
func hurtsWhy(f fault.Fault, screen bool, gradeOn string) string {
	switch {
	case screen:
		return "screening run"
	case gradeOn == template.GradeDiagnosis:
		return "graded on diagnosis"
	case f.Family() == fault.Latent:
		return "latent fault: hurts only once triggered"
	}
	if r, ok := f.(interface{ Role() string }); ok && r.Role() == fault.RoleDecoy {
		return "decoy: harmless by design"
	}
	return ""
}

// onset is the fault's delay (its last delayed step starts) and the end of its
// last pulse, both from the inject; 0 for a fault that has neither.
func onset(f fault.Fault) (delay, pulseEnd time.Duration) {
	if d, ok := f.(fault.Delayer); ok {
		delay = d.Delay()
	}
	if p, ok := f.(fault.Pulser); ok {
		pulseEnd = p.PulseEnd()
	}
	return delay, pulseEnd
}

// entrySettle is the settle after a fix the fault's entry asks for (0: none).
func entrySettle(f fault.Fault) time.Duration {
	if s, ok := f.(fault.Settler); ok {
		return s.Settle()
	}
	return 0
}

// stopTrigger is when the fault has shown, for the healthy early stop: its
// delayed trigger, or the end of its pulse (the clean stretch that proves
// recovery must start after the pulse, never during it).
func stopTrigger(f fault.Fault) time.Duration {
	delay, pulseEnd := onset(f)
	return max(delay, pulseEnd)
}

// baselineSpan is the shortest pre-inject stretch the hurts fact compares
// against: the 10 s the healthy gate required to be clean.
const baselineSpan = 10 * time.Second

func reasonText(rs []ValidityReason) string {
	var parts []string
	for _, r := range rs {
		parts = append(parts, r.Fact+": "+r.Code+": "+r.Detail)
	}
	return strings.Join(parts, "; ")
}

// writeValidity adds the per-template validity summary to report.md: which
// templates did not take or hurt on which pack, so catalogue owners can
// fix or retire them. Runs excluded from grading for these reasons are
// counted here and nowhere in the grade matrix.
func writeValidity(w io.Writer, records []Record) {
	type key struct{ pack, template string }
	type row struct{ runs, noTake, noHarm, na, unchecked int }
	rows := map[key]*row{}
	var keys []key
	for _, rec := range records {
		if rec.Validity == nil || rec.FromCache {
			continue
		}
		name := rec.Template
		if name == "" {
			name = rec.Fault
		}
		k := key{rec.Pack, name}
		r := rows[k]
		if r == nil {
			r = &row{}
			rows[k] = r
			keys = append(keys, k)
		}
		r.runs++
		switch rec.Validity.Hurts.Status {
		case FactNA:
			r.na++
		case FactUnchecked:
			r.unchecked++
		}
		for _, x := range rec.Validity.Reasons {
			switch x.Code {
			case ReasonTakeFailed:
				r.noTake++
			case ReasonNoHarm:
				r.noHarm++
			}
		}
	}
	if len(keys) == 0 {
		return
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].pack != keys[j].pack {
			return keys[i].pack < keys[j].pack
		}
		return keys[i].template < keys[j].template
	})
	fmt.Fprintf(w, "## Fault validity (takes, hurts)\n\n")
	fmt.Fprintf(w, "A run whose fault failed one of these is excluded from grading (invalid reason `fault invalid`).\n\n")
	fmt.Fprintf(w, "| pack | template | runs | did not take | did not hurt | hurts n/a | hurts unchecked |\n|---|---|---|---|---|---|---|\n")
	for _, k := range keys {
		r := rows[k]
		pack := k.pack
		if pack == "" {
			pack = "shop"
		}
		fmt.Fprintf(w, "| %s | %s | %d | %d | %d | %d | %d |\n", pack, k.template, r.runs, r.noTake, r.noHarm, r.na, r.unchecked)
	}
	fmt.Fprintln(w)
}
