package run

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

type causeFault struct {
	fault.Fault
	on string
}

func (c causeFault) RootCause(ns string) (template.RootCause, string, error) {
	return testCause, c.on, nil
}

func TestGradeReportThroughRootCauser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.json")
	if err := os.WriteFile(path, []byte(`{"component":"deployment/api","mechanism":"network-delay"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	d, on := gradeReport(causeFault{on: "diagnosis"}, "ns", path)
	if d == nil || on != "diagnosis" || d.Verdict() != Diagnosed {
		t.Fatalf("got %+v %q", d, on)
	}
	// No report: still graded, as not diagnosed. A fault without a root cause: not graded.
	if d, _ := gradeReport(causeFault{}, "ns", filepath.Join(t.TempDir(), "none.json")); d == nil || d.Submitted {
		t.Fatalf("missing report: %+v", d)
	}
	if d, on := gradeReport(nil, "ns", path); d != nil || on != "" {
		t.Fatal("a fault without a root cause is not graded")
	}
}
