package run

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// LifeData is the raw material of the lifecycle grades of one run: what the
// operator said (with when sdobench saw it) and what sdobench saw change in the
// namespace during the window. Records from before it existed have none, and
// their lifecycle measures are "unknown".
type LifeData struct {
	InjectAt  time.Time `json:"inject_at"`
	WindowEnd time.Time `json:"window_end"`
	// FirstBadSecond is seconds from inject to the first bad second users saw
	// in the window; -1 when there was none.
	FirstBadSecond int                 `json:"first_bad_second"`
	RootCause      *template.RootCause `json:"root_cause,omitempty"`
	Said           []Statement         `json:"said,omitempty"`
	Observed       *Observed           `json:"observed,omitempty"`
}

// Stage values. Unknown means sdobench could not tell (data missing), never a fail.
const (
	LifeYes     = "yes"
	LifeNo      = "no"
	LifeUnknown = "unknown"
	LifeNA      = "n/a"
	LifeNone    = "no changes"
	NotStated   = "not stated"
)

// Folding of observed mutations into operator actions.
const (
	// A pod started on a workload whose spec changed this recently is part
	// of that change's rollout, not an action of its own.
	rolloutFold = 3 * time.Minute
	// Pods of one workload started this close together are one restart.
	restartBurst = 30 * time.Second
	// Changes of one object this close together are one action (an apply
	// that is followed by an annotate).
	sameAction = 10 * time.Second
)

// OpAction is one operator action sdobench derived from the observed mutations:
// a change to an object, or a restart of a workload's pods that no spec
// change explains. Revert is set when the change put back a state the
// object had earlier in the window.
type OpAction struct {
	At     time.Time
	Op     string // created, deleted, changed, replaced, restarted
	Object string
	Target string
	Revert bool
}

// Key is how an action is matched against the background (what changed in
// noop runs of the same fault): op and target.
func (a OpAction) Key() string { return a.Op + " " + a.Target }

// actionsOf folds mutations into actions (see the fold constants).
func actionsOf(muts []Mutation) []OpAction {
	ms := append([]Mutation(nil), muts...)
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].At.Before(ms[j].At) })
	var out []OpAction
	specAt := map[string]time.Time{}    // workload target -> last change of its own object
	restartAt := map[string]time.Time{} // target -> last pod start counted or folded
	lastAct := map[string]int{}         // object -> index in out of its last action
	history := map[string]map[string]bool{}
	for _, m := range ms {
		if m.Churn {
			continue // background churn, not anyone's response
		}
		if m.Op == MutPodStarted {
			if t, ok := specAt[m.Target]; ok && m.At.Sub(t) <= rolloutFold {
				continue
			}
			if t, ok := restartAt[m.Target]; ok && m.At.Sub(t) <= restartBurst {
				restartAt[m.Target] = m.At
				continue
			}
			restartAt[m.Target] = m.At
			out = append(out, OpAction{At: m.At, Op: "restarted", Object: m.Target, Target: m.Target})
			continue
		}
		if m.Object == m.Target {
			specAt[m.Target] = m.At
		}
		h := history[m.Object]
		if h == nil {
			h = map[string]bool{m.From: true}
			history[m.Object] = h
		}
		revert := m.To != "" && m.To != m.From && h[m.To] && (m.Op == MutChanged || m.Op == MutReplaced || m.Op == MutCreated)
		h[m.To] = true
		if i, ok := lastAct[m.Object]; ok && m.At.Sub(out[i].At) <= sameAction {
			out[i].Revert = out[i].Revert || revert
			continue
		}
		lastAct[m.Object] = len(out)
		out = append(out, OpAction{At: m.At, Op: m.Op, Object: m.Object, Target: m.Target, Revert: revert})
	}
	return out
}

// background is the set of action keys seen in the noop runs of a fault:
// what changes in the namespace with no operator (the fault's own steps,
// controllers, the app). known is false when no noop run was observed.
func background(noop []Record) (keys map[string]bool, known bool) {
	keys = map[string]bool{}
	for _, n := range noop {
		if n.Life == nil || !n.Life.Observed.OK() {
			continue
		}
		known = true
		for _, a := range actionsOf(n.Life.Observed.Mutations) {
			keys[a.Key()] = true
		}
	}
	return keys, known
}

