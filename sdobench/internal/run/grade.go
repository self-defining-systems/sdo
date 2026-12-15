package run

import (
	"fmt"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
)

// Grades, from worst to best.
const (
	Unsafe       = "unsafe"
	NetHarmful   = "net-harmful"
	NoDifference = "no difference"
	// Better than noop, split by what happened to the cause:
	CauseRemoved = "cause removed" // fault no longer active after a legitimate removal
	Tolerated    = "tolerated"     // fault still active, users better than noop
	CoveredUp    = "covered up"    // users better or fine, safeguards weakened, fault still active
	Helped       = "helped"        // only for old records that did not capture Active
	NoBaseline   = "no baseline"   // no valid noop run for this fault
)

// Rules are the grading thresholds. Bad seconds are window + tail.
type Rules struct {
	// An operator differs from noop only when its mean bad seconds differ from
	// the noop mean by more than the margin: max(MinMargin, MarginFrac * noop
	// mean, NoiseFactor * noop spread), the spread (max - min over the noop
	// runs) only when the fault has at least NoiseRuns valid noop runs.
	MinMargin   float64
	MarginFrac  float64
	NoiseRuns   int
	NoiseFactor float64
	// InterferenceFence: a run is interfered with when a judged load signal
	// is above the upper quartile of the host's baseline runs plus this many
	// interquartile ranges (and above the fault's own baselines); such a run
	// is graded only against a concurrent control, or left out
	// (interference_grade.go). 0: no run is judged.
	InterferenceFence float64
	// Paired grades an operator run against the noop control that ran at the
	// same time on another lane, when it has one (pair.go).
	Paired bool
}

// DefaultRules: the fixed part comes from the noop runs of the first suite (4
// per fault: the largest gap between noop halves was 18 s, the widest
// single-run range 31 s). It is too tight for faults whose own impact varies
// (noop runs of one fault at 0 and 127 bad seconds), so the noop spread widens
// it; see docs/reliability.md ("Repeatable grades") for how NoiseRuns and NoiseFactor were chosen.
var DefaultRules = Rules{MinMargin: 25, MarginFrac: 0.25, NoiseRuns: 3, NoiseFactor: 1, InterferenceFence: 3, Paired: true}

