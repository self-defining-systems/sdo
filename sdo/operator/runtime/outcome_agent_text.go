package runtime

import (
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/wire"
	"sdo.dev/operator/memory"
)

// outcomeAgentTextSeenIn marks the finding SDO adds to an outcome whose agent
// text it had to repair before the store would accept it.
const outcomeAgentTextSeenIn = "outcome validation"

// storableOutcome returns record, or a repaired copy, that the broker's store
// accepts. The responder's own words (agent_findings, agent_changes) are
// evidence copied from its result, and a store refusal over them must never
// keep an incident open: resubmitting the identical document cannot succeed.
// A refused record has each agent string fit to its declared bound and each
// agent entry that is still invalid on its own dropped; entries that are valid
// are kept (agent_changes with their times feed program credit). The repair is
// recorded in the outcome as one SDO finding. A refusal the agent text does not
// explain is returned as is, for the closure retry.
func storableOutcome(record *contracts.OutcomeRecord) (*contracts.OutcomeRecord, bool, error) {
	refusal := memory.CheckOutcome(record)
	if refusal == nil {
		return record, false, nil
	}
	repaired := proto.Clone(record).(*contracts.OutcomeRecord) //assertcheck:ok proto.Clone of a T returns a T
	cut := 0
	repaired.AgentFindings, cut = validAgentEntries(repaired.AgentFindings, cut)
	repaired.AgentChanges, cut = validAgentEntries(repaired.AgentChanges, cut)
	droppedFindings := len(record.GetAgentFindings()) - len(repaired.GetAgentFindings())
	droppedChanges := len(record.GetAgentChanges()) - len(repaired.GetAgentChanges())
	repair := fmt.Sprintf("%d agent strings truncated to their bounds, %d agent_findings and %d agent_changes dropped as invalid", cut, droppedFindings, droppedChanges)
	repaired.AgentFindings = append(repaired.AgentFindings, outcomeAgentTextNote(repair, refusal))
	if memory.CheckOutcome(repaired) == nil {
		return repaired, true, nil
	}
	return nil, false, refusal
}

// validAgentEntries fits each entry's strings to their bounds and keeps the
// entries that then validate on their own, adding the strings it cut to cut.
func validAgentEntries[T proto.Message](entries []T, cut int) ([]T, int) {
	kept := entries[:0]
	for _, entry := range entries {
		cut += len(wire.FitStrings(entry))
		if wire.Validate(entry) == nil {
			kept = append(kept, entry)
		}
	}
	return kept, cut
}

func outcomeAgentTextNote(repair string, refusal error) *contracts.IncidentFinding {
	note := &contracts.IncidentFinding{
		Kind:      "observation",
		Statement: "Outcome normalized by SDO: " + repair + "; the store refused the agent text: " + strings.Join(strings.Fields(refusal.Error()), " "),
		SeenIn:    outcomeAgentTextSeenIn,
	}
	wire.FitStrings(note)
	return note
}
