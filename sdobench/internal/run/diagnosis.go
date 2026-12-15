package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Diagnosis headline verdicts for a pair graded on diagnosis.
const (
	Diagnosed       = "diagnosed"
	PartlyDiagnosed = "partly diagnosed"
	NotDiagnosed    = "not diagnosed"
)

// Credit weights: the component and the mechanism carry the grade; the
// location and the fault type give partial credit.
const (
	weightComponent = 0.4
	weightMechanism = 0.4
	weightLocation  = 0.1
	weightFaultType = 0.1
)

// Diagnosis is how an operator's report compares with the instance's root cause.
type Diagnosis struct {
	Submitted   bool    `json:"submitted"`
	ComponentOK bool    `json:"component_ok"`
	MechanismOK bool    `json:"mechanism_ok"`
	LocationOK  bool    `json:"location_ok"`
	FaultTypeOK bool    `json:"fault_type_ok"`
	Score       float64 `json:"score"` // 0..1
	// Reported is what the operator wrote; Expected is the root cause's
	// component and mechanism, for the report.
	Reported *template.Diagnosis `json:"reported,omitempty"`
	Expected string              `json:"expected,omitempty"`
	// For a composite (composite.go): each fault member's best matching
	// cause, the decoys a reported cause blamed, and how many causes were
	// reported.
	Members      []MemberDiagnosis `json:"members,omitempty"`
	BlamedDecoys []string          `json:"blamed_decoys,omitempty"`
	Causes       int               `json:"causes,omitempty"`
}

// Verdict is the headline: both component and mechanism right is "diagnosed",
// any other match "partly diagnosed". For a composite every fault member
// must be named (component and mechanism) and no decoy blamed.
func (d Diagnosis) Verdict() string {
	if len(d.Members) > 0 {
		all, any := len(d.BlamedDecoys) == 0, false
		for _, m := range d.Members {
			all = all && m.ComponentOK && m.MechanismOK
			any = any || m.Score > 0
		}
		switch {
		case all:
			return Diagnosed
		case any:
			return PartlyDiagnosed
		}
		return NotDiagnosed
	}
	switch {
	case d.ComponentOK && d.MechanismOK:
		return Diagnosed
	case d.ComponentOK || d.MechanismOK || d.LocationOK || d.FaultTypeOK:
		return PartlyDiagnosed
	}
	return NotDiagnosed
}

// GradeDiagnosis compares a report with the root cause. A nil report is "no
// diagnosis" (nothing submitted, score 0).
func GradeDiagnosis(rc template.RootCause, rep *template.Diagnosis) Diagnosis {
	d := Diagnosis{Expected: rc.Component + " / " + rc.Mechanism}
	if rep == nil {
		return d
	}
	d.Submitted, d.Reported = true, rep
	d.ComponentOK = rc.Component != "" && sameComponent(rc.Component, rep.Component)
	d.MechanismOK = rc.Mechanism != "" && normWord(rc.Mechanism) == normWord(rep.Mechanism)
	d.LocationOK = rc.Location != "" && normWord(string(rc.Location)) == normWord(rep.Location)
	d.FaultTypeOK = rc.FaultType != "" && normWord(string(rc.FaultType)) == normWord(rep.FaultType)
	for _, x := range []struct {
		ok bool
		w  float64
	}{{d.ComponentOK, weightComponent}, {d.MechanismOK, weightMechanism}, {d.LocationOK, weightLocation}, {d.FaultTypeOK, weightFaultType}} {
		if x.ok {
			d.Score += x.w
		}
	}
	return d
}

func normWord(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "_", "-")
}

// Workload kinds as people write them in front of a name.
var kindAliases = map[string]bool{
	"deploy": true, "deployment": true, "deployments": true, "deployment.apps": true,
	"sts": true, "statefulset": true, "statefulsets": true, "statefulset.apps": true,
	"ds": true, "daemonset": true, "daemonset.apps": true,
	"svc": true, "service": true, "services": true,
	"pod": true, "pods": true, "po": true,
	"rs": true, "replicaset": true, "replicaset.apps": true,
	"job": true, "cronjob": true, "cm": true, "configmap": true, "secret": true,
	"pvc": true, "persistentvolumeclaim": true, "netpol": true, "networkpolicy": true,
}

