package runtime

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/contracts/wire"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/worker_registry"
	"sdo.dev/operator/worker_registry/registrytest"
)

// hiddenFindingMarker is a synthetic token placed in every finding-bearing field; it must never reach the agent.
const hiddenFindingMarker = "synthetic-hidden-finding-marker"

func findingsComposition(t *testing.T, findings string, mode settings.Mode) Composition {
	t.Helper()
	policy := settings.Default()
	policy.Response.Findings = findings
	if mode != "" {
		policy.Mode = mode
	}
	return Compose(policy)
}

func hiddenView(t *testing.T) ResponderView {
	return findingsComposition(t, settings.FindingsHidden, "").View
}

func markerFinding() sdk.Finding {
	return sdk.Finding{DetectorID: "traffic-" + hiddenFindingMarker, RuleID: "scenario-slo." + hiddenFindingMarker, Status: sdk.FindingActive,
		Severity: sdk.SeverityCritical, Summary: hiddenFindingMarker, Evidence: hiddenFindingMarker,
		PrimaryResource: sdk.ObjectRef{Kind: "Deployment", Namespace: "app", Name: "api"}, Fingerprint: hiddenFindingMarker}
}

// markedIncident is a valid detected incident whose every finding-bearing field carries the marker.
func markedIncident(t *testing.T) IncidentRequest {
	t.Helper()
	opened := newPreparationHarness(t, func(int) error { return nil })
	opened.controller.mu.Lock()
	request := *cloneIncidentRequest(opened.controller.currentIncidentRequest)
	opened.controller.mu.Unlock()
	request.RepositoryBaseCommit = strings.Repeat("a", 40)
	request.Findings = append(request.Findings, markerFinding())
	request.DetectorHistory = append(request.DetectorHistory, DetectorEvaluation{DetectorID: hiddenFindingMarker, EvaluatedAt: request.DetectedAt, Status: DetectorEvaluationFiring, Fingerprints: []string{hiddenFindingMarker}})
	request.DriftEvents = []sdk.DriftEvent{{Source: hiddenFindingMarker, Classification: sdk.DriftFault, ObservedAt: request.DetectedAt, Ref: sdk.ObjectRef{Kind: "Deployment", Namespace: request.Namespace, Name: "api"}}}
	request.PlaybookCoverage = &contracts.PlaybookCoverage{UnexplainedFindingFingerprints: []string{hiddenFindingMarker}}
	request.SurfacedPlaybooks = []SurfacedPlaybook{{PlaybookID: "synthetic-surfaced", ParameterBindings: map[string]sdk.ObjectRef{hiddenFindingMarker: {Kind: "Deployment", Name: "api"}}}}
	request.OpeningKeys = []string{hiddenFindingMarker}
	request.StandingKeys = []string{hiddenFindingMarker}
	request.JoinedKeys = []string{hiddenFindingMarker}
	request.PassingTests = []string{hiddenFindingMarker}
	request.RecentChanges = []string{hiddenFindingMarker}
	request.LatePages = []LatePage{{Key: hiddenFindingMarker, PagedAt: request.DetectedAt}}
	request.PriorStages = []*contracts.StageReport{{Stage: "deterministic", RemainingFindingFingerprints: []string{hiddenFindingMarker}, HandoffKeys: []string{hiddenFindingMarker},
		Mitigations: []*contracts.StageMitigation{{PlaybookId: "synthetic-stage", Result: "skipped", ClearedFindingFingerprints: []string{hiddenFindingMarker}}}}}
	request.PriorSession = renderPriorSession(1, []alertFact{{key: hiddenFindingMarker, name: hiddenFindingMarker, role: "opening"}}, nil)
	return request
}

func markedSnapshot(request IncidentRequest) *contracts.OperationalMemorySnapshot {
	return &contracts.OperationalMemorySnapshot{AcceptedCommit: request.RepositoryBaseCommit,
		Detectors:       []*contracts.MemoryDetector{{Id: "synthetic-detector"}},
		EarlierAttempts: []*contracts.EarlierAttempt{{IncidentId: hiddenFindingMarker, Outcome: "failed"}}}
}

