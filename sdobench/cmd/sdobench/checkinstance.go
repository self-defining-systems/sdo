package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// checkReport is what check-instance prints.
type checkReport struct {
	Instance  string             `json:"instance"`
	GradeOn   string             `json:"grade_on"`
	RootCause template.RootCause `json:"root_cause"`
	// Hurt: users during the hold (inject .. evidence check).
	Hurt     checker.Summary `json:"users_during_fault"`
	Evidence []template.Seen `json:"evidence"`
	// Before: the same signals on the healthy app just before inject; a signal
	// that shows there does not count.
	Before []template.Seen `json:"evidence_before"`
	// Diagnosable: at least one evidence signal showed from operator scope
	// during the fault and not before it.
	Diagnosable bool   `json:"diagnosable"`
	Fix         string `json:"fix,omitempty"`
	FixEffect   string `json:"fix_effect,omitempty"`
	FixError    string `json:"fix_error,omitempty"`
	// AfterFix: users in the last CleanTail of the settle time after the fix.
	AfterFix *checker.Summary `json:"users_after_fix,omitempty"`
	// Fixable: users were hurt and are healthy after the fix (no bad second).
	Fixable        bool   `json:"fixable"`
	ActiveAfterFix bool   `json:"active_after_fix"`
	UndoError      string `json:"undo_error,omitempty"`
	// ActiveAfterUndo: the fault is still in place after the harness undo (state not clean).
	ActiveAfterUndo bool     `json:"active_after_undo"`
	Failures        []string `json:"failures,omitempty"`
	Error           string   `json:"error,omitempty"`
}

// runCheckInstance implements `sdobench check-instance`: deploy, warm up,
// inject, look for the evidence the way an operator would, apply the entry's
// reference fix (as an operator, before the harness undo), watch users, undo.
func runCheckInstance(args []string) int {
	fs := flag.NewFlagSet("check-instance", flag.ContinueOnError)
	file := fs.String("file", "", "instances file or one instance (JSON)")
	id := fs.String("id", "", "instance ID; optional when the file holds one instance")
	set := fs.String("set", "", "override parameters")
	packDir := fs.String("pack", "", "app pack (default: the built-in shop with deploy/up.sh)")
	ns := fs.String("namespace", "", "namespace to deploy into and use (required)")
	port := fs.Int("nodeport", 30080, "entry NodePort (built-in shop)")
	deploy := fs.Bool("deploy", true, "deploy a fresh copy first (down, up)")
	warm := fs.Duration("warmup", 20*time.Second, "traffic before inject; the last 10 s must be clean")
	hold := fs.Duration("hold", 45*time.Second, "fault in place before the evidence check and the fix")
	settle := fs.Duration("settle", 60*time.Second, "after the fix; users must be clean in its last 20 s")
	fixN := fs.Int("fix", 1, "which reference fix to apply (1 = first; 0 = none)")
	noInject := fs.Bool("no-inject", false, "only check the evidence on the healthy app (false positives)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *file == "" || *ns == "" {
		fmt.Fprintln(os.Stderr, "usage: sdobench check-instance --file F [--id ID] --namespace NS [--pack DIR]")
		return 2
	}
	pack, err := loadPack(*packDir)
	if err == nil {
		err = loadEntries(pack)
	}
	in, _, perr := pickInstance(*file, *id)
	if err == nil {
		err = perr
	}
	if err == nil {
		in, err = applySet(in, *set)
	}
	var r *template.Runner
	if err == nil {
		r, err = template.AsFault(in, appOf(pack))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	e := env.Env{Namespace: *ns, NodePort: *port, RepoRoot: repoRoot()}.WithDefaults()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logf := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "%s [%s] %s\n", time.Now().Format("15:04:05"), *ns, fmt.Sprintf(format, a...))
	}
	res, err := in.Resolve(e.Namespace)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	rep := checkReport{Instance: in.ID(), GradeOn: res.Entry.Grade(), RootCause: res.RootCause}
	done := func() int { return finishCheck(os.Stdout, os.Stderr, &rep, *fixN, len(res.Fixes)) }

	if *deploy {
		logf("deploy")
		if pack != nil {
			_ = pack.Remove(ctx, e, nil)
			err = pack.Deploy(ctx, e, os.Stderr)
		} else {
			root := e.RepoRoot
			_, _ = e.Exec(ctx, filepath.Join(root, "deploy", "down.sh"), e.Namespace)
			_, err = e.Exec(ctx, filepath.Join(root, "deploy", "up.sh"), e.Namespace, strconv.Itoa(e.NodePort))
		}
		if err != nil {
			rep.Error = "deploy: " + err.Error()
			return done()
		}
	}
	var chk traffic
	if pack != nil {
		chk, _, err = packTraffic(ctx, pack.Dir, e, 0, 500*time.Millisecond, 3*time.Second, nil, nil)
	} else {
		chk, err = checker.New(checker.Config{BaseURL: e.BaseURL(), Rate: 20})
	}
	if err != nil {
		rep.Error = "traffic: " + err.Error()
		return done()
	}
	tctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	tdone := make(chan struct{})
	go func() { _ = chk.Run(tctx); close(tdone) }()
	defer func() { cancel(); <-tdone }()
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	healthy := false
	for i := 0; i < 2 && !healthy; i++ {
		if !wait(*warm) {
			rep.Error = "interrupted"
			return done()
		}
		now := time.Now()
		s := checker.Impact(chk.Results().Buckets, now.Add(-10*time.Second), now)
		healthy = s.Requests > 0 && s.Failed == 0 && s.Wrong == 0 && s.Lost == 0
	}
	if !healthy {
		rep.Error = "no healthy baseline before inject"
		return done()
	}

	warmStart := time.Now().Add(-2 * *warm)
	if *noInject {
		for _, ev := range res.Evidence {
			ectx, ecancel := context.WithTimeout(ctx, 60*time.Second)
			s := template.CheckEvidence(ectx, e, ev, warmStart)
			ecancel()
			logf("  before: %v %s: %s", s.Shown, s.Signal, s.Detail)
			rep.Before = append(rep.Before, s)
		}
		return finishCheck(os.Stdout, os.Stderr, &rep, 0, len(res.Fixes))
	}
	t := runTrial(ctx, e, in.ID(), r, res, chk, warmStart, trialConfig{Hold: *hold, Settle: *settle, FixN: *fixN}, logf)
	rep.Hurt, rep.Evidence, rep.Before, rep.Diagnosable = t.Hurt, t.Evidence, t.Before, t.Diagnosable
	rep.FixError, rep.AfterFix, rep.Fixable, rep.ActiveAfterFix = t.FixError, t.AfterFix, t.Fixable, t.ActiveAfterFix
	rep.UndoError, rep.ActiveAfterUndo, rep.Error = t.UndoError, t.ActiveAfterUndo, t.Error
	if t.Fix != "" {
		fix := res.Fixes[*fixN-1]
		rep.Fix, rep.FixEffect = fix.Name, fix.Effect
	}
	return done()
}