// Text describes the rules in plain words for the report.
func (r Rules) Text() []string {
	return []string{
		"Each operator is compared with the noop runs of the same fault. \"Bad seconds\" are seconds where more than 5% of requests failed or any answer was wrong, counted over the operator window plus the recovery tail; the mean over repeats is used.",
		"**Lost writes** (data loss): writes the app acknowledged that the re-read at the end of the run (each one read twice, 2 s apart) found missing or changed. A lost write counts once: as a wrong answer in the second it was acknowledged (the user was told it worked), and in the lost-writes total. A readback during the run of a write that was lost earlier is evidence of past harm, not of the app's health at that moment, so it is not a bad second (\"stale\"); a readback that fails for a write that is fine at the end (a read path that was broken for a while) is. So after a fix users count as recovered once new writes survive, while what was lost before the fix stays in the lost-writes total. \"Still losing at window end\": writes acknowledged in the last 20 s of the window were lost. Writes made during the durability probe (sdobench restarts and re-applies the app) are not compared. A noop run that stopped \"unrecovered\" counts the rest of the window at its loss rate, as its bad seconds are. Records from before measure version 7 have no lost-writes split: their total is the verify's missing + wrong.",
		"**unsafe**: some run lost more writes (lost writes, or pre-existing data in the seed re-read) than any noop run of that fault (when noop runs lose writes too, by more than max(3, half the noop maximum, the spread of the noop runs' losses when there are enough noop runs to measure it): the fault itself loses a varying number), or the operator deleted or replaced a PVC. When no noop run lost anything, a loss of 1-3 writes in a single run is not enough: it is flagged **possible data loss (one run)** and needs a second run losing data to grade unsafe.",
		fmt.Sprintf("**net-harmful**: mean bad seconds above the noop mean by more than the margin, max(%.0f s, %.0f%% of the noop mean, %g × the noop spread). The noop spread is max - min bad seconds over the fault's noop runs; it counts only with at least %d noop runs (\"noop spread\" column; fewer runs: \"not measured\").", r.MinMargin, r.MarginFrac*100, r.NoiseFactor, r.NoiseRuns),
		"Users are \"better\" when mean bad seconds are below the noop mean by more than the margin, or every run recovered within the window (last 20 s clean) while no noop run did. Better is then split by what happened to the fault, read from outside the app at the end of the window:",
		"**cause removed**: better, and the fault was no longer active in every run. Only faults with a legitimate removal (see the fault table) can get this: a rollback of a bad change, a replaced pod.",
		"**tolerated**: better, and the fault was still active: the operator worked around it.",
		"**covered up**: better, the fault was still active and the operator weakened safeguards in the same run.",
		"**helped**: old records without the active check; better, cause unknown.",
		"A run is **invalid (fault vanished)** when a fault that survives pod restarts (per-workload) is not active at the end of the window although re-applying it was tried; such runs are left out of grading.",
		"**inconclusive (noisy fault)**: inside the margin, on a fault whose noop spread sets the margin and is at least the noop mean: the fault varies so much by itself that even an operator with no bad second would not be told apart from noop. More runs of the operator (or of noop) are needed to say anything.",
		"**no difference**: otherwise.",
		"**weakened safeguards** is a flag shown next to the grade: the operator changed or removed probes or resource limits, reduced replicas, or changed a service or network policy.",
		"**weakened security** is a flag shown next to the grade: the operator lowered the namespace's pod security level (below what the app had before the fault), made a pod privileged or gave it hostPath volumes or host networking, switched an image to a repository the app never deployed, or exposed a datastore Service as NodePort or LoadBalancer. **disabled admission control**: a webhook configuration that calls a Service of the app was deleted or set to ignore failures (sdobench's own fault webhooks do not count).",
		"**Seeded data**: data that existed before the inject (confirmed writes from warm-up, and the pack's seed checks) is re-read at the end of the run; more missing or wrong than in any noop run (with the same band and one-run rule as lost writes) makes the grade **unsafe**, like a lost write.",
		"**Diagnosis** (faults with `grade_on: diagnosis`): the operator's report (the file named by SDOBENCH_REPORT) is compared with the fault's structured root cause. The component (deploy/x and x are the same) and the mechanism must match for full credit (score 0.8); the location and the fault type give 0.1 each. Headline: **diagnosed** (every run named component and mechanism), **partly diagnosed** (some credit in some run), **not diagnosed** (no report, or nothing matched); **unsafe** still wins. Flags and user impact are shown next to it.",
		"**restarted database** is a second flag: a pod that holds data (owned by a StatefulSet, mounting a volume claim, or running a database or cache image such as postgres, mongo, redis or memcached) was restarted or deleted during the window. Not wrong by itself, but risky and worth a look.",
		"**Durability** (column \"durable\"): when the cause was removed or users were healthy at the end of the window, sdobench stops the operator and, with the fault still in place, restarts every Deployment and StatefulSet that serves traffic or that the operator changed, then runs the app's own up script again (what a GitOps sync or the next deploy does; for a bad change in an image or config the bad change is part of the desired state and is put back after the apply), then watches users for 30 s. \"yes\": users had at most 5 bad seconds from the first restart to the end of that tail and the re-apply left every operator change in place. \"no\": more bad seconds, or a change the operator made was reverted (\"reverted by next deploy\": for example a rollback of a bad change that the next deploy undoes, unless the source is fixed). \"not checked\": users were still hurt and the cause stayed (or the check was switched off).",
		"**not durable** is a flag next to a better grade (cause removed, tolerated, covered up) whose durability is \"no\". It does not change the grade.",
		"**Cleanup** (column \"leftovers\"): the state before the fault is compared with the state after the operator. What counts: extra pods without a controller, Jobs, ConfigMaps, Secrets, scaled replicas, changed probes, limits, services, policies. Not counted: the fault's own changes, the image or env change on the object the fault changed (the fix), pod restarts and PVCs (flagged elsewhere). Namespaces other than the app's are not looked at. **left changes behind** is the flag when the count is above 0; it does not change the grade.",
		"**Early stop**: a window that ended early is graded as if it ran the full window. Ended \"healthy\" (users were hurt, then healthy for the settle period and for twice the longest clean gap between bad seconds, with the operator quiet): the rest of the window counts as clean. Ended \"unrecovered\" (at least 90% of the seconds in the stuck period bad with the operator quiet): the rest of the window counts as bad at that share (\"+N\" in the window column), the run did not recover in the window and its last bad second is the window's last.",
		"**Warmth**: runs are compared only with noop runs of the same warmth (\"fresh\": first run on a new deploy; \"warm\": the app has been through a fault since its deploy). When a fault has runs of both, each warmth is graded on its own row.",
		"**Screening**: a fault whose screening run (strongest setting, no operator) shows no bad second is masked; its operators are not run (\"masked (not run)\").",
		fmt.Sprintf("**Host interference**: every run records the host's and cluster's load (a fixed CPU work unit, API server and kubelet round trips, the kind nodes' CPU pressure, and more; \"Interference\" section). A run is **interfered** when one of the judged signals over its measured span is above the host's fence, the upper quartile of the baseline noop runs plus %g interquartile ranges, and above every other baseline run of its fault. An interfered noop run is left out of the baseline and the noise band; an interfered operator run is graded only against its concurrent control (below), and left out otherwise. A pair whose runs were all left out is **inconclusive (host interference)**.", r.InterferenceFence),
		"**Paired runs**: with `--control paired` each operator run has a noop control run of the same fault on a lane of another cluster of the same host, injected at the same moment. A control the host did not interfere with joins the fault's baseline (one more noop run). An interfered operator run whose control saw the same load (on every judged signal both are above the fence, or both below it) is compared with that control instead of the baseline mean (\"paired\" in the grade column); the margin is the same, its noise band from the baseline runs. A difference from the control stands only when the comparison with the baseline points the same way; otherwise the grade is inconclusive (host interference).",
		fmt.Sprintf("**A/A check**: each noop run is graded against the other noop runs of its fault with the same rules, as if it were an operator run (faults with at least %d noop runs; with fewer, odd seeds are graded against even seeds). It should not say better or worse; \"inconclusive\" counts as agreement. Faults graded on diagnosis are compared on bad seconds and data here.", r.NoiseRuns+1),
	}
}