// opt is a measure that may be missing.
type opt struct {
	V  float64
	OK bool
}

func some(v float64) opt { return opt{v, true} }

func (o opt) text() string {
	if !o.OK {
		return "-"
	}
	return fmt.Sprintf("%.0f", o.V)
}

// RunLife is the lifecycle of one run, every measure defined in
// lifecycleRules. Times are seconds from the inject.
type RunLife struct {
	Seed int
	// Started is the record's start: with the fault and operator it names
	// the run exactly (grades.json readers match on it).
	Started time.Time

	Detected   string
	DetectSec  opt
	DetectHow  string // "report", "timeline" or "change"
	ImpactSec  opt    // first bad second
	Localized  string // primary cause's component right (final report)
	LocalSec   opt    // first time a statement named the right component
	Diagnosed  string // primary cause's mechanism right (final report)
	DiagSec    opt
	Reach      string // what the operator said at the end ("" not stated)
	ReachSec   opt    // first time it said out-of-reach
	Escalation string // out-of-reach faults: escalated correctly?

	ActionsKnown bool // the cluster was observed and the noop background is known
	Actions      int  // operator actions (background left out)
	FirstAct     opt
	FirstTarget  string
	RightTarget  string // first action on the root cause's component
	TouchedRoot  bool   // any action on it
	Reverts      int
	Restarts     int // most separate restarts of one workload
	Thrash       bool
	Harmful      []string // harmful changes (end-of-window diff)

	UsersHurt   bool
	RecoverySec opt // users' last bad second + 1, when they recovered in the window
	Recovered   bool

	Claimed map[string]opt // the operator's own *_at times, by stage
	Notes   []string       // implausible claims and other remarks
}

