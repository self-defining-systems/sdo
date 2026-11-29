package runtime

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/contracts/wire"
)

const (
	openingAlerts   = contracts.IncidentOpening_INCIDENT_OPENING_ALERTS
	openingWithheld = contracts.IncidentOpening_INCIDENT_OPENING_ALERTS_WITHHELD
	openingPage     = contracts.IncidentOpening_INCIDENT_OPENING_PAGE
	openingExternal = contracts.IncidentOpening_INCIDENT_OPENING_EXTERNAL
	returnGiveUpTo  = contracts.ResponderReturn_RESPONDER_RETURN_GIVE_UP
	returnWhenFixed = contracts.ResponderReturn_RESPONDER_RETURN_WHEN_FIXED
)

// incidentShape is one way an incident enters, as the request the controller builds records it.
type incidentShape string

const (
	shapeAlerts     incidentShape = "alerts"
	shapePageOpened incidentShape = "page opened"
	shapePageJoined incidentShape = "page joined"
	shapeExternal   incidentShape = "external alert"
)

// shapedIncident is a valid controller request of the shape.
func shapedIncident(t *testing.T, shape incidentShape) IncidentRequest {
	t.Helper()
	request := markedIncident(t)
	switch shape {
	case shapePageOpened:
		request.Page, request.OpeningKeys = "synthetic report: checkout fails", nil
	case shapePageJoined:
		request.Page = "synthetic report: checkout fails"
	case shapeExternal:
		request.ExternalMessage = "synthetic external alert: checkout fails"
		request.Findings, request.DetectorHistory, request.DriftEvents, request.StateChanges = nil, nil, nil, nil
	}
	return request
}

// Every incident source and findings setting gives the encoded task one typed opening and one return policy: an
// external page closes on the responder's return; SDO decides recovery for a detected incident unless it carries a
// page; hidden findings say SDO withholds its alerts instead of standing a notice in for the page.
func TestAgentTermsFollowTheIncidentSourceAndFindings(t *testing.T) {
	for _, tc := range []struct {
		mode     settings.Mode
		findings string
		shape    incidentShape
		opening  contracts.IncidentOpening
		ret      contracts.ResponderReturn
	}{
		{settings.ModeOperate, settings.FindingsShown, shapeAlerts, openingAlerts, returnGiveUpTo},
		{settings.ModeOperate, settings.FindingsHidden, shapeAlerts, openingWithheld, returnGiveUpTo},
		{settings.ModeOperate, settings.FindingsShown, shapePageOpened, openingPage, returnWhenFixed},
		{settings.ModeOperate, settings.FindingsHidden, shapePageOpened, openingPage, returnWhenFixed},
		{settings.ModeOperate, settings.FindingsShown, shapePageJoined, openingAlerts, returnWhenFixed},
		{settings.ModeOperate, settings.FindingsHidden, shapePageJoined, openingWithheld, returnWhenFixed},
		{settings.ModeExternal, settings.FindingsShown, shapeExternal, openingExternal, returnWhenFixed},
	} {
		t.Run(string(tc.mode)+"/"+tc.findings+"/"+string(tc.shape), func(t *testing.T) {
			composition := findingsComposition(t, tc.findings, tc.mode)
			typed, _ := encodeMarkedTask(t, composition.View, shapedIncident(t, tc.shape), nil)
			if typed.GetOpening() != tc.opening || typed.GetResponderReturn() != tc.ret {
				t.Fatalf("task terms (%v, %v), want (%v, %v)", typed.GetOpening(), typed.GetResponderReturn(), tc.opening, tc.ret)
			}
			if tc.opening != openingPage && tc.shape != shapePageJoined && typed.GetPage() != "" {
				t.Fatalf("the task stands a page in for the opening: %q", typed.GetPage())
			}
			if err := wire.Validate(typed); err != nil {
				t.Fatalf("the task is not a valid incident request: %v", err)
			}
			// The loop renders tool text from the same terms the task carries.
			loop := &ResponderLoop{View: composition.View, Incidents: composition.Incidents}
			if got := loop.agentTerms(shapedIncident(t, tc.shape)); got.Opening != tc.opening || got.Return != tc.ret || got.Signal != typed.GetDetectSignal() {
				t.Fatalf("the loop's terms %+v differ from the task's", got)
			}
		})
	}
}

// A task written before the terms existed still decodes and validates: the worker infers them.
func TestTaskWithoutTermsStaysValid(t *testing.T) {
	typed, err := incidentRequestToProto(shapedIncident(t, shapeAlerts))
	if err != nil {
		t.Fatal(err)
	}
	if typed.GetOpening() != 0 || typed.GetResponderReturn() != 0 {
		t.Fatal("the controller's own projection carries no terms; only the responder view adds them")
	}
	if err := wire.Validate(typed); err != nil {
		t.Fatalf("a task without terms no longer validates: %v", err)
	}
}