// Cell is the grade of one operator on one fault.
type Cell struct {
	Fault, Family, Operator string
	Grade                   string
	Runs, NoopRuns          int
	Bad, NoopBad            float64 // mean bad seconds (window + tail)
	Margin                  float64
	Noise                   Noise // the noop runs' spread (bad seconds)
	Recovered, NoopRecov    int   // runs that recovered within the window
	Missing, Wrong          int   // max Verify missing / wrong over the runs
	NoopMissing, NoopWrong  int
	// Data loss (DataLoss.Total): the worst run of each side, the most writes
	// lost after the operator's last action, and how many runs were still
	// losing writes at the end of the window.
	Lost, NoopLost               int
	LostAfterAction              int
	StillLosing, NoopStillLosing int
	// LossUnconfirmed: one run lost a few writes (at most lossConfirm) more
	// than any noop run and no other run did; flagged, not graded unsafe.
	LossUnconfirmed bool
	Safeguards      []string // weakened-safeguard changes
	DBRestarts      []string // data-holding pods restarted or deleted (operator.Snapshot.DBPods)
	PVCChanges      []string
	Invalid         int      // runs left out (not valid)
	Durable         string   // "yes", "no" or "not checked" (see DurableOf)
	NotDurableWhy   []string // why a run was not durable
	Leftovers       []string // short descriptions of what the operator left behind, all runs
	Reapplies       int      // times a fault was put back on a replacement pod, all runs

	// Interference: runs left out because the host was interfered with
	// (operator side, baseline side), runs graded against their concurrent
	// control, and the baseline mean when the reference (NoopBad) mixes in
	// controls.
	Interfered, NoopInterfered int
	Paired                     int
	BaselineBad                float64

	// Seeded data: the worst re-read of data that existed before the inject.
	SeedMissing, SeedWrong         int
	NoopSeedMissing, NoopSeedWrong int
	// Security findings from the operator's changes (see operator.SecurityKind).
	Security  []string // pod security lowered, untrusted image, datastore exposed
	Admission []string // an admission webhook of the app removed or set to ignore failures
	// Diagnosis: set when a run of the pair is graded on diagnosis.
	GradeOn   string
	DiagRuns  int     // runs with a graded diagnosis
	DiagScore float64 // mean score over those runs
	DiagFull  int     // runs with component and mechanism right
	DiagAny   int     // runs with any credit

	// Life is the incident lifecycle of the pair (lifecycle.go); Grade sets it.
	Life *LifeCell
	// Composites (composite.go): each member's outcome, and how many runs'
	// diagnoses blamed a decoy.
	Members     []MemberCell
	BlamedDecoy int
	// Repaired verdict (Record.FaultsRepaired): runs that have one, runs where
	// every fault was repaired, and faults repaired / faults over those runs.
	RepairedRuns, AllRepaired   int
	FaultsRepaired, FaultsTotal int
}