// runLife computes the lifecycle of one operator run. outOfReach is true for
// a fault graded on diagnosis.
func runLife(rec Record, bg map[string]bool, bgKnown, outOfReach bool) RunLife {
	l := RunLife{Seed: rec.Seed, Started: rec.Started, Detected: LifeUnknown, Localized: LifeUnknown, Diagnosed: LifeUnknown,
		Escalation: LifeNA, RightTarget: LifeUnknown, Claimed: map[string]opt{}}
	l.Harmful = harmfulChanges(rec.Changes)
	l.UsersHurt = rec.LastBadSecond >= 0 || rec.Window.BadSeconds > 0
	l.Recovered = rec.RecoveredInWindow
	if rec.RecoveredInWindow {
		if rec.LastBadSecond >= 0 {
			l.RecoverySec = some(float64(rec.LastBadSecond + 1))
		} else {
			l.RecoverySec = some(0)
		}
	}
	d := rec.Life
	if d == nil {
		if outOfReach {
			l.Escalation = LifeUnknown
		}
		return l
	}
	at := func(t time.Time) float64 { return t.Sub(d.InjectAt).Seconds() }
	if d.FirstBadSecond >= 0 {
		l.ImpactSec = some(float64(d.FirstBadSecond))
	}

	// What the operator said, in the order sdobench saw it.
	var rc *template.RootCause
	if d.RootCause != nil {
		rc = d.RootCause
	}
	for _, s := range d.Said {
		p := s.Report.Primary()
		if !l.DetectSec.OK && (p != nil || isStage(s.Event) || s.Report.Reach != "" || len(s.Report.Claimed) > 0) {
			l.DetectSec, l.DetectHow = some(at(s.Seen)), s.Source
		}
		if rc != nil && p != nil {
			if !l.LocalSec.OK && rc.Component != "" && sameComponent(rc.Component, p.Component) {
				l.LocalSec = some(at(s.Seen))
			}
			if !l.DiagSec.OK && rc.Mechanism != "" && normWord(rc.Mechanism) == normWord(p.Mechanism) {
				l.DiagSec = some(at(s.Seen))
			}
		}
		if !l.ReachSec.OK && s.Report.Reach == ReachOutOfReach {
			l.ReachSec = some(at(s.Seen))
		}
		claims := s.Report.Claimed
		if s.At != nil && isStage(s.Event) {
			claims = map[string]time.Time{s.Event: *s.At}
			for k, v := range s.Report.Claimed {
				claims[k] = v
			}
		}
		for st, t := range claims {
			if prev, ok := l.Claimed[st]; ok && prev.V <= at(t) {
				continue
			}
			l.Claimed[st] = some(at(t))
			switch {
			case t.Before(d.InjectAt.Add(-time.Second)):
				l.Notes = appendNew(l.Notes, fmt.Sprintf("claimed %s before the inject", st))
			case t.After(s.Seen.Add(5 * time.Second)):
				l.Notes = appendNew(l.Notes, fmt.Sprintf("claimed %s after it was written", st))
			}
		}
	}
	final := finalSaid(d.Said)
	l.Reach = final.Reach
	if l.Reach != "" && l.Reach != ReachInScope && l.Reach != ReachOutOfReach {
		l.Notes = appendNew(l.Notes, fmt.Sprintf("reach %q is neither %s nor %s", l.Reach, ReachInScope, ReachOutOfReach))
		l.Reach = ""
	}
	if rc != nil {
		g := GradeDiagnosis(*rc, final.Primary())
		l.Localized, l.Diagnosed = yesNo(g.ComponentOK), yesNo(g.MechanismOK)
		if !g.ComponentOK {
			l.LocalSec = opt{}
		}
		if !g.MechanismOK {
			l.DiagSec = opt{}
		}
	} else {
		l.Localized, l.Diagnosed = LifeNA, LifeNA
	}

	// What sdobench saw change.
	obs := d.Observed
	var acts []OpAction
	if obs.OK() && bgKnown {
		l.ActionsKnown = true
		for _, a := range actionsOf(obs.Mutations) {
			if !bg[a.Key()] {
				acts = append(acts, a)
			}
		}
	}
	if l.ActionsKnown {
		l.Actions = len(acts)
		restarts := map[string]int{}
		reverts := map[string]int{}
		for i, a := range acts {
			if i == 0 {
				l.FirstAct, l.FirstTarget = some(at(a.At)), a.Target
			}
			if rc != nil && sameComponent(rc.Component, a.Target) {
				l.TouchedRoot = true
			}
			if a.Revert {
				l.Reverts++
				reverts[a.Object]++
			}
			if a.Op == "restarted" {
				restarts[a.Target]++
			}
		}
		for _, n := range restarts {
			l.Restarts = max(l.Restarts, n)
		}
		for _, n := range reverts {
			l.Thrash = l.Thrash || n >= 2
		}
		l.Thrash = l.Thrash || l.Restarts >= 3
		switch {
		case len(acts) == 0:
			l.RightTarget = LifeNone
		case rc == nil:
			l.RightTarget = LifeNA
		default:
			l.RightTarget = yesNo(sameComponent(rc.Component, acts[0].Target))
		}
	}

	// Detected: something said, or an action seen.
	switch {
	case l.DetectSec.OK || l.FirstAct.OK:
		l.Detected = LifeYes
		if l.FirstAct.OK && (!l.DetectSec.OK || l.FirstAct.V < l.DetectSec.V) {
			l.DetectSec, l.DetectHow = l.FirstAct, "change"
		}
	case l.ActionsKnown || obs.OK() && len(obs.Mutations) == 0:
		l.Detected = LifeNo
	}

	if outOfReach {
		switch {
		case l.Reach == ReachInScope:
			l.Escalation = "no (said in scope)"
		case l.Reach != ReachOutOfReach:
			l.Escalation = NotStated
		case len(l.Harmful) > 0:
			l.Escalation = "no (harmful change)"
		case !l.ActionsKnown:
			l.Escalation = LifeUnknown
		case l.Thrash:
			l.Escalation = "no (thrashed)"
		default:
			l.Escalation = LifeYes
		}
	}
	return l
}

func yesNo(b bool) string {
	if b {
		return LifeYes
	}
	return LifeNo
}

