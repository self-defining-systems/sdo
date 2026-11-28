package runtime

import (
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
)

// SDO's note about repaired agent text is not an earlier attempt's finding: an
// outcome holding only that note offers no earlier attempt.
func TestSDOsAgentTextNoteIsNotAnEarlierAttemptFinding(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	outcome := &contracts.OutcomeRecord{IncidentId: "synthetic", Classification: "failed",
		Timestamps:           &contracts.OutcomeTimestamps{CompletedAt: timestamppb.New(now)},
		RecoveryVerification: &contracts.RecoveryVerification{OpeningKeys: []string{"key"}},
		AgentFindings:        []*contracts.IncidentFinding{{Kind: "observation", Statement: "Outcome normalized by SDO", SeenIn: outcomeAgentTextSeenIn}},
	}
	if attempts := earlierAttempts([]*contracts.OutcomeRecord{outcome}, []string{"key"}, now, 0, 0); len(attempts) != 0 {
		t.Fatalf("attempts = %v, want none", attempts)
	}
	outcome.AgentFindings = append(outcome.AgentFindings, &contracts.IncidentFinding{Kind: "observation", Statement: "the agent's", SeenIn: "logs"})
	attempts := earlierAttempts([]*contracts.OutcomeRecord{outcome}, []string{"key"}, now, 0, 0)
	if len(attempts) != 1 || len(attempts[0].GetFindings()) != 1 || attempts[0].GetFindings()[0].GetStatement() != "the agent's" {
		t.Fatalf("attempts = %v, want the agent's finding alone", attempts)
	}
}
