package wire

import (
	"strings"
	"testing"
	"unicode/utf8"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
)

// A fitted string meets both declared bounds, keeps whole characters and says
// it was cut; a string within its bound is untouched.
func TestFitStringMeetsTheDeclaredBoundAtACharacterBoundary(t *testing.T) {
	reasoning := (&contracts.IncidentFinding{}).ProtoReflect().Descriptor().Fields().ByName("reasoning")
	if maxRunes, _ := StringBound(reasoning); maxRunes != 300 {
		t.Fatalf("IncidentFinding.reasoning bound = %d, want the proto's 300", maxRunes)
	}
	within := strings.Repeat("a", 300)
	if got, cut := FitString(reasoning, within); cut || got != within {
		t.Fatalf("a value within its bound was changed")
	}
	got, cut := FitString(reasoning, strings.Repeat("é", 301))
	if !cut || utf8.RuneCountInString(got) != 300 || !utf8.ValidString(got) || !strings.HasSuffix(got, TruncationMark) {
		t.Fatalf("fitted value = %q (cut %v), want 300 valid characters ending in the mark", got, cut)
	}
	for _, tc := range []struct{ runes, bytes uint64 }{{2, 0}, {0, 5}, {10, 7}} {
		got, _ := fitString("ééééééééééééé", tc.runes, tc.bytes)
		if (tc.runes != 0 && uint64(utf8.RuneCountInString(got)) > tc.runes) || (tc.bytes != 0 && uint64(len(got)) > tc.bytes) || !utf8.ValidString(got) {
			t.Fatalf("fitString(%d runes, %d bytes) = %q", tc.runes, tc.bytes, got)
		}
	}
}

// FitStrings reaches strings in nested messages and lists and names each one it cut.
func TestFitStringsFitsNestedStringsAndNamesThem(t *testing.T) {
	record := &contracts.OutcomeRecord{AgentFindings: []*contracts.IncidentFinding{
		{Statement: "short", Reasoning: strings.Repeat("r", 400)},
	}, AgentChanges: []*contracts.AgentChange{{Target: strings.Repeat("t", 201)}}}
	cut := FitStrings(record)
	if strings.Join(cut, ",") != "agent_findings[0].reasoning,agent_changes[0].target" && strings.Join(cut, ",") != "agent_changes[0].target,agent_findings[0].reasoning" {
		t.Fatalf("cut = %v", cut)
	}
	if len(record.GetAgentFindings()[0].GetReasoning()) != 300 || len(record.GetAgentChanges()[0].GetTarget()) != 200 || record.GetAgentFindings()[0].GetStatement() != "short" {
		t.Fatalf("fitted record = %v", record)
	}
}
