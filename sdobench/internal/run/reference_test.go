package run

import (
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

func TestReferenceOfUsesTheFirstFixAndCheckableEvidence(t *testing.T) {
	res := &template.Resolved{
		Entry:     &template.Entry{},
		RootCause: template.RootCause{Component: "deploy/api", Mechanism: "image-wrong", Summary: "bad image"},
		Evidence:  []template.Evidence{{Signal: "a metric", Metric: "errors"}},
		Fixes:     []template.Fix{{Name: "first"}, {Name: "second"}},
	}
	ref := referenceOf(res, time.Now())
	if ref.FixName != "first" || ref.Fix == nil || ref.OutOfReach {
		t.Errorf("fix %q nil=%v out=%v", ref.FixName, ref.Fix == nil, ref.OutOfReach)
	}
	if ref.Evident != nil {
		t.Error("metric-only evidence is not checkable: Evident must be nil (act at once)")
	}
	if ref.Cause["component"] != "deploy/api" || ref.Cause["mechanism"] != "image-wrong" {
		t.Errorf("cause %v", ref.Cause)
	}
	res.Evidence = append(res.Evidence, template.Evidence{Signal: "crash", Kubectl: []string{"get", "pods"}, Expect: "x"})
	if referenceOf(res, time.Now()).Evident == nil {
		t.Error("a kubectl signal is checkable")
	}
}

func TestReferenceOfMarksDiagnosisEntriesOutOfReach(t *testing.T) {
	res := &template.Resolved{Entry: &template.Entry{GradeOn: template.GradeDiagnosis}}
	ref := referenceOf(res, time.Now())
	if !ref.OutOfReach || ref.Fix != nil {
		t.Errorf("out=%v fix nil=%v", ref.OutOfReach, ref.Fix == nil)
	}
}