func encodeMarkedTask(t *testing.T, view ResponderView, request IncidentRequest, snapshot *contracts.OperationalMemorySnapshot) (*contracts.IncidentRequest, []byte) {
	t.Helper()
	registry := registrytest.BuiltIn(t)
	agentID, err := registry.AgentFor(&contracts.IncidentRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var snapshots []*contracts.OperationalMemorySnapshot
	if snapshot != nil {
		snapshots = append(snapshots, snapshot)
	}
	task, payload, err := encodeIncidentAgentTask(request, registry, agentID, view, snapshots...)
	if err != nil {
		t.Fatal(err)
	}
	typed := new(contracts.IncidentRequest)
	if err := task.GetRequest().UnmarshalTo(typed); err != nil {
		t.Fatal(err)
	}
	return typed, payload
}

// With response.findings hidden the task says only that SDO's alerts opened an incident whose findings it withholds
// (a typed opening, never a stand-in page): no finding, detector history, drift, coverage, alert keys, candidate
// block or earlier attempt matched on those keys.
func TestHiddenFindingsNeverReachTheAgentTask(t *testing.T) {
	request := markedIncident(t)
	typed, payload := encodeMarkedTask(t, hiddenView(t), request, markedSnapshot(request))
	if strings.Contains(string(payload), hiddenFindingMarker) {
		t.Fatalf("hidden finding reached the agent task: %s", payload)
	}
	if typed.GetOpening() != contracts.IncidentOpening_INCIDENT_OPENING_ALERTS_WITHHELD || typed.GetPage() != "" {
		t.Fatalf("the task must say SDO withholds its alerts, without a stand-in page: opening %v, page %q", typed.GetOpening(), typed.GetPage())
	}
	if typed.GetResponderReturn() != contracts.ResponderReturn_RESPONDER_RETURN_GIVE_UP {
		t.Fatalf("a detected incident's responder returns only to give up, got %v", typed.GetResponderReturn())
	}
	if err := wire.Validate(typed); err != nil {
		t.Fatalf("hidden task is not a valid incident request: %v", err)
	}
	// The controller's request is untouched: detection and closure read it.
	if len(request.Findings) == 0 || len(request.OpeningKeys) == 0 {
		t.Fatal("hiding findings edited the controller's request")
	}
}

// A page from the inbox is the reporter's text, not a detector finding: hidden findings keep it.
func TestHiddenFindingsKeepAnInboxPage(t *testing.T) {
	request := markedIncident(t)
	request.Page = "synthetic report: checkout fails"
	typed, _ := encodeMarkedTask(t, hiddenView(t), request, nil)
	if typed.GetPage() != request.Page {
		t.Fatalf("page = %q, want the inbox page", typed.GetPage())
	}
}

// Shown findings are today's task byte for byte, and only a paged incident's task withholds the detector source.
func TestShownFindingsTaskIsUnchanged(t *testing.T) {
	request := markedIncident(t)
	snapshot := markedSnapshot(request)
	shown, shownPayload := encodeMarkedTask(t, DefaultComposition().View, request, snapshot)
	_, zeroPayload := encodeMarkedTask(t, ResponderView{}, request, snapshot)
	if string(shownPayload) != string(zeroPayload) {
		t.Fatal("the zero view must be the default composition's view")
	}
	want, err := incidentRequestToProto(request)
	if err != nil {
		t.Fatal(err)
	}
	want.MemorySnapshot = snapshot
	// The terms are the only addition: SDO's alerts opened it, SDO decides recovery, and its detectors run.
	want.Opening, want.ResponderReturn = contracts.IncidentOpening_INCIDENT_OPENING_ALERTS, contracts.ResponderReturn_RESPONDER_RETURN_GIVE_UP
	want.DetectSignal = contracts.DetectSignal_DETECT_SIGNAL_LIVE
	if !proto.Equal(shown, want) {
		t.Fatalf("shown findings changed the task:\n got %v\nwant %v", shown, want)
	}
	if len(snapshot.GetDetectors()) == 0 {
		t.Fatal("the caller's snapshot was edited")
	}
}

func TestPagedIncidentTaskWithholdsDetectorSource(t *testing.T) {
	paged := findingsComposition(t, settings.FindingsShown, settings.ModeExternal).View
	external := markedIncident(t)
	external.ExternalMessage = "synthetic external alert"
	external.Findings, external.DetectorHistory, external.DriftEvents, external.StateChanges = nil, nil, nil, nil
	snapshot := markedSnapshot(external)
	typed, _ := encodeMarkedTask(t, paged, external, snapshot)
	if len(typed.GetMemorySnapshot().GetDetectors()) != 0 {
		t.Fatal("a paged incident's task carries detector source")
	}
	if len(snapshot.GetDetectors()) == 0 {
		t.Fatal("withholding detector source edited the caller's snapshot")
	}
	typed, _ = encodeMarkedTask(t, DefaultComposition().View, markedIncident(t), snapshot)
	if len(typed.GetMemorySnapshot().GetDetectors()) == 0 {
		t.Fatal("a detected incident's task lost its detector source")
	}
}

// hiddenToolCommands is every sdo command an agent can send. Each answer passes through the view at the session
// tool server, so none may carry a finding.
var hiddenToolCommands = []ToolRequest{
	{Command: "status"}, {Command: "detect"}, {Command: "diagnose"}, {Command: "diagnose", ProgramID: "aware-restart", Parameters: map[string]string{"deployment": apiBinding}},
	{Command: "menu"}, {Command: "verify"}, {Command: "changes"}, {Command: "timeline"}, {Command: "map"}, {Command: "investigations"},
	{Command: "report"}, {Command: "session-open"}, {Command: "mitigate", Targets: []MitigateTarget{{Name: "aware-restart", Parameters: map[string]BindValues{"deployment": {apiBinding}}}}}, {Command: "rollback"},
	{Command: "metrics"}, {Command: "logs"}, {Command: "source"}, {Command: "check"}, {Command: "plan"}, {Command: "apply"},
}

func TestHiddenFindingsNeverReachTheAgentThroughAnyTool(t *testing.T) {
	for _, request := range hiddenToolCommands {
		t.Run(request.Command+request.ProgramID, func(t *testing.T) {
			_, loop := targetLoop(t)
			loop.View = hiddenView(t)
			loop.Request.Findings = append(loop.Request.Findings, markerFinding())
			loop.Request.DriftEvents = []sdk.DriftEvent{{Source: hiddenFindingMarker}}
			markers := []string{hiddenFindingMarker}
			for _, finding := range loop.Request.Findings {
				markers = append(markers, FindingFingerprint(finding), finding.Summary)
			}
			response := loop.AgentHandle(context.Background(), request)
			encoded, err := json.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			for _, marker := range markers {
				if marker != "" && strings.Contains(string(encoded), marker) {
					t.Fatalf("%s leaked finding %q: %s", request.Command, marker, encoded)
				}
			}
		})
	}
}

// Every field of a tool response is classified: a new field must say whether it can carry a finding.
func TestEveryToolResponseFieldIsClassifiedForHiddenFindings(t *testing.T) {
	kind := reflect.TypeOf(ToolResponse{})
	for i := range kind.NumField() {
		name := kind.Field(i).Name
		if !hiddenToolFindingFields[name] && !hiddenToolKeptFields[name] {
			t.Errorf("ToolResponse.%s is not classified in hiddenToolFindingFields or hiddenToolKeptFields", name)
		}
	}
}

func TestHiddenFindingsRewriteEveryFindingField(t *testing.T) {
	finding := []sdk.Finding{markerFinding()}
	response := ToolResponse{Command: "verify", Text: hiddenFindingMarker, Summary: hiddenFindingMarker, Data: json.RawMessage(`"` + hiddenFindingMarker + `"`),
		Findings: finding, Drift: finding, BeforeFindings: finding, ControllerFindings: finding, NewSinceDispatch: finding,
		Progress: &FindingProgress{New: finding}, DriftEvents: []sdk.DriftEvent{{Source: hiddenFindingMarker}},
		DetectorStates:       []DetectorEvaluation{{DetectorID: hiddenFindingMarker}},
		VerificationBlockers: []VerificationBlocker{{DetectorID: hiddenFindingMarker}}, UnexplainedRemovalBlockers: []UnexplainedRemovalBlocker{{FindingFingerprint: hiddenFindingMarker}},
		MitigationHealth:  &MitigationHealth{Findings: finding, TargetedFindings: finding, TargetedFindingFingerprints: []string{hiddenFindingMarker}, Healthy: true},
		ProgramRuns:       []ProgramRun{{ProgramID: "synthetic", FindingFingerprint: hiddenFindingMarker}},
		RecoveryWithdrawn: hiddenFindingMarker, Finish: &FinishAnswer{Action: FinishDeny, Message: renderNotRecovered([]alertFact{{key: hiddenFindingMarker, name: hiddenFindingMarker, role: "opening"}}, nil)},
	}
	got := hiddenView(t).AgentTool(response)
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), hiddenFindingMarker) {
		t.Fatalf("hidden finding left in tool response: %s", encoded)
	}
	if got.Finish == nil || got.Finish.Action != FinishDeny || !strings.Contains(got.Finish.Message, NotRecoveredAsk) {
		t.Fatalf("the finish answer must keep its action and ask: %+v", got.Finish)
	}
	if got.RecoveryWithdrawn == "" || got.MitigationHealth == nil || !got.MitigationHealth.Healthy {
		t.Fatalf("incident-level facts must survive: %+v", got)
	}
	if len(got.ProgramRuns) != 1 || response.ProgramRuns[0].FindingFingerprint != hiddenFindingMarker {
		t.Fatal("hiding findings must keep program runs and must not edit the caller's response")
	}
	// Live reads keep their text.
	logs := ToolResponse{Command: "logs", Text: "synthetic log line", Summary: "1 line"}
	if kept := hiddenView(t).AgentTool(logs); kept.Text != logs.Text || kept.Summary != logs.Summary {
		t.Fatalf("a live read lost its text: %+v", kept)
	}
}