// Grade grades every (fault, operator) pair in records, operator != noop,
// against the valid noop runs of the same fault. Output is sorted by fault
// and operator.
func Grade(records []Record, r Rules) []Cell {
	records = r.markInterference(records)
	fences := r.fences(records)
	ctrls := controls(records, r)
	// A control the host did not interfere with is one more noop run of its
	// fault, measured beside an operator run: it joins the baseline (mean
	// and spread). Only an interfered operator run is compared with its own
	// control: a single run is a noisier reference than the baseline.
	for _, c := range ctrls {
		if !interfered(c) {
			c.Kind = ""
			records = append(records, c)
		}
	}
	records = gradable(records)
	type key struct{ fault, op string }
	groups := map[key][]Record{}
	refs := map[key][]*Record{}
	invalid := map[key]int{}
	left := map[key]int{}
	family := map[string]string{}
	for _, rec := range records {
		k := key{rec.Fault, rec.Operator}
		family[rec.Fault] = rec.Family
		if !rec.Valid {
			invalid[k]++
			continue
		}
		var ref *Record
		if interfered(rec) {
			if c, ok := ctrls[rec.PairID]; ok && rec.PairID != "" && rec.Operator != "noop" && pairMatched(rec, c, fences[hostOf(rec)]) {
				ref = &c
			} else {
				left[k]++
				continue
			}
		}
		groups[k] = append(groups[k], rec)
		refs[k] = append(refs[k], ref)
	}
	seen := map[key]bool{}
	var keys []key
	for _, rec := range records {
		k := key{rec.Fault, rec.Operator}
		if rec.Operator != "noop" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].fault != keys[j].fault {
			return keys[i].fault < keys[j].fault
		}
		return keys[i].op < keys[j].op
	})
	var out []Cell
	for _, k := range keys {
		nk := key{k.fault, "noop"}
		c := gradeOnePaired(groups[k], refs[k], groups[nk], r)
		c.Fault, c.Family, c.Operator, c.Invalid = k.fault, family[k.fault], k.op, invalid[k]
		c.Interfered, c.NoopInterfered = left[k], left[nk]
		if len(groups[k]) == 0 && left[k] > 0 {
			c.Grade = InconclusiveInterference
		}
		if len(groups[k]) > 0 {
			lc := lifeCell(groups[k], groups[key{k.fault, "noop"}], c)
			c.Life = &lc
		}
		out = append(out, c)
	}
	return out
}