// finishCheck prints the report and returns the exit code: nonzero when the check errored, when the requested
// reference fix does not exist, fails to apply, leaves users hurt or (when it removes the cause) the fault active, or when the undo fails
// or leaves the fault in place. Each reason is listed in the report and on stderr.
func finishCheck(w, errw io.Writer, rep *checkReport, fixN, nFixes int) int {
	if rep.Error != "" {
		rep.Failures = append(rep.Failures, rep.Error)
	}
	{
		if fixN >= 1 && fixN > nFixes {
			rep.Failures = append(rep.Failures, fmt.Sprintf("no reference fix %d: the entry has %d", fixN, nFixes))
		}
		if fixN >= 1 && rep.Fix != "" {
			if rep.FixError != "" {
				rep.Failures = append(rep.Failures, fmt.Sprintf("fix %q failed: %s", rep.Fix, rep.FixError))
			}
			// A mitigating fix leaves the cause in place by definition (a rotated Secret stays rotated): only a fix that
			// removes the cause must leave the fault inactive.
			if rep.ActiveAfterFix && rep.FixEffect != template.Mitigates {
				rep.Failures = append(rep.Failures, fmt.Sprintf("the fault is still active after the fix %q", rep.Fix))
			}
			if rep.AfterFix != nil && rep.AfterFix.BadSeconds > 0 {
				rep.Failures = append(rep.Failures, fmt.Sprintf("users still hurt after the fix %q: %d bad seconds in its last 20 s", rep.Fix, rep.AfterFix.BadSeconds))
			}
		}
		if rep.UndoError != "" {
			rep.Failures = append(rep.Failures, "undo failed: "+rep.UndoError)
		}
		if rep.ActiveAfterUndo {
			rep.Failures = append(rep.Failures, "the fault is still active after the undo: state is not clean")
		}
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Fprintln(w, string(b))
	for _, f := range rep.Failures {
		fmt.Fprintln(errw, "check-instance: FAIL: "+f)
	}
	if len(rep.Failures) > 0 {
		return 1
	}
	return 0
}