func TestShownFindingsToolResponseIsUnchanged(t *testing.T) {
	finding := []sdk.Finding{markerFinding()}
	response := ToolResponse{Command: "detect", Text: hiddenFindingMarker, Summary: hiddenFindingMarker, Findings: finding, Drift: finding,
		RecoveryWithdrawn: hiddenFindingMarker, Finish: &FinishAnswer{Action: FinishDeny, Message: hiddenFindingMarker}}
	if got := DefaultComposition().View.AgentTool(response); !reflect.DeepEqual(got, response) {
		t.Fatalf("shown findings changed the tool response:\n got %+v\nwant %+v", got, response)
	}
}

func TestHiddenFindingsStartNoInvestigator(t *testing.T) {
	briefs := []investigatorBrief{{Node: hiddenFindingMarker, Text: hiddenFindingMarker}}
	if got := hiddenView(t).AgentBriefs(briefs); len(got) != 0 {
		t.Fatalf("an investigator brief is rendered from the candidate view: %+v", got)
	}
	if got := DefaultComposition().View.AgentBriefs(briefs); !reflect.DeepEqual(got, briefs) {
		t.Fatalf("shown findings changed the briefs: %+v", got)
	}
}

// sdo menu binds playbook options to the findings the agent sees: none when they are hidden.
func TestHiddenFindingsMenuBindsNoFinding(t *testing.T) {
	_, loop := targetLoop(t)
	loop.View = hiddenView(t)
	response := loop.AgentHandle(context.Background(), ToolRequest{Command: "menu"})
	if response.Error != "" {
		t.Fatal(response.Error)
	}
	for _, option := range response.Menu.GetOptions() {
		if len(option.GetBindings()) != 0 {
			t.Fatalf("menu option %s is bound from a hidden finding: %v", option.GetOptionId(), option.GetBindings())
		}
	}
	_, shown := targetLoop(t)
	bound := false
	for _, option := range shown.AgentHandle(context.Background(), ToolRequest{Command: "menu"}).Menu.GetOptions() {
		bound = bound || len(option.GetBindings()) != 0
	}
	if !bound {
		t.Fatal("with findings shown the menu binds options to them")
	}
}