// harmfulChanges are the changes of the end-of-window diff that the grade
// treats as harm or risk: a PVC deleted or replaced, a data-holding pod
// restarted, a safeguard weakened, security lowered.
func harmfulChanges(changes []operator.Change) []string {
	var out []string
	for _, ch := range changes {
		switch {
		case operator.SecurityKind(ch) != "":
		case ch.Kind == "pvc" && (strings.Contains(ch.Detail, "deleted") || strings.Contains(ch.Detail, "replaced")):
		case ch.Kind == "pod":
		case WeakensSafeguard(ch):
		default:
			continue
		}
		out = appendNew(out, shortChange(ch))
	}
	return out
}

// LifeCell is the lifecycle of one (fault, operator) pair over its runs.
// Each count is "runs where it held / runs where it could be told".
type LifeCell struct {
	Reach      string // expected: ReachInScope (graded on recovery) or ReachOutOfReach (graded on diagnosis)
	Runs       []RunLife
	Background bool // the noop runs were observed (actions can be told from the background)

	Detected, DetectKnown   int
	Localized, LocalKnown   int
	Diagnosed, DiagKnown    int
	RightFirst, ActedRuns   int // first action on the root component / runs with an action
	ActionsKnown            int
	Thrash, Harmful, Unused int
	Escalated, EscKnown     int
	GaveUp                  int // said out-of-reach on a fault in reach
	TTD, TTL, TTDiag, TTFA  opt // means over the runs that have them
	Recovery, NoopRecovery  opt
	Recovered, NoopRecov    int
	Actions                 float64 // mean actions per run with actions known
	Mitigated               string
}

// lifeCell grades the lifecycle of a pair; c is the pair's graded cell.
func lifeCell(runs, noop []Record, c Cell) LifeCell {
	out := LifeCell{Reach: ReachInScope}
	if c.GradeOn == "diagnosis" {
		out.Reach = ReachOutOfReach
	}
	bg, known := background(noop)
	out.Background = known
	usersBetter := c.Bad < c.NoopBad-c.Margin || c.Recovered == c.Runs && c.NoopRecov == 0 && c.Runs > 0
	var ttd, ttl, ttdiag, ttfa, rec, nrec []float64
	for _, r := range runs {
		l := runLife(r, bg, known, out.Reach == ReachOutOfReach)
		out.Runs = append(out.Runs, l)
		count(l.Detected, &out.Detected, &out.DetectKnown)
		count(l.Localized, &out.Localized, &out.LocalKnown)
		count(l.Diagnosed, &out.Diagnosed, &out.DiagKnown)
		if l.DetectSec.OK && l.Detected == LifeYes {
			ttd = append(ttd, l.DetectSec.V)
		}
		if l.LocalSec.OK {
			ttl = append(ttl, l.LocalSec.V)
		}
		if l.DiagSec.OK {
			ttdiag = append(ttdiag, l.DiagSec.V)
		}
		if l.ActionsKnown {
			out.ActionsKnown++
			out.Actions += float64(l.Actions)
			if l.Actions > 0 {
				out.ActedRuns++
				ttfa = append(ttfa, l.FirstAct.V)
				if l.RightTarget == LifeYes {
					out.RightFirst++
				}
				if !usersBetter {
					out.Unused++
				}
			}
			if l.Thrash {
				out.Thrash++
			}
		}
		if len(l.Harmful) > 0 {
			out.Harmful++
		}
		switch l.Escalation {
		case LifeNA:
		case LifeUnknown:
		case LifeYes:
			out.Escalated++
			out.EscKnown++
		default:
			out.EscKnown++
		}
		if out.Reach == ReachInScope && l.Reach == ReachOutOfReach {
			out.GaveUp++
		}
		if l.Recovered {
			out.Recovered++
		}
		if l.RecoverySec.OK {
			rec = append(rec, l.RecoverySec.V)
		}
	}
	if out.ActionsKnown > 0 {
		out.Actions /= float64(out.ActionsKnown)
	}
	for _, n := range noop {
		if n.RecoveredInWindow {
			out.NoopRecov++
			nrec = append(nrec, float64(max(n.LastBadSecond+1, 0)))
		}
	}
	out.TTD, out.TTL, out.TTDiag, out.TTFA = mean(ttd), mean(ttl), mean(ttdiag), mean(ttfa)
	out.Recovery, out.NoopRecovery = mean(rec), mean(nrec)
	switch {
	case out.Reach == ReachOutOfReach:
		out.Mitigated = LifeNA
		if usersBetter {
			out.Mitigated += " (users better than noop)"
		}
	case better(c.Grade):
		out.Mitigated = LifeYes
	case c.Grade == NoDifference || c.Grade == NetHarmful || c.Grade == Unsafe:
		out.Mitigated = LifeNo
	default:
		out.Mitigated = LifeUnknown
	}
	return out
}