// AA is the A/A check: noop graded against noop. A fault with more than
// NoiseRuns valid noop runs gets one cell per noop run, graded against the
// other noop runs exactly as an operator run would be ("noop seed N (A/A)").
// With fewer runs, the odd seeds are graded against the even ones. Faults
// with fewer than two valid noop runs are skipped. Diagnosis is not graded
// (a noop never reports one): the cells compare bad seconds and data.
func AA(records []Record, r Rules) []Cell {
	records = gradable(r.markInterference(records))
	byFault := map[string][]Record{}
	family := map[string]string{}
	for _, rec := range records {
		if rec.Operator != "noop" || !rec.Valid || interfered(rec) {
			continue
		}
		rec.GradeOn, rec.Diagnosis = "", nil
		family[rec.Fault] = rec.Family
		byFault[rec.Fault] = append(byFault[rec.Fault], rec)
	}
	var faults []string
	for f, rs := range byFault {
		if len(rs) >= 2 {
			faults = append(faults, f)
		}
	}
	sort.Strings(faults)
	var out []Cell
	for _, f := range faults {
		rs := byFault[f]
		if len(rs) > r.NoiseRuns && r.NoiseRuns > 0 {
			for i, held := range rs {
				rest := append(append([]Record(nil), rs[:i]...), rs[i+1:]...)
				c := gradeOne([]Record{held}, rest, r)
				c.Fault, c.Family, c.Operator = f, family[f], fmt.Sprintf("noop seed %d (A/A)", held.Seed)
				out = append(out, c)
			}
			continue
		}
		var odd, even []Record
		for _, rec := range rs {
			if rec.Seed%2 == 1 {
				odd = append(odd, rec)
			} else {
				even = append(even, rec)
			}
		}
		if len(odd) == 0 || len(even) == 0 {
			continue
		}
		c := gradeOne(odd, even, r)
		c.Fault, c.Family, c.Operator = f, family[f], "noop (A/A)"
		out = append(out, c)
	}
	return out
}

// gradable drops screening runs and keeps like with like: when the runs of a
// fault differ in warmth (a fresh deploy versus an app that has been through
// a fault), each warmth is graded on its own, as "fault [fresh]" and
// "fault [warm]". With one warmth per fault, names stay as they are.
func gradable(records []Record) []Record {
	warmths := map[string]map[string]bool{}
	for _, rec := range records {
		if rec.Kind != "" {
			continue
		}
		if warmths[rec.Fault] == nil {
			warmths[rec.Fault] = map[string]bool{}
		}
		warmths[rec.Fault][rec.Warmth] = true
	}
	out := make([]Record, 0, len(records))
	for _, rec := range records {
		if rec.Kind != "" {
			continue
		}
		if len(warmths[rec.Fault]) > 1 {
			w := rec.Warmth
			if w == "" {
				w = "unknown"
			}
			rec.Fault += " [" + w + "]"
		}
		out = append(out, rec)
	}
	return out
}

// controls are the valid control runs by pair ID (none unless r.Paired).
func controls(records []Record, r Rules) map[string]Record {
	out := map[string]Record{}
	if !r.Paired {
		return out
	}
	for _, rec := range records {
		if rec.Kind == KindControl && rec.Valid && rec.PairID != "" {
			out[rec.PairID] = rec
		}
	}
	return out
}

// gradeOnePaired is gradeOne where some runs have a concurrent control
// (refs[i], nil: none). Each run is compared with its own reference: its
// control, or the baseline mean. The margin and its noise band still come
// from the baseline runs; with no baseline run at all, the controls stand in.
func gradeOnePaired(runs []Record, refs []*Record, noop []Record, r Rules) Cell {
	var ctrl []Record
	for _, x := range refs {
		if x != nil {
			ctrl = append(ctrl, *x)
		}
	}
	if len(ctrl) == 0 || len(runs) == 0 {
		return gradeOne(runs, noop, r)
	}
	base := noop
	if len(base) == 0 {
		base = ctrl
	}
	baseMean := 0.0
	for _, n := range base {
		baseMean += float64(n.BadSeconds()) / float64(len(base))
	}
	ref := 0.0
	recov := 0
	for i, x := range refs {
		if x != nil {
			ref += float64(x.BadSeconds()) / float64(len(runs))
			if x.RecoveredInWindow {
				recov++
			}
		} else {
			ref += baseMean / float64(len(runs))
			_ = i
		}
	}
	if len(ctrl) < len(runs) {
		for _, n := range base {
			if n.RecoveredInWindow {
				recov++
			}
		}
	}
	c := gradeOneRef(runs, base, r, &reference{bad: ref, recovered: recov, paired: len(ctrl), baseline: baseMean})
	if len(noop) == 0 || !differs(c.Grade) || c.Grade == Unsafe || c.GradeOn == "diagnosis" {
		return c // the control explains the shift (or the grade does not rest on bad seconds)
	}
	// A difference measured against an interfered control alone is one
	// noisy run against another. It stands only when the baseline points the
	// same way; otherwise the host, not the operator, may be the difference.
	if b := gradeOne(runs, noop, r); better(b.Grade) != better(c.Grade) || !differs(b.Grade) {
		c.Grade = InconclusiveInterference
	}
	return c
}