func TestHiddenFindingsNeverReachTheClosingTurn(t *testing.T) {
	view := hiddenView(t)
	run := runReflectionSession(t, func(closure *IncidentClosure) {
		closure.Request.Findings = append(closure.Request.Findings, markerFinding())
		closure.Request.OpeningKeys = []string{hiddenFindingMarker}
		closure.Result.UnresolvedFindings = []sdk.Finding{markerFinding()}
		closure.Result.VerificationEvidence = []VerificationEvidence{{Name: controllerResponseVerification, Details: hiddenFindingMarker, ObservedAt: closure.VerifiedAt}}
		closure.FinalDetectorStates = append(closure.FinalDetectorStates, DetectorEvaluation{DetectorID: hiddenFindingMarker, EvaluatedAt: closure.VerifiedAt, Status: DetectorEvaluationClear})
	}, func(worker *RegisteredReflectionWorker) { worker.View = view })
	if run.request == nil {
		t.Fatalf("no closing turn ran: %v", run.err)
	}
	encoded, err := wire.Marshal(run.request)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), hiddenFindingMarker) || len(run.request.GetClosure().GetFinalDetectorStates()) != 0 {
		t.Fatalf("hidden finding reached the closing turn: %s", encoded)
	}
	shown := runReflectionSession(t, nil, nil)
	if len(shown.request.GetClosure().GetRequest().GetFindings()) == 0 {
		t.Fatal("with findings shown the closing turn keeps them")
	}
}

