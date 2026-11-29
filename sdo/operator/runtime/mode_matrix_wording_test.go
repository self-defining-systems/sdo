package runtime

import (
	"context"
	"strings"
	"testing"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/contracts/wire"
)

// Every configuration tells the responder how its incident opened and when to return, in typed terms the
// composition chose: the encoded task's opening and return policy match the entry's incident source and findings
// setting for each incident shape the source opens, and the paged tools say the same return the task does.
func TestModeMatrixTellsTheAgentHowItOpenedAndWhenToReturn(t *testing.T) {
	for _, mode := range modeMatrix {
		t.Run(mode.name, func(t *testing.T) {
			policy := settings.Default()
			policy.Agent.Model = "synthetic"
			mode.edit(&policy)
			if err := policy.Validate(); err != nil {
				t.Fatalf("the matrix entry is not a valid settings file: %v", err)
			}
			composition := Compose(policy)
			// Expectations come from the settings file, never from the composition under test.
			paged := policy.Mode == settings.ModeExternal
			alerts := openingAlerts
			if policy.Response.Findings == settings.FindingsHidden {
				alerts = openingWithheld
			}
			want := map[incidentShape]agentTerms{
				shapeAlerts:     {Opening: alerts, Return: returnGiveUpTo},
				shapePageOpened: {Opening: openingPage, Return: returnWhenFixed},
				shapePageJoined: {Opening: alerts, Return: returnWhenFixed},
			}
			if paged {
				want = map[incidentShape]agentTerms{shapeExternal: {Opening: openingExternal, Return: returnWhenFixed}}
			}
			for shape, terms := range want {
				typed, _ := encodeMarkedTask(t, composition.View, shapedIncident(t, shape), nil)
				if got := (agentTerms{Opening: typed.GetOpening(), Return: typed.GetResponderReturn()}); got != terms {
					t.Fatalf("%s: the task says opening %v and return %v, want %v and %v", shape, got.Opening, got.Return, terms.Opening, terms.Return)
				}
				if err := wire.Validate(typed); err != nil {
					t.Fatalf("%s: the task is not a valid incident request: %v", shape, err)
				}
			}
			if !paged {
				return
			}
			loop := &ResponderLoop{View: composition.View, Incidents: composition.Incidents, Request: shapedIncident(t, shapeExternal)}
			for _, command := range []string{"check", "verify"} {
				response := loop.AgentHandle(context.Background(), ToolRequest{Command: command})
				if !strings.Contains(response.Summary, "once you verify the reported problem is fixed") || strings.Contains(response.Summary, "return only to give up") {
					t.Fatalf("paged %s says %q, not the task's return", command, response.Summary)
				}
			}
			if composition.Incidents.agentTerms(noPage, contracts.IncidentOpening_INCIDENT_OPENING_ALERTS).Return != returnWhenFixed {
				t.Fatal("the paged source's return must wait for the fix")
			}
		})
	}
}
