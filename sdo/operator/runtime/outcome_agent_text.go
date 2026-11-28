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
// advisory evidence copied from its result: they never decide classification,
// and a store refusal over them must never keep an incident open, because
// resubmitting the identical document cannot succeed. A refused record first
// has its strings fit to their declared bounds; if the store still refuses it,
// the agent text is dropped. Either repair is recorded in the outcome as one
// SDO finding. A refusal the agent text does not explain is returned as is.
func storableOutcome(record *contracts.OutcomeRecord) (*contracts.OutcomeRecord, bool, error) {
	refusal := memory.CheckOutcome(record)
	if refusal == nil {
		return record, false, nil
	}
	fitted := proto.Clone(record).(*contracts.OutcomeRecord) //assertcheck:ok proto.Clone of a T returns a T
	var cut []string
	for _, finding := range fitted.AgentFindings {
		cut = append(cut, wire.FitStrings(finding)...)
	}
	for _, change := range fitted.AgentChanges {
		cut = append(cut, wire.FitStrings(change)...)
	}
	if len(cut) > 0 {
		withNote := proto.Clone(fitted).(*contracts.OutcomeRecord) //assertcheck:ok proto.Clone of a T returns a T
		withNote.AgentFindings = append(withNote.AgentFindings, outcomeAgentTextNote(fmt.Sprintf("%d agent strings truncated to their bounds", len(cut)), refusal))
		if memory.CheckOutcome(withNote) == nil {
			return withNote, true, nil
		}
	}
	dropped := proto.Clone(record).(*contracts.OutcomeRecord) //assertcheck:ok proto.Clone of a T returns a T
	dropped.AgentFindings = []*contracts.IncidentFinding{outcomeAgentTextNote(fmt.Sprintf("agent_findings (%d) and agent_changes (%d) dropped", len(record.GetAgentFindings()), len(record.GetAgentChanges())), refusal)}
	dropped.AgentChanges = nil
	if memory.CheckOutcome(dropped) == nil {
		return dropped, true, nil
	}
	return nil, false, refusal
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