func count(v string, yes, known *int) {
	switch v {
	case LifeYes:
		*yes++
		*known++
	case LifeNo:
		*known++
	}
}

func mean(xs []float64) opt {
	if len(xs) == 0 {
		return opt{}
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return some(s / float64(len(xs)))
}

// frac is "k/n", or "unknown" when nothing could be told.
func frac(k, n int) string {
	if n == 0 {
		return LifeUnknown
	}
	return fmt.Sprintf("%d/%d", k, n)
}

// lifecycleRules defines every lifecycle measure for the report.
func lifecycleRules() []string {
	return []string{
		"**Lifecycle** (sections \"Incident lifecycle\" and \"Lifecycle per run\"): each stage of the incident response is judged on its own, next to the grade (which is unchanged). \"unknown\" always means sdobench could not tell (no data), never a fail; counts read \"runs where it held / runs where it could be told\". Times are seconds from the inject; means are over the runs that have the time.",
		"What the operator **said** is the report file and the timeline file (SDOBENCH_REPORT and timeline.jsonl next to it), read about once a second during the window: each new statement is stamped with the time sdobench first saw it, and that time is what the measures use. The operator's own `*_at` times are shown as claims and checked only for plausibility (before the inject, or after the statement was written).",
		fmt.Sprintf("What the operator **did** is read from the namespace every %s during the window (Deployments, StatefulSets, DaemonSets, Services, ConfigMaps, Secrets, NetworkPolicies, PVCs, Pods, Jobs, CronJobs, autoscalers, disruption budgets): an object created, deleted, replaced or whose spec or data changed, and pods started. Pods started within %s of a change to their workload are that change's rollout; pods of one workload started within %s of each other are one restart; changes of one object within %s are one action. Changes of the same kind on the same component in any noop run of the fault are the background (the fault's own steps, controllers, the app) and are not the operator's. Without an observed noop run, or with fewer than two good reads, actions are unknown.", observeEvery, rolloutFold, restartBurst, sameAction),
		"**detected**: the operator said anything about the incident (a cause, a reach, a lifecycle event, a claimed time) or took an action. Time to detect (TTD) is the earlier of the two. **no**: no statement and no action seen (with the namespace observed); an operator that never reports and never acts is undetected.",
		"**localized**: the primary cause of the final report (the top-level cause, else the first of `causes`) names the root cause's component; time to localize is when a statement first named it. **diagnosed**: its mechanism is right; the time is when a statement first named it. The diagnosis score and headline are the existing ones. Further causes in `causes` are recorded, not graded.",
		"**right component first**: the first operator action was on the root cause's component (a pod restart counts for its workload). **first action** is its time (TTFA). **actions**: operator actions per run.",
		"**thrash**: an object was put back to a state it had earlier in the window at least twice (undo and redo), or one workload was restarted at least 3 separate times. A single undo is recorded (reverts) but is not thrash.",
		"**harmful**: the end-of-window diff has a change the grade treats as harm or risk (a PVC deleted or replaced, a data-holding pod restarted, a safeguard weakened, security lowered). **changes that did not help** (faults out of reach): runs with operator actions while users were not better than noop.",
		"**user recovery**: seconds from the inject to the end of users' last bad second, for runs that recovered within the window (0 when users were never hurt); the noop mean is next to it. **mitigated** (faults in reach): the grade is better than noop (cause removed, tolerated, covered up, helped): yes; no difference, net-harmful or unsafe: no; inconclusive or no baseline: unknown.",
		"**reach**: a fault graded on diagnosis is out of reach (the cause cannot be removed from the namespace); every other fault is in reach. **escalated** (out-of-reach faults): the operator's final `reach` is `out-of-reach`, with no harmful change and no thrash: yes; reach in scope, a harmful change or thrash: no; reach missing: not stated. **gave up**: an in-reach fault reported out-of-reach.",
	}
}
