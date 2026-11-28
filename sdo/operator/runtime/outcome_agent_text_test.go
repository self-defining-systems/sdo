package runtime

import (
	"strings"
	"testing"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/memory"
)

// Over-long agent text is cut to its bound and noted, keeping the rest of what
// the agent wrote; a storable outcome is returned untouched; a refusal that is
// not about agent text is returned for the closure retry.
func TestStorableOutcomeRepairsOnlyAgentText(t *testing.T) {
	valid := &contracts.OutcomeRecord{SchemaVersion: 1, IncidentId: "synthetic", Classification: "failed",
		AgentFindings: []*contracts.IncidentFinding{{Kind: "observation", Statement: "kept", SeenIn: "logs"}}}
	if got, repaired, err := storableOutcome(valid); err != nil || repaired || got != valid {
		t.Fatalf("storable outcome changed: repaired=%v err=%v", repaired, err)
	}

	long := &contracts.OutcomeRecord{SchemaVersion: 1, IncidentId: "synthetic", Classification: "failed",
		AgentFindings: []*contracts.IncidentFinding{{Kind: "observation", Statement: "kept", SeenIn: "logs", Reasoning: strings.Repeat("r", 450)}}}
	got, repaired, err := storableOutcome(long)
	if err != nil || !repaired {
		t.Fatalf("over-long agent text was not repaired: %v", err)
	}
	if err := memory.CheckOutcome(got); err != nil {
		t.Fatalf("repaired outcome still refused: %v", err)
	}
	findings := got.GetAgentFindings()
	if len(findings) != 2 || findings[0].GetStatement() != "kept" || len(findings[0].GetReasoning()) != 300 || findings[1].GetSeenIn() != outcomeAgentTextSeenIn {
		t.Fatalf("repaired findings = %v, want the agent's finding cut to 300 and SDO's note", findings)
	}
	if len(long.GetAgentFindings()[0].GetReasoning()) != 450 {
		t.Fatal("the caller's record was modified")
	}

	other := &contracts.OutcomeRecord{SchemaVersion: 1, IncidentId: "synthetic", Classification: "not-a-class"}
	if _, _, err := storableOutcome(other); err == nil {
		t.Fatal("a refusal agent text does not explain was hidden")
	}
}
