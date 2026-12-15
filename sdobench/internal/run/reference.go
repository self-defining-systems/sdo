package run

import (
	"context"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// resolvedFaulter is a template instance (template.Runner, the CLI's by-ID
// wrapper) that can show its resolved entry for a namespace once injected.
type resolvedFaulter interface {
	Resolved(ns string) (*template.Resolved, error)
}

// referenceFor is the Reference handed to a Referenced operator (best-fix):
// the instance's evidence checks, its first reference fix and its root cause.
// ok is false for a fault that is not a template instance (or a composite).
func referenceFor(f fault.Fault, ns string, injectAt time.Time) (operator.Reference, bool) {
	rf, isInst := f.(resolvedFaulter)
	if !isInst {
		return operator.Reference{}, false
	}
	res, err := rf.Resolved(ns)
	if err != nil {
		return operator.Reference{}, false
	}
	return referenceOf(res, injectAt), true
}

// referenceOf builds the Reference of a resolved instance. Metric signals are
// not checkable; when only those exist, Evident is nil (act at once).
func referenceOf(res *template.Resolved, injectAt time.Time) operator.Reference {
	ref := operator.Reference{InjectAt: injectAt, Cause: map[string]any{
		"component":  res.RootCause.Component,
		"location":   string(res.RootCause.Location),
		"fault_type": string(res.RootCause.FaultType),
		"mechanism":  res.RootCause.Mechanism,
		"summary":    "reference: " + res.RootCause.Summary,
	}}
	var checks []template.Evidence
	for _, ev := range res.Evidence {
		if ev.Metric == "" {
			checks = append(checks, ev)
		}
	}
	if len(checks) > 0 {
		ref.Evident = func(ctx context.Context, e env.Env) (bool, string) {
			for _, ev := range checks {
				cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				s := template.CheckEvidence(cctx, e, ev, injectAt)
				cancel()
				if s.Shown {
					return true, "evidence: " + strings.TrimSpace(ev.Signal)
				}
			}
			return false, ""
		}
	}
	ref.OutOfReach = res.Entry.Grade() == template.GradeDiagnosis
	if len(res.Fixes) > 0 {
		fix := res.Fixes[0]
		ref.FixName = fix.Name
		ref.Fix = func(ctx context.Context, e env.Env) error { return template.ApplyFix(ctx, e, fix) }
	}
	return ref
}
