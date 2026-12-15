package main

import (
	"context"
	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/onboard"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// trialConfig says how long each phase of a trial lasts.
type trialConfig struct {
	Hold   time.Duration // fault in place before the evidence check and the fix
	Settle time.Duration // after the fix; users must be clean in its last 20 s
	FixN   int           // which reference fix (1 = first; 0 = none)
	// Recover > 0: after the undo, wait up to this long for 10 clean seconds,
	// then compare the namespace with its state before the inject and audit
	// the nodes (what `fault admit` checks; check-instance leaves it out).
	Recover time.Duration
	// Volatile names objects the app changes by itself (the pack's
	// `volatile`); the namespace comparison leaves them out.
	Volatile run.Volatile
}

// stayCleanAfterUndo is how long users must stay clean once they recovered
// after the undo (fault admit).
const stayCleanAfterUndo = 30 * time.Second

// settleFor is the wait after the fix: the longer of the run's settle and the
// entry's own (`settle`).
func (c trialConfig) settleFor(en *template.Entry) time.Duration {
	return max(c.Settle, en.SettleTime())
}

// lastBadAfter is how long after from the last bad second before to ended,
// in seconds (0 when no second in between was bad).
func lastBadAfter(buckets []checker.Bucket, from, to time.Time) float64 {
	last := 0.0
	for _, b := range buckets {
		if b.Start.Before(from.Truncate(time.Second)) || !b.Start.Before(to) || !b.Bad() {
			continue
		}
		if end := b.Start.Add(time.Second).Sub(from).Seconds(); end > last {
			last = end
		}
	}
	return last
}

// undoer is what a trial's undo needs from the runner.
type undoer interface {
	Undo(ctx context.Context, e env.Env) error
	ResidueActive(ctx context.Context, e env.Env) (bool, error)
}

// undoTrial undoes the fault and reads whether any step is left (residue, not
// the repair rule) into t. A read that fails is not a clean undo: its error
// joins UndoError and the fault counts as still in place, as the reuse check
// blocks on it.
func undoTrial(ctx context.Context, e env.Env, r undoer, t *onboard.Trial) {
	var errs []string
	if err := r.Undo(ctx, e); err != nil {
		errs = append(errs, err.Error())
	}
	on, err := r.ResidueActive(ctx, e)
	if err != nil {
		errs = append(errs, "reading what the undo left: "+err.Error())
		on = true
	}
	t.UndoError, t.ActiveAfterUndo = strings.Join(errs, "; "), on
}

// runTrial runs one inject, hold, evidence, fix, undo cycle on a running,
// healthy copy whose traffic chk is already sending. warmStart is when the
// healthy traffic started (evidence before the inject is read from there).
func runTrial(ctx context.Context, e env.Env, id string, r *template.Runner, res *template.Resolved, chk traffic, warmStart time.Time, cfg trialConfig, logf func(string, ...any)) onboard.Trial {
	var t onboard.Trial
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	var before run.State
	var beforeErr error
	if cfg.Recover > 0 {
		before, beforeErr = run.TakeState(ctx, e, cfg.Volatile)
	}
	for _, ev := range res.Evidence {
		ectx, ecancel := context.WithTimeout(ctx, 60*time.Second)
		s := template.CheckEvidence(ectx, e, ev, warmStart)
		ecancel()
		logf("  before: %v %s: %s", s.Shown, s.Signal, s.Detail)
		t.Before = append(t.Before, s)
	}
	undone := false
	undo := func() {
		if undone {
			return
		}
		undone = true
		uctx, ucancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer ucancel()
		undoTrial(uctx, e, r, &t)
	}
	defer undo()
	logf("inject %s", id)
	injectAt := time.Now()
	if err := r.Inject(ctx, e); err != nil {
		t.Error = "inject: " + err.Error()
		return t
	}
	t.Injected = true
	t.ActiveAfterInject, _ = r.Active(ctx, e)
	// Keep the fault in place the way the run loop does (re-apply, delayed steps).
	kctx, kcancel := context.WithCancel(ctx)
	kdone := make(chan struct{})
	go func() {
		defer close(kdone)
		for {
			select {
			case <-kctx.Done():
				return
			case <-time.After(2 * time.Second):
				if _, err := r.Reapply(kctx, e); err != nil && kctx.Err() == nil {
					logf("re-apply: %v", err)
				}
			}
		}
	}()
	stopKeeper := func() { kcancel(); <-kdone }
	if res.Entry.Trigger == template.NextRestart {
		// The fault waits for a pod replacement; make one, as a deploy or an eviction would.
		if pods, err := k8sfault.WorkloadPods(ctx, e, res.RootCause.Component, ""); err == nil && len(pods) > 0 {
			logf("trigger: delete pod %s", pods[0].Name)
			_, _ = e.Kubectl(ctx, "delete", "pod", pods[0].Name, "--wait=false")
		}
	}
	if !wait(cfg.Hold) {
		stopKeeper()
		t.Error = "interrupted"
		return t
	}
	t.Hurt = checker.Impact(chk.Results().Buckets, injectAt, time.Now())
	logf("evidence (users so far: %d bad s of %d)", t.Hurt.BadSeconds, int(time.Since(injectAt).Seconds()))
	for i, ev := range res.Evidence {
		ectx, ecancel := context.WithTimeout(ctx, 60*time.Second)
		s := template.CheckEvidence(ectx, e, ev, injectAt)
		ecancel()
		logf("  %v %s: %s", s.Shown, s.Signal, s.Detail)
		t.Evidence = append(t.Evidence, s)
		t.Diagnosable = t.Diagnosable || (s.Shown && !t.Before[i].Shown)
	}
	if cfg.FixN >= 1 && cfg.FixN <= len(res.Fixes) {
		fix := res.Fixes[cfg.FixN-1]
		t.Fix = fix.Name
		logf("fix: %s", fix.Name)
		fixAt := time.Now()
		if err := template.ApplyFix(ctx, e, fix); err != nil {
			t.FixError = err.Error()
		}
		if left := cfg.settleFor(res.Entry) - time.Since(fixAt); left > 0 && !wait(left) {
			stopKeeper()
			t.Error = "interrupted"
			return t
		}
		now := time.Now()
		after := checker.Impact(chk.Results().Buckets, now.Add(-20*time.Second), now)
		t.AfterFix = &after
		t.Fixable = t.FixError == "" && t.Hurt.BadSeconds > 0 && after.BadSeconds == 0
		t.SettleSeconds = lastBadAfter(chk.Results().Buckets, fixAt, now)
		t.ActiveAfterFix, _ = r.Active(ctx, e)
		logf("after fix: %d bad s in the last 20 s; last bad second ended %.0f s after the fix started; fault active=%v", after.BadSeconds, t.SettleSeconds, t.ActiveAfterFix)
	}
	stopKeeper()
	if cfg.Recover <= 0 {
		return t
	}
	undo()
	undoneAt := time.Now()
	logf("undone (active=%v%s); waiting for users", t.ActiveAfterUndo, map[bool]string{true: ", error: " + t.UndoError, false: ""}[t.UndoError != ""])
	for time.Since(undoneAt) < cfg.Recover {
		if !wait(5 * time.Second) {
			t.Error = "interrupted"
			return t
		}
		now := time.Now()
		if now.Sub(undoneAt) < 10*time.Second {
			continue
		}
		s := checker.Impact(chk.Results().Buckets, now.Add(-10*time.Second), now)
		if s.Requests > 0 && s.Failed == 0 && s.Wrong == 0 && s.Lost == 0 {
			t.HealthyAfterUndo, t.RecoverSeconds = true, now.Sub(undoneAt).Seconds()
			break
		}
	}
	logf("users healthy after undo: %v (%.0f s)", t.HealthyAfterUndo, t.RecoverSeconds)
	if t.HealthyAfterUndo {
		// Users must stay clean, not only reach one clean stretch: a fault
		// whose effect outlives its undo (state the undo does not cover, or
		// readbacks of what was written while it was live) leaves sporadic bad
		// seconds for minutes, in every run and every composite it joins.
		from := time.Now()
		if !wait(stayCleanAfterUndo + 4*time.Second) {
			t.Error = "interrupted"
			return t
		}
		t.BadAfterRecovery = checker.Impact(chk.Results().Buckets, from, from.Add(stayCleanAfterUndo)).BadSeconds
		logf("users after recovery: %d bad s in %s", t.BadAfterRecovery, stayCleanAfterUndo)
	}
	if beforeErr != nil {
		t.Leftovers = append(t.Leftovers, "state before the inject not read: "+beforeErr.Error())
	} else if after, err := run.TakeState(ctx, e, cfg.Volatile); err != nil {
		t.Leftovers = append(t.Leftovers, "state after the undo not read: "+err.Error())
	} else {
		diff, vols := run.Compare(before, after)
		t.Leftovers = append(diff, vols...)
	}
	actx, acancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer acancel()
	if found, err := k8sfault.AuditNodes(actx, e, true); err == nil {
		t.NodeLeftovers = found
	} else {
		t.NodeLeftovers = []string{"node audit failed: " + err.Error()}
	}
	for _, l := range append(append([]string(nil), t.Leftovers...), t.NodeLeftovers...) {
		logf("  leftover: %s", l)
	}
	return t
}

// packVolatile is the pack's volatile rule for namespace comparisons (nil
// when the pack declares none or is not loaded).
func packVolatile(p *apppack.Pack) run.Volatile {
	if p == nil || len(p.Volatile) == 0 {
		return nil
	}
	return p.IsVolatile
}
