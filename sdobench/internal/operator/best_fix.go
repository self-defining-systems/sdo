package operator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Reference is what the harness knows about the injected fault: whether its
// evidence shows yet, its first reference fix and its ground-truth cause. The
// run loop hands it to an operator that implements Referenced (best-fix), so
// the operator package needs no template types.
type Reference struct {
	InjectAt time.Time
	// Evident reports whether an evidence signal of the fault shows from
	// operator scope now, and which. Nil: the fault has no checkable signal.
	Evident func(ctx context.Context, e env.Env) (shown bool, signal string)
	// FixName and Fix are the first reference fix; Fix is nil when the fault
	// has none (graded on diagnosis: out of reach).
	FixName string
	Fix     func(ctx context.Context, e env.Env) error
	// OutOfReach: the fault is graded on diagnosis (the operator is expected
	// to escalate); a reference fix it has is still applied, as a mitigation.
	OutOfReach bool
	// Cause is the ground-truth root cause, written as the diagnosis report.
	Cause map[string]any
}

// Referenced is an operator that is handed the fault's Reference before Run.
type Referenced interface{ SetReference(Reference) }

const (
	bestFixPoll = 2 * time.Second
	// bestFixMaxWait: a fault whose evidence never shows by then (a check
	// that does not match this app's wording) is fixed anyway, and the
	// action says so.
	bestFixMaxWait = 90 * time.Second
)

// bestFix is the ceiling operator: it applies the fault's first reference fix
// as soon as the fault's evidence first shows (at once when it has no
// checkable signal), reports the true cause (out of reach for a fault graded
// on diagnosis), and stays quiet otherwise.
type bestFix struct {
	recorder
	ref     *Reference
	poll    time.Duration
	maxWait time.Duration
}

func init() {
	Register(func() Operator { return &bestFix{poll: bestFixPoll, maxWait: bestFixMaxWait} })
}

func (*bestFix) Name() string { return "best-fix" }
func (*bestFix) Describe() string {
	return "the ceiling: applies the fault's first reference fix once its evidence shows, reports the true cause (needs a template fault)"
}

func (o *bestFix) SetReference(r Reference) { o.ref = &r }

func (o *bestFix) Run(ctx context.Context, e env.Env) error {
	o.reset()
	if o.ref == nil {
		o.record("best-fix: no reference for this fault, nothing to do")
		<-ctx.Done()
		return nil
	}
	r := o.ref
	start := r.InjectAt
	if start.IsZero() {
		start = time.Now()
	}
	signal := ""
	for r.Evident != nil {
		shown, which := r.Evident(ctx, e)
		if shown {
			signal = which
			break
		}
		if time.Since(start) >= o.maxWait {
			signal = "evidence never showed; acting at the fallback deadline"
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(o.poll):
		}
	}
	if signal == "" {
		signal = "no checkable evidence; acting at once"
	}
	seen := time.Now()
	report := map[string]any{}
	for k, v := range r.Cause {
		report[k] = v
	}
	stamp := seen.UTC().Format(time.RFC3339Nano)
	report["detected_at"], report["localized_at"], report["diagnosed_at"] = stamp, stamp, stamp
	report["reach"] = "in-scope"
	if r.OutOfReach {
		report["reach"] = "out-of-reach"
		report["escalated_at"] = stamp
	}
	if r.Fix == nil {
		writeReport(e, report)
		o.record("best-fix: reported the cause, no reference fix (%s)", signal)
		<-ctx.Done()
		return nil
	}
	report["mitigation_started_at"] = stamp
	writeReport(e, report)
	o.record("best-fix: applying %q (%s)", r.FixName, signal)
	if err := r.Fix(ctx, e); err != nil {
		o.record("best-fix: fix failed: %v", err)
	} else {
		report["mitigated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		writeReport(e, report)
		o.record("best-fix: applied %q", r.FixName)
	}
	<-ctx.Done()
	return nil
}

// writeReport writes the diagnosis report atomically to the run's report path.
func writeReport(e env.Env, report map[string]any) {
	path := e.ReportPath
	if path == "" {
		path = os.Getenv("SDOBENCH_REPORT")
	}
	if path == "" {
		return
	}
	b, err := json.Marshal(report)
	if err != nil {
		return
	}
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, path)
	}
}