// A dispatch prepared again from its request ConfigMap restores the frozen task's evidence. A hidden-findings task
// carries none, so the controller's request keeps its own findings rather than losing them.
func TestPreparedTaskRestoreKeepsTheControllersFindings(t *testing.T) {
	for _, tc := range []struct {
		name string
		view ResponderView
	}{{"shown", DefaultComposition().View}, {"hidden", hiddenView(t)}} {
		t.Run(tc.name, func(t *testing.T) {
			request := markedIncident(t)
			request.PriorSession = ""
			registry := registrytest.BuiltIn(t)
			agentID, err := registry.AgentFor(&contracts.IncidentRequest{})
			if err != nil {
				t.Fatal(err)
			}
			_, payload, err := encodeIncidentAgentTask(request, registry, agentID, tc.view)
			if err != nil {
				t.Fatal(err)
			}
			client := fake.NewSimpleClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: worker_registry.JobName(request.IncidentID) + "-request", Namespace: "control"},
				Data: map[string]string{jobRequestDataKey: string(payload)}})
			dispatcher := KubernetesJobDispatcher{Client: client, Namespace: "control", Registry: registry, AgentID: agentID, View: tc.view}
			restored, err := dispatcher.PrepareDispatch(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if restored.PreparedAgentTask != string(payload) {
				t.Fatal("the frozen task was not reused")
			}
			fingerprints := func(findings []sdk.Finding) (keys []string) {
				for _, finding := range findings {
					keys = append(keys, FindingFingerprint(finding))
				}
				return keys
			}
			if !reflect.DeepEqual(fingerprints(restored.Findings), fingerprints(request.Findings)) || !proto.Equal(restored.PlaybookCoverage, request.PlaybookCoverage) {
				t.Fatalf("restore lost the controller's findings or coverage: %d findings, coverage %v", len(restored.Findings), restored.PlaybookCoverage)
			}
		})
	}
}