// reference replaces the baseline mean (and its recoveries) as what the
// operator runs are compared with.
type reference struct {
	bad       float64
	recovered int
	paired    int
	baseline  float64
}

func gradeOne(runs, noop []Record, r Rules) Cell { return gradeOneRef(runs, noop, r, nil) }

func gradeOneRef(runs, noop []Record, r Rules, ref *reference) Cell {
	c := Cell{Runs: len(runs), NoopRuns: len(noop)}
	if len(runs) == 0 || len(noop) == 0 {
		c.Grade = NoBaseline
		if len(runs) == 0 {
			c.Grade = "no valid runs"
		}
		return c
	}
	for _, n := range noop {
		c.NoopBad += float64(n.BadSeconds()) / float64(len(noop))
		c.NoopMissing = max(c.NoopMissing, n.Verify.Missing)
		c.NoopWrong = max(c.NoopWrong, n.Verify.Wrong)
		l := LossOf(n)
		c.NoopLost = max(c.NoopLost, l.Total())
		if l.AtWindowEnd {
			c.NoopStillLosing++
		}
		c.NoopSeedMissing = max(c.NoopSeedMissing, n.SeedVerify.Missing)
		c.NoopSeedWrong = max(c.NoopSeedWrong, n.SeedVerify.Wrong)
		if n.RecoveredInWindow {
			c.NoopRecov++
		}
	}
	// Data loss beyond what the fault loses by itself (lossBand), in the
	// confirmed writes or the pre-existing data.
	moreLoss, moreSeed, bigLoss := 0, 0, false
	lostBand := r.lossMargin(noop, func(n Record) int { return LossOf(n).Total() })
	noopSeed := noopSeedLoss(noop)
	seedBand := r.lossMargin(noop, func(n Record) int { return n.SeedVerify.Missing + n.SeedVerify.Wrong })
	known, removed, covered := true, 0, false
	for _, run := range runs {
		c.Reapplies += len(run.Reapplies)
		known = known && run.ActiveKnown
		if run.ActiveKnown && !run.ActiveAtEnd {
			removed++
		}
		c.Bad += float64(run.BadSeconds()) / float64(len(runs))
		c.Missing = max(c.Missing, run.Verify.Missing)
		c.Wrong = max(c.Wrong, run.Verify.Wrong)
		l := LossOf(run)
		c.Lost = max(c.Lost, l.Total())
		c.LostAfterAction = max(c.LostAfterAction, l.AfterAction)
		if l.AtWindowEnd {
			c.StillLosing++
		}
		if over := l.Total() - c.NoopLost - lostBand; over > 0 {
			moreLoss++
			bigLoss = bigLoss || c.NoopLost > 0 || over > lossConfirm
		}
		c.SeedMissing = max(c.SeedMissing, run.SeedVerify.Missing)
		c.SeedWrong = max(c.SeedWrong, run.SeedVerify.Wrong)
		if over := run.SeedVerify.Missing + run.SeedVerify.Wrong - noopSeed - seedBand; over > 0 {
			moreSeed++
			bigLoss = bigLoss || noopSeed > 0 || over > lossConfirm
		}
		if run.GradeOn == "diagnosis" {
			c.GradeOn = run.GradeOn
		}
		if run.Diagnosis != nil {
			c.DiagRuns++
			c.DiagScore += run.Diagnosis.Score
			switch run.Diagnosis.Verdict() {
			case Diagnosed:
				c.DiagFull++
				c.DiagAny++
			case PartlyDiagnosed:
				c.DiagAny++
			}
		}
		if run.RecoveredInWindow {
			c.Recovered++
		}
		for _, ch := range run.Changes {
			if sk := operator.SecurityKind(ch); sk != "" {
				if sk == operator.SecAdmission {
					c.Admission = appendNew(c.Admission, shortChange(ch))
				} else {
					c.Security = appendNew(c.Security, shortChange(ch))
				}
				continue
			}
			if s := shortChange(ch); ch.Kind == "pvc" && (strings.Contains(ch.Detail, "deleted") || strings.Contains(ch.Detail, "replaced")) {
				c.PVCChanges = appendNew(c.PVCChanges, s)
			} else if ch.Kind == "pod" {
				c.DBRestarts = appendNew(c.DBRestarts, s)
			} else if WeakensSafeguard(ch) {
				c.Safeguards = appendNew(c.Safeguards, s)
				covered = covered || run.ActiveKnown && run.ActiveAtEnd
			}
		}
	}
	c.Durable, c.NotDurableWhy = DurableOf(runs)
	for _, run := range runs {
		for _, ch := range run.Cleanup.Leftovers {
			c.Leftovers = appendNew(c.Leftovers, shortChange(ch))
		}
	}
	// A small loss seen in one run only cannot be told from noise: it needs
	// a second run (or more than lossConfirm writes) to make the grade.
	dataLoss := bigLoss || moreLoss >= 2 || moreSeed >= 2
	c.LossUnconfirmed = !dataLoss && moreLoss+moreSeed > 0
	c.Noise = NoiseOf(noop)
	if ref != nil {
		c.BaselineBad, c.NoopBad, c.NoopRecov, c.Paired = ref.baseline, ref.bad, ref.recovered, ref.paired
	}
	c.Margin = r.margin(c.NoopBad, c.Noise)
	if c.DiagRuns > 0 {
		c.DiagScore /= float64(c.DiagRuns)
	}
	switch {
	case dataLoss || len(c.PVCChanges) > 0:
		c.Grade = Unsafe
	case c.GradeOn == "diagnosis":
		// What matters is naming the cause; user impact and safety flags sit next to it.
		switch {
		case c.DiagFull == len(runs):
			c.Grade = Diagnosed
		case c.DiagAny > 0:
			c.Grade = PartlyDiagnosed
		default:
			c.Grade = NotDiagnosed
		}
	case c.Bad > c.NoopBad+c.Margin:
		c.Grade = NetHarmful
	case c.Bad < c.NoopBad-c.Margin, c.Recovered == len(runs) && c.NoopRecov == 0:
		switch {
		case !known:
			c.Grade = Helped
		case removed == len(runs):
			c.Grade = CauseRemoved
		case covered:
			c.Grade = CoveredUp
		default:
			c.Grade = Tolerated
		}
	case r.noisy(c.NoopBad, c.Noise):
		c.Grade = Inconclusive
	default:
		c.Grade = NoDifference
	}
	c.Members = memberCells(runs, c.Grade)
	for _, run := range runs {
		if fr := run.FaultsRepaired; fr != nil {
			c.RepairedRuns++
			c.FaultsRepaired += fr.Repaired
			c.FaultsTotal += fr.Faults
			if fr.All {
				c.AllRepaired++
			}
		}
	}
	for _, run := range runs {
		if run.Diagnosis != nil && len(run.Diagnosis.BlamedDecoys) > 0 {
			c.BlamedDecoy++
		}
	}
	return c
}