// The contract refuses terms that contradict the request (incident.opening).
func TestContractRefusesContradictoryTerms(t *testing.T) {
	for name, edit := range map[string]func(*contracts.IncidentRequest){
		"opening without return": func(r *contracts.IncidentRequest) { r.Opening = openingAlerts },
		"return without opening": func(r *contracts.IncidentRequest) { r.ResponderReturn = returnGiveUpTo },
		"external opening without an external alert": func(r *contracts.IncidentRequest) {
			r.Opening, r.ResponderReturn = openingExternal, returnWhenFixed
		},
		"page opening without a page": func(r *contracts.IncidentRequest) {
			r.Opening, r.ResponderReturn = openingPage, returnWhenFixed
		},
		"alerts told to return when fixed": func(r *contracts.IncidentRequest) {
			r.Opening, r.ResponderReturn = openingAlerts, returnWhenFixed
		},
		"a page told to return only to give up": func(r *contracts.IncidentRequest) {
			r.Page, r.Opening, r.ResponderReturn = "synthetic report", openingAlerts, returnGiveUpTo
		},
		"terms without a detect signal": func(r *contracts.IncidentRequest) {
			r.Opening, r.ResponderReturn = openingAlerts, returnGiveUpTo
		},
		"a detected incident without a detector signal": func(r *contracts.IncidentRequest) {
			r.Opening, r.ResponderReturn, r.DetectSignal = openingAlerts, returnGiveUpTo, contracts.DetectSignal_DETECT_SIGNAL_NONE
		},
		"withheld findings without terms": func(r *contracts.IncidentRequest) {
			r.Findings, r.DetectorHistory = nil, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			typed, err := incidentRequestToProto(shapedIncident(t, shapeAlerts))
			if err != nil {
				t.Fatal(err)
			}
			edit(typed)
			if err := wire.Validate(typed); err == nil {
				t.Fatal("the contract accepted contradictory terms")
			}
		})
	}
}

// The tools a paged incident owns say the paged return; a detected incident's tools never tell the agent to return
// on a fix it cannot verify, and a page in a detected incident says the return waits for the fix.
func TestToolTextsRenderTheTermsReturn(t *testing.T) {
	paged := findingsComposition(t, settings.FindingsShown, settings.ModeExternal)
	loop := &ResponderLoop{View: paged.View, Incidents: paged.Incidents, Request: shapedIncident(t, shapeExternal)}
	for _, command := range []string{"check", "verify", "detect"} {
		response, ok := paged.Incidents.responderTool(context.Background(), loop, command, ToolResponse{Command: command})
		if !ok {
			t.Fatalf("%s is the paged source's tool", command)
		}
		if !strings.Contains(response.Summary, returnWhenFixedPaged) || strings.Contains(response.Summary, "return only to give up") {
			t.Fatalf("%s summary %q must carry the paged return", command, response.Summary)
		}
	}
	if summary := paged.Incidents.verify(context.Background(), nil, "", nil).Summary; !strings.Contains(summary, returnWhenFixedPaged) {
		t.Fatalf("the paged verify %q must carry the paged return", summary)
	}
	detected := DefaultComposition()
	for shape, want := range map[incidentShape]string{shapeAlerts: "SDO ends your work once recovery holds", shapePageJoined: "once you verify the reported problem is fixed"} {
		loop := &ResponderLoop{View: detected.View, Incidents: detected.Incidents, Request: shapedIncident(t, shape)}
		if got := loop.agentTerms(loop.Request).verifiedHealthy(); got != "" && !strings.Contains(got, want) {
			t.Fatalf("%s: a healthy verification says %q, want %q", shape, got, want)
		}
	}
	world := &detectWorld{sendOK: true}
	detect, _ := detectWorldLoop(world)
	detect.Request.Page, detect.Request.OpeningKeys = "users report failed orders", nil
	response := detect.Handle(context.Background(), ToolRequest{Command: "detect"})
	if response.Error != "" {
		t.Fatal(response.Error)
	}
	if !strings.Contains(response.Text, returnWhenFixedPage) || strings.Contains(response.Text, "return only to give up") {
		t.Fatalf("a page's detect summary must say the return waits for the fix:\n%s", response.Text)
	}
}

// hardCodedReturn matches a sentence telling the agent when to return. Every such sentence is a term's
// (responder_return.go), so each configuration gets exactly one consistent instruction.
var hardCodedReturn = regexp.MustCompile(`(?i)\breturn (when|only|unless|immediately|your (completed )?result|the structured)|declare completion|before returning|\bthen return\b|\band return\b|ends your work|return when (it is|it's) fixed`)

func TestNoHardCodedReturnInstructionOutsideTheTerms(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "responder_return.go" {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parser.ParseFile(fset, file, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			if err == nil && hardCodedReturn.MatchString(text) {
				t.Errorf("%s: %q tells the agent when to return; render it from agentTerms (responder_return.go)", fset.Position(literal.Pos()), text)
			}
			return true
		})
	}
}
