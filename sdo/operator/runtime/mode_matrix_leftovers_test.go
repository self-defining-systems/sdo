package runtime

import (
	"context"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/sdk"
)

// matrixRequestShapes are the two shapes an incident request takes: a page's text in ExternalMessage, or none. The
// shape is data (the page the agent reads); which tools have detector authority is the incident source's decision.
var matrixRequestShapes = []struct {
	name, page string
}{
	{"without page text", ""},
	{"with page text", "users see failures"},
}

// Every configuration's responder loop, built by the composition's loop constructor (the production factory's), answers
// check, verify, detect and status as its incident source decides, whatever the request carries: a request shape is
// never a mode.
func TestModeMatrixResponderLoopsFollowTheirSourceNotTheRequest(t *testing.T) {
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
			candidateView := !paged || policy.Response.ExternalClues
			for _, shape := range matrixRequestShapes {
				t.Run(shape.name, func(t *testing.T) {
					request := externalGoldenRequest(t)
					request.ExternalMessage, request.Findings, request.DetectorHistory = shape.page, nil, nil
					probe := &switchedProbe{id: "traffic-health", scenario: "browse"}
					probe.failing.Store(true)
					loop, err := composition.ResponderLoop(request, nil, staticProvider{}, []sdk.Detector{probe}, PlanExecutor{}, 2, ResponderLoopOptions{})
					if err != nil {
						t.Fatal(err)
					}
					if got := len(loop.Detectors) == 1; got != candidateView {
						t.Fatalf("the loop evaluates detectors %v, want %v", got, candidateView)
					}
					for _, command := range []string{"check", "verify", "detect", "status"} {
						response := loop.Handle(context.Background(), ToolRequest{Command: command})
						awaiting := response.VerificationStatus == VerificationAwaitingResponderCompletion
						if paged {
							// A paged incident has no detector authority: no tool claims health, states or verification.
							if response.Healthy || len(response.DetectorStates) != 0 || response.IncidentVerified != nil || !awaiting {
								t.Fatalf("%s grants detector authority to a paged incident: %+v", command, response)
							}
							if command == "detect" && candidateView != (len(response.Findings) == 1) {
								t.Fatalf("detect on a paged incident shows the candidate view %v, want %v: %+v", len(response.Findings) == 1, candidateView, response)
							}
							continue
						}
						if awaiting {
							t.Fatalf("%s on a detected incident waits for the responder's return: %+v", command, response)
						}
						if command == "detect" && len(response.DetectorStates) == 0 {
							t.Fatalf("%s on a detected incident evaluated no detector: %+v", command, response)
						}
					}
				})
			}
		})
	}
}

// Every configuration's dispatch preparation diagnoses at dispatch only when its source's findings belong to the
// incident, and its agent task carries the detector source only for detected incidents; neither reads the request's
// shape.
func TestModeMatrixDispatchFollowsTheSourceNotTheRequest(t *testing.T) {
	for _, mode := range modeMatrix {
		t.Run(mode.name, func(t *testing.T) {
			policy := settings.Default()
			policy.Agent.Model = "synthetic"
			mode.edit(&policy)
			composition := Compose(policy)
			paged := policy.Mode == settings.ModeExternal
			for _, shape := range matrixRequestShapes {
				t.Run(shape.name, func(t *testing.T) {
					request := markedIncident(t)
					request.ExternalMessage, request.PlaybookCoverage, request.PriorStages = shape.page, nil, nil
					loop, err := composition.ResponderLoop(request, catalogTestRegistry(t, matrixLearnedPlaybook), staticProvider{}, nil, PlanExecutor{}, 2, ResponderLoopOptions{})
					if err != nil {
						t.Fatal(err)
					}
					prepared := loop.prepareDispatch(context.Background(), request, nil, goCodePathCoverage{})
					if diagnosed := prepared.PlaybookCoverage != nil; diagnosed == paged {
						t.Fatalf("diagnosis at dispatch ran %v for paged %v", diagnosed, paged)
					}
				})
			}
			for _, components := range []settings.Components{composition.Selected, hiddenVariant(composition.Selected)} {
				task := new(contracts.AgentTask)
				if err := protojson.Unmarshal([]byte(matrixPreparedTask(t, composeComponents(components))), task); err != nil {
					t.Fatal(err)
				}
				typed := new(contracts.IncidentRequest)
				if err := task.GetRequest().UnmarshalTo(typed); err != nil {
					t.Fatal(err)
				}
				if carried := len(typed.GetMemorySnapshot().GetDetectors()) != 0; carried == paged {
					t.Fatalf("findings visible %v: the task carries the detector source %v for paged %v", components.FindingsVisible, carried, paged)
				}
			}
		})
	}
}

// hiddenVariant is the selection with findings hidden: whether a task carries the detector source is the incident
// source's choice, independent of the findings provider.
func hiddenVariant(components settings.Components) settings.Components {
	components.FindingsVisible = false
	return components
}