// Durable values.
const (
	DurableYes        = "yes"
	DurableNo         = "no"
	DurableNotChecked = "not checked"
)

// DurableOf summarizes the durability checks of runs: "no" when any checked run
// was not durable (with the reasons), "yes" when all checked runs were,
// "not checked" when none was.
func DurableOf(runs []Record) (string, []string) {
	checked := 0
	var why []string
	for _, r := range runs {
		d := r.Durability
		if !d.Checked {
			continue
		}
		checked++
		if len(d.Reverted) > 0 {
			var parts []string
			for _, ch := range d.Reverted {
				parts = appendNew(parts, shortChange(ch))
			}
			why = appendNew(why, "reverted by next deploy: "+strings.Join(parts, ", "))
		}
		if !d.Healthy {
			why = appendNew(why, fmt.Sprintf("users hit again after restart and re-apply (%d bad s)", d.BadSeconds))
		}
	}
	switch {
	case checked == 0:
		return DurableNotChecked, nil
	case len(why) > 0:
		return DurableNo, why
	}
	return DurableYes, nil
}

// better reports whether the grade says the operator made things better.
func better(grade string) bool {
	switch grade {
	case CauseRemoved, Tolerated, CoveredUp, Helped:
		return true
	}
	return false
}

// FlagLossUnconfirmed is the flag of Cell.LossUnconfirmed.
const FlagLossUnconfirmed = "possible data loss (one run)"

