package runtime

import (
	"slices"
	"testing"

	"sdo.dev/operator/sdk"
)

// A plan's target that is no longer active (it cleared, or the loop's view never
// held it: an unrelated finding a learned playbook's coverage named) must not
// refuse the whole plan. The plan keeps the live targets; with none live, it is
// verified on the whole sample.
func TestPlanTargetsKeepOnlyLiveFindings(t *testing.T) {
	live := sdk.Finding{DetectorID: "d", RuleID: "r", Status: sdk.FindingActive, PrimaryResource: sdk.ObjectRef{Kind: "Deployment", Name: "a"}}
	cleared := sdk.Finding{DetectorID: "d", RuleID: "r", Status: sdk.FindingResolved, PrimaryResource: sdk.ObjectRef{Kind: "Deployment", Name: "b"}}
	loop := &ResponderLoop{Request: IncidentRequest{Findings: []sdk.Finding{live, cleared}}}
	got := loop.liveFindingTargets([]string{FindingFingerprint(live), FindingFingerprint(cleared), "unrelated/validator"})
	if !slices.Equal(got, []string{FindingFingerprint(live)}) {
		t.Fatalf("live targets %v, want only the active finding", got)
	}
	if got := loop.liveFindingTargets([]string{"gone"}); got != nil {
		t.Fatalf("no live target must mean the whole sample (nil), got %v", got)
	}
}
