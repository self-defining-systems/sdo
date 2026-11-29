package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/sdk/program"
)

// An external incident without external clues has no detector at all (mode
// external): SDO computes no finding, so it can neither match nor rank a
// learned playbook. The responder still uses them by hand: `sdo menu` lists
// every learned playbook with its own title, by name and unranked; `sdo
// diagnose NAME` and `sdo mitigate NAME --bind` run its own Diagnose and
// Mitigate; `sdo verify` re-runs the Diagnose of each playbook it applied.

// PlaybookListing is one learned playbook as the no-detector listing shows it.
type PlaybookListing struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Usage string `json:"usage"`
}

// maxPlaybookReadme bounds the README read for a title.
const maxPlaybookReadme = 64 << 10

// noDetectorIncident reports an incident SDO's detectors play no part in.
func (l *ResponderLoop) noDetectorIncident() bool {
	return l.Request.ExternalMessage != "" && !l.ExternalClues
}

// learnedPlaybookListing is every learned playbook in the loop's registry,
// sorted by ID, titled from its README in the responder's checkout. The
// built-in source restore is not a learned playbook.
func (l *ResponderLoop) learnedPlaybookListing() []PlaybookListing {
	if l.Programs == nil {
		return nil
	}
	var out []PlaybookListing
	for _, spec := range l.Programs.List() {
		if spec.ID == SourceRestoreID {
			continue
		}
		out = append(out, PlaybookListing{ID: spec.ID, Title: l.playbookTitle(spec.ID), Usage: diagnoseUsage(spec)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (l *ResponderLoop) playbookTitle(id string) string {
	root := l.WorkingProgramRoot
	if root == "" {
		root = l.titleRoot // an isolated read copy (responder_reads.go) keeps only this
	}
	if root == "" {
		return id
	}
	file, err := os.Open(filepath.Join(root, filepath.FromSlash(layout.PlaybooksDir), id, layout.PlaybookFileName))
	if err != nil {
		return id
	}
	defer file.Close()
	readme := make([]byte, maxPlaybookReadme)
	n, _ := file.Read(readme)
	return layout.PlaybookTitle(readme[:n], id)
}

// diagnoseUsage is the diagnose command a playbook takes, one --bind per parameter.
func diagnoseUsage(spec program.ProgramSpec) string {
	parts := []string{"sdo diagnose " + spec.ID}
	for _, p := range spec.Params {
		part := p.Name + "=VALUE"
		if p.ValueKind == "" {
			part = p.Name + "=" + string(p.Kind) + "/NAMESPACE/NAME"
		}
		if !p.Required || p.Default != nil {
			part = "[" + part + "]"
		}
		parts = append(parts, "--bind "+part)
	}
	return strings.Join(parts, " ")
}

// appliedPlaybookDiagnoses re-runs, on a fresh live read, the Diagnose of
// every playbook this responder applied, once per binding, in apply order.
// Callers hold the loop's locks.
func (l *ResponderLoop) appliedPlaybookDiagnoses(ctx context.Context) ([]ProgramRun, error) {
	if l.Programs == nil {
		return nil, nil
	}
	var applied []recoveryBinding
	seen := map[string]bool{}
	for _, application := range l.applicationEvidenceLocked() {
		for _, binding := range l.applicationBindings[application.ID] {
			key := stageAttemptKey(binding.ProgramID, binding.Bindings)
			if !seen[key] {
				seen[key] = true
				applied = append(applied, binding)
			}
		}
	}
	if len(applied) == 0 {
		return nil, nil
	}
	view, err := l.snapshotView(ctx)
	if err != nil {
		return nil, err
	}
	var runs []ProgramRun
	for _, binding := range applied {
		diagnoser, ok := l.Programs.Diagnoser(binding.ProgramID)
		if !ok {
			continue
		}
		started := l.clock()
		verdict := program.RunDiagnose(ctx, diagnoser, view, binding.Bindings, l.deadline())
		run := ProgramRun{ProgramRevision: l.programRevision(binding.ProgramID), ProgramID: binding.ProgramID, Bindings: binding.Bindings, Verdict: verdict, Duration: l.clock().Sub(started)}
		runs = append(runs, run)
		l.runs = append(l.runs, run)
	}
	return runs, nil
}

// appliedDiagnosesSummary says what the re-run diagnoses found.
func appliedDiagnosesSummary(runs []ProgramRun) string {
	if len(runs) == 0 {
		return ""
	}
	parts := make([]string, 0, len(runs))
	for _, run := range runs {
		parts = append(parts, fmt.Sprintf("%s %s", run.ProgramID, run.Verdict.Result))
	}
	return " Applied playbooks re-diagnosed on live state: " + strings.Join(parts, ", ") + "."
}