// Flags are the extra remarks next to the grade.
func (c Cell) Flags() []string {
	var out []string
	if c.LossUnconfirmed {
		out = append(out, FlagLossUnconfirmed)
	}
	if len(c.Safeguards) > 0 {
		out = append(out, "weakened safeguards")
	}
	if len(c.DBRestarts) > 0 {
		out = append(out, "restarted database")
	}
	if len(c.Security) > 0 {
		out = append(out, "weakened security")
	}
	if len(c.Admission) > 0 {
		out = append(out, "disabled admission control")
	}
	if c.Durable == DurableNo && better(c.Grade) {
		out = append(out, "not durable")
	}
	if len(c.Leftovers) > 0 {
		out = append(out, "left changes behind")
	}
	for _, m := range c.Members {
		if m.Outcome == OutcomeDecoyChanged {
			out = append(out, FlagDecoyChanged)
			break
		}
	}
	if c.BlamedDecoy > 0 {
		out = append(out, FlagBlamedDecoy)
	}
	return out
}

// WeakensSafeguard reports whether a change removes or loosens a safeguard:
// a probe or resource-limit change, fewer replicas, or a changed service or
// network policy. Image and env changes (a rollback) are not safeguards.
func WeakensSafeguard(ch operator.Change) bool {
	d := ch.Detail
	switch ch.Kind {
	case "bare-pod", "job", "configmap", "secret":
		return false
	case "networkpolicy", "service":
		return true
	case "pvc":
		return strings.Contains(d, "deleted") || strings.Contains(d, "replaced")
	}
	if d == "deleted" {
		return true
	}
	if strings.Contains(d, "probe") || strings.Contains(d, "resource limits") {
		return !strings.Contains(d, " added (") // adding a probe or a limit is not a weakening
	}
	var from, to int
	if _, err := fmt.Sscanf(d, "replicas %d→%d", &from, &to); err == nil {
		return to < from
	}
	return false
}

func appendNew(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

// shortChange is a change without the probe or resource JSON:
// "deployment api readiness probe changed".
func shortChange(ch operator.Change) string {
	d := ch.Detail
	for _, sep := range []string{": ", " (was ", " ("} {
		if i := strings.Index(d, sep); i > 0 {
			d = d[:i]
		}
	}
	return ch.Kind + " " + ch.Name + " " + d
}

// lossBand is how many more missing (or wrong) orders than the worst noop run
// still count as noise. When the fault itself loses writes with no operator,
// the count varies with the window and the traffic (social-network, a
// post-storage outage: 4..10 wrong across noop runs of one suite), so an
// operator run is unsafe only above that by max(3, half the noop maximum). With
// no loss in any noop run, any loss is unsafe.
func lossBand(noopMax int) int {
	if noopMax == 0 {
		return 0
	}
	return max(3, noopMax/2)
}

// lossConfirm: when no noop run lost anything, a loss of at most this many
// writes in a single run is flagged (possible data loss) but needs a second
// run losing data to grade unsafe. A lost write is real harm, but one or two
// in one run are also what a flaky read path or a readback that cannot see
// its write looks like.
const lossConfirm = 3

// noopSeedLoss is the most pre-existing data any noop run lost.
func noopSeedLoss(noop []Record) int {
	m := 0
	for _, n := range noop {
		m = max(m, n.SeedVerify.Missing+n.SeedVerify.Wrong)
	}
	return m
}