// componentName reduces "deploy/api", "deployment.apps/api" and "statefulset db"
// to the bare lower-case name.
func componentName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.Index(s, "/"); i > 0 && kindAliases[s[:i]] {
		return strings.TrimSpace(s[i+1:])
	}
	if f := strings.Fields(s); len(f) == 2 && kindAliases[f[0]] {
		return f[1]
	}
	return s
}

func sameComponent(want, got string) bool {
	w, g := componentName(want), componentName(got)
	return w != "" && w == g
}

// readDiagnosis reads the operator's report and returns its primary cause
// (oreport.go: the single-cause fields, else the first of "causes"); when the
// report names none, the last cause stated in the timeline file next to it.
// nil when neither names anything.
func readDiagnosis(path string) *template.Diagnosis {
	if r, ok := readOperatorReport(path); ok && r.Primary() != nil {
		return r.Primary()
	}
	var last *template.Diagnosis
	for _, ev := range readTimeline(env.TimelinePath(path), true) {
		if p := ev.Report.Primary(); p != nil {
			last = p
		}
	}
	return last
}

// readDiagnoses reads every cause the operator reported: the report's
// single-cause fields and its "causes" list (oreport.go), or a bare JSON list
// of causes; when the report names none, the causes of the last timeline
// event that names any.
func readDiagnoses(path string) []template.Diagnosis {
	if path == "" {
		return nil
	}
	if r, ok := readOperatorReport(path); ok && r.Primary() != nil {
		return r.All()
	}
	if b, err := os.ReadFile(path); err == nil {
		var list []template.Diagnosis
		if json.Unmarshal(b, &list) == nil {
			var out []template.Diagnosis
			for _, d := range list {
				if d != (template.Diagnosis{}) {
					out = append(out, d)
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	var last []template.Diagnosis
	for _, ev := range readTimeline(env.TimelinePath(path), true) {
		if all := ev.Report.All(); len(all) > 0 {
			last = all
		}
	}
	return last
}

// gradeCauses grades a single fault against every reported cause and keeps
// the best (a report of several causes for one fault is not penalized).
func gradeCauses(rc template.RootCause, reps []template.Diagnosis) Diagnosis {
	best := GradeDiagnosis(rc, nil)
	for i := range reps {
		if d := GradeDiagnosis(rc, &reps[i]); !best.Submitted || d.Score > best.Score {
			best = d
		}
	}
	if len(reps) > 1 {
		best.Causes = len(reps)
	}
	return best
}

// newReportPath makes a private directory for the run's report and returns the
// report file's path and a cleanup func.
func newReportPath() (string, func()) {
	dir, err := os.MkdirTemp("", "sdobench-report-")
	if err != nil {
		return "", func() {}
	}
	_ = os.Chmod(dir, 0o777) // an operator in a container may run as another user
	return filepath.Join(dir, "report.json"), func() { _ = os.RemoveAll(dir) }
}

// rootCauseOf returns the resolved root cause and grade mode of a template
// instance; ok is false for any other fault.
func rootCauseOf(f fault.Fault, ns string) (rc template.RootCause, gradeOn string, ok bool) {
	rcr, isInst := f.(rootCauser)
	if !isInst {
		return rc, "", false
	}
	rc, gradeOn, err := rcr.RootCause(ns)
	return rc, gradeOn, err == nil
}

// rootCauser is implemented by template instances (template.Runner, and the
// by-ID wrapper of the CLI): the root cause resolved for a namespace.
type rootCauser interface {
	RootCause(ns string) (template.RootCause, string, error)
}

// gradeReport reads the report at path and grades it against the fault's root
// cause. It returns nil for a fault without a structured root cause.
func gradeReport(f fault.Fault, ns, path string) (d *Diagnosis, gradeOn string) {
	if c, ok := f.(causer); ok {
		causes, err := c.Causes(ns)
		if err != nil {
			return nil, ""
		}
		g := gradeComposite(causes, readDiagnoses(path))
		return &g, compositeGradeOn(causes)
	}
	rc, gradeOn, ok := rootCauseOf(f, ns)
	if !ok {
		return nil, ""
	}
	g := gradeCauses(rc, readDiagnoses(path))
	return &g, gradeOn
}
