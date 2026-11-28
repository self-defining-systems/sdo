package runtime

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"sdo.dev/operator/apihistory"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/memory"
	"sdo.dev/operator/sdk"
)

// hiddenRequestKeeps are the IncidentRequest fields the agent's task keeps under
// hide_findings_from_agent: identity, workspace, deadline, the page and the
// application's own context. Every other field must be empty, so a new field
// fails this test until it is classified here or cleared.
var hiddenRequestKeeps = map[string]bool{
	"ExternalMessage": true, "Page": true, "Telemetry": true, "NamespaceOnboarding": true, "ObservationGeneration": true,
	"DetectedAt": true, "SchemaVersion": true, "Application": true, "Namespace": true, "IncidentID": true,
	"SourceCommit": true, "DeployedCommit": true, "DeploymentInFlight": true, "RepositoryWorktree": true,
	"RepositoryBaseCommit": true, "ResponseDeadline": true, "CancellationToken": true, "RepairPolicy": true,
	"MaxResponseLoops": true, "PreparedAgentTask": true,
}

// filledIncidentRequest sets every field of an IncidentRequest to a non-zero
// synthetic value carrying the marker text.
func filledIncidentRequest(t *testing.T, marker string) IncidentRequest {
	t.Helper()
	var request IncidentRequest
	value := reflect.ValueOf(&request).Elem()
	for i := 0; i < value.NumField(); i++ {
		fill(value.Field(i), marker)
		if value.Field(i).IsZero() {
			t.Fatalf("cannot fill IncidentRequest.%s", value.Type().Field(i).Name)
		}
	}
	return request
}

func fill(field reflect.Value, marker string) {
	switch field.Kind() {
	case reflect.String:
		field.SetString(marker)
	case reflect.Bool:
		field.SetBool(true)
	case reflect.Int, reflect.Int32, reflect.Int64:
		field.SetInt(1)
	case reflect.Slice:
		slice := reflect.MakeSlice(field.Type(), 1, 1)
		fill(slice.Index(0), marker)
		field.Set(slice)
	case reflect.Pointer:
		pointer := reflect.New(field.Type().Elem())
		if pointer.Elem().Kind() == reflect.Struct {
			fill(pointer.Elem(), marker)
		}
		field.Set(pointer)
	case reflect.Struct:
		if field.Type() == reflect.TypeOf(time.Time{}) {
			field.Set(reflect.ValueOf(time.Unix(1000, 0).UTC()))
			return
		}
		for i := 0; i < field.NumField(); i++ {
			if field.Field(i).CanSet() {
				fill(field.Field(i), marker)
			}
		}
	case reflect.Map:
		field.Set(reflect.MakeMap(field.Type()))
	}
}

func TestHideFindingsTaskCarriesNothingADetectorFound(t *testing.T) {
	request := filledIncidentRequest(t, "synthetic-finding-marker")
	told := hiddenFindingsRequest(request)
	value, kept := reflect.ValueOf(told), 0
	for i := 0; i < value.NumField(); i++ {
		name := value.Type().Field(i).Name
		if hiddenRequestKeeps[name] {
			kept++
			if value.Field(i).IsZero() {
				t.Errorf("the task lost %s", name)
			}
			continue
		}
		if !value.Field(i).IsZero() {
			t.Errorf("the task still carries %s", name)
		}
	}
	if kept != len(hiddenRequestKeeps) {
		t.Fatalf("hiddenRequestKeeps names %d fields, IncidentRequest has %d of them", len(hiddenRequestKeeps), kept)
	}
	// The dispatcher encodes this request with the setting on, the whole incident with it off.
	if got := (KubernetesJobDispatcher{HideFindings: true}).agentTaskRequest(request); len(got.Findings) != 0 || len(got.DetectorHistory) != 0 {
		t.Fatal("the dispatcher's task keeps findings with the setting on")
	}
	if got := (KubernetesJobDispatcher{}).agentTaskRequest(request); !reflect.DeepEqual(got, request) {
		t.Fatal("the setting off changed the agent's task")
	}
}

func TestHideFindingsNamesTheControlNamespaceOnlyWhenOn(t *testing.T) {
	if got := (KubernetesJobDispatcher{Namespace: "demo-sdo"}).hiddenNamespaces(); got != nil {
		t.Fatalf("setting off hides %v", got)
	}
	if got := (KubernetesJobDispatcher{Namespace: "demo-sdo", HideFindings: true}).hiddenNamespaces(); len(got) != 1 || got[0] != "demo-sdo" {
		t.Fatalf("setting on hides %v, want the control namespace", got)
	}
}

// Every sdo command that shows detector output answers the fixed text; the
// allowed ones never return a structured finding field.
func TestHideFindingsSdoCommands(t *testing.T) {
	hidden := []string{"status", "detect", "diagnose", "menu", "mitigate", "plan", "apply", "rollback", "act-result", "report",
		"changes", "timeline", "map", "investigations", "check", "unknown-future-command"} // none names a playbook
	loop := &ResponderLoop{HideFindings: true}
	for _, command := range hidden {
		response := loop.Handle(context.Background(), ToolRequest{Command: command})
		if response.Text != FindingsHiddenText || response.Error != "" || len(response.Findings) != 0 {
			t.Errorf("%s with findings hidden answered %+v", command, response)
		}
	}
	full := ToolResponse{Command: "logs", Text: "app log line", Findings: []sdk.Finding{{DetectorID: "synthetic"}},
		ControllerFindings: []sdk.Finding{{DetectorID: "synthetic"}}, BeforeFindings: []sdk.Finding{{DetectorID: "synthetic"}},
		NewSinceDispatch: []sdk.Finding{{DetectorID: "synthetic"}}, Drift: []sdk.Finding{{DetectorID: "synthetic"}},
		DriftEvents: []sdk.DriftEvent{{}}, DetectorStates: []DetectorEvaluation{{}}, ProgramRuns: []ProgramRun{{}},
		Progress: &FindingProgress{}, PriorStages: []StageNote{{}}, VerificationBlockers: []VerificationBlocker{{}},
		MitigationHealth: &MitigationHealth{}, Healthy: true, TargetedHealthy: true, Unresolved: true,
		UnexplainedRemovalBlockers: []UnexplainedRemovalBlocker{{FindingFingerprint: "synthetic"}}}
	stripped := withoutDetectorFields(full)
	encoded, err := json.Marshal(stripped)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "synthetic") || stripped.Text != "app log line" || stripped.Healthy || stripped.TargetedHealthy || stripped.Unresolved ||
		strings.Contains(string(encoded), `"healthy"`) || stripped.MitigationHealth != nil || stripped.Progress != nil {
		t.Fatalf("an allowed command keeps detector fields: %s", encoded)
	}
}

// detect --wait with findings hidden returns at Recovered and names nothing else.
func TestHideFindingsDetectWaitOnlyWaitsForRecovered(t *testing.T) {
	recovered := false
	loop := &ResponderLoop{HideFindings: true, IncidentStatus: func() *apihistory.IncidentVerified {
		if recovered {
			return &apihistory.IncidentVerified{}
		}
		return nil
	}}
	recovered = true
	response := loop.Handle(context.Background(), ToolRequest{Command: "detect", WaitSeconds: 5})
	if !strings.Contains(response.Text, "recovered: SDO is ending your incident work") || len(response.Findings) != 0 {
		t.Fatalf("wait answered %+v", response)
	}
	recovered = false
	response = loop.Handle(context.Background(), ToolRequest{Command: "detect", WaitSeconds: 0.01})
	if !strings.HasPrefix(response.Text, "wait: not recovered after") {
		t.Fatalf("wait answered %+v", response)
	}
}

// With findings hidden a page opens its incident the way pages_only alone
// opens it: it waits while nothing is active and carries the active findings
// as clues, so the automatic playbook stage can match them. Only the agent's
// task and tools leave them out (hiddenFindingsRequest, hiddenToolResponse).
func TestHideFindingsPageKeepsCluesForTheStage(t *testing.T) {
	for _, tc := range []struct {
		name         string
		hide, active bool
		findings     int
		opensAtOnce  bool
	}{
		{name: "hidden, a clue is active", hide: true, active: true, findings: 1, opensAtOnce: true},
		{name: "hidden, nothing active", hide: true, findings: 0, opensAtOnce: false},
		{name: "pages only, a clue is active", active: true, findings: 1, opensAtOnce: true},
		{name: "pages only, nothing active", findings: 0, opensAtOnce: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1000, 0).UTC()
			probe := &switchedProbe{id: memory.TrafficDetectorPrefix + "web", scenario: "browse"}
			slow := &switchedProbe{id: memory.TrafficDetectorPrefix + "slow", scenario: "checkout"}
			clue := &switchedProbe{id: "synthetic-drift", scenario: "drifted"}
			cfg := testControllerConfig()
			cfg.PagesOnly, cfg.HideFindings = true, tc.hide
			c, err := NewController(cfg, []sdk.Detector{probe, slowProbe{slow}, learnedClue{clue}}, staticProvider{}, &recordingDispatcher{requests: make(chan IncidentRequest, 4)}, now)
			if err != nil {
				t.Fatal(err)
			}
			c.now = func() time.Time { return now }
			var page *ExternalIncident
			c.ExternalIncidents = func(context.Context) (*ExternalIncident, error) { return page, nil }
			if tc.active {
				clue.failing.Store(true)
				stepFor(t, c, &now, 3)
			}
			page = &ExternalIncident{ID: "page-1", Namespace: cfg.Namespace, Message: syntheticPage}
			stepFor(t, c, &now, 1)
			if c.incidentOpen != tc.opensAtOnce {
				t.Fatalf("incident open %v after one step, want %v", c.incidentOpen, tc.opensAtOnce)
			}
			if !tc.opensAtOnce {
				return
			}
			request := c.currentIncidentRequest
			if request.Page != syntheticPage || len(request.Findings) != tc.findings || len(request.StandingKeys) != tc.findings {
				t.Fatalf("page opened with %d findings, standing %v; want %d", len(request.Findings), request.StandingKeys, tc.findings)
			}
			if told := (KubernetesJobDispatcher{HideFindings: tc.hide}).agentTaskRequest(*request); tc.hide && (len(told.Findings) != 0 || len(told.StandingKeys) != 0) {
				t.Fatalf("the agent's task carries the page's clues: %+v", told)
			}
		})
	}
}

// The 'Playbooks, no detectors' arm keeps SDO's automatic playbook stage: a
// page-opened incident with findings hidden matches the learned playbook the
// active finding names through the playbook's own Diagnose, applies it, and
// the agent is never dispatched. The stage's own plan and apply calls pass
// through the hidden loop's Handle, so they must not get the hidden answer.
func TestHideFindingsPagedIncidentAppliesTheLearnedPlaybookWithoutTheAgent(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	c, world, _, request := pagedRouteController(t, &now, true)
	if len(request.Findings) != 1 || request.Findings[0].DetectorID != memory.RequestMetricsDetectorID {
		t.Fatalf("the hidden page does not keep the real-traffic clue for the stage: %v", request.Findings)
	}
	if told := (KubernetesJobDispatcher{HideFindings: true}).agentTaskRequest(request); len(told.Findings) != 0 || told.Page != syntheticPage {
		t.Fatalf("the agent's task is not the page alone: %+v", told)
	}
	_, reports, err := c.runResponsePipeline(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	applied, diagnosed := false, false
	for _, report := range reports {
		for _, d := range report.Diagnoses {
			diagnosed = diagnosed || d.GetPlaybookId() == "fix"
		}
		for _, m := range report.Mitigations {
			applied = applied || m.PlaybookId == "fix" && m.GetApplyReceipt().GetApplied()
		}
	}
	if !diagnosed || !applied || world.restarts.Load() != 1 {
		t.Fatalf("the learned playbook was not diagnosed and applied once on the hidden paged incident: writes %d, %v", world.restarts.Load(), reports)
	}
	if calls := c.dispatcher.(*stagedDispatcher).calls; calls != 0 {
		t.Fatalf("the agent was dispatched %d times after the playbook cleared the page's clue", calls)
	}
}

// hiddenLeakMarkers are strings only the page's detector finding carries.
func hiddenLeakMarkers(finding sdk.Finding) []string {
	return []string{FindingFingerprint(finding), finding.Summary, finding.DetectorID, finding.RuleID}
}

// Nothing a detector found reaches the agent through its sdo commands, even
// though the agent's loop now holds the page's clues and the stage's
// coverage: status and detect answer the page line (no healthy bit), detect
// --wait returns at once with it (no detector clears a page, so the agent must
// return), and the named playbook verbs (in the CLI's own wire shapes) run
// with no finding, finding binding or coverage match in their answer.
func TestHideFindingsAgentToolsShowNothingADetectorFound(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	c, _, _, request := pagedRouteController(t, &now, true)
	loop := c.dispatcher.(*stagedDispatcher).stage.(*DeterministicResponseStage).NewLoop(request)
	loop.MenuConfig = productionResponderMenu()
	runs := loop.InitialDiagnose(context.Background())
	loop.Request.InitialProgramRuns = runs
	loop.Request.PlaybookCoverage = buildPlaybookCoverage(request.Findings, runs, loop.lastDiagnosisView, loop.Trust)
	if len(loop.Request.PlaybookCoverage.GetMatches()) == 0 {
		t.Fatal("the fixture's coverage holds no match to hide")
	}
	markers := hiddenLeakMarkers(request.Findings[0])
	api := `"name":"api"`
	for _, tc := range []struct {
		name    string
		request ToolRequest
		page    bool
	}{
		{name: "status", request: ToolRequest{Command: "status"}, page: true},
		{name: "detect", request: ToolRequest{Command: "detect"}, page: true},
		{name: "detect --wait", request: ToolRequest{Command: "detect", WaitSeconds: 600}, page: true},
		{name: "menu", request: ToolRequest{Command: "menu"}},
		{name: "menu NAME", request: ToolRequest{Command: "menu", ProgramID: "fix"}},
		{name: "diagnose NAME --bind", request: ToolRequest{Command: "diagnose", ProgramID: "fix", Parameters: map[string]string{ComponentRole: "Deployment/app/worker"}}},
		{name: "mitigate NAME --bind", request: ToolRequest{Command: "mitigate", Targets: []MitigateTarget{{Name: "fix", Parameters: map[string]BindValues{ComponentRole: {"Deployment/app/worker"}}}}}},
		{name: "verify", request: ToolRequest{Command: "verify"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			started := time.Now()
			response := loop.Handle(ctx, tc.request)
			encoded, err := json.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			for _, marker := range markers {
				if strings.Contains(string(encoded), marker) {
					t.Fatalf("%s shows %q: %s", tc.name, marker, encoded)
				}
			}
			if strings.Contains(string(encoded), api) {
				t.Fatalf("%s names the finding's resource: %s", tc.name, encoded)
			}
			if tc.request.Command == "menu" || tc.request.Command == "diagnose" || tc.request.Command == "mitigate" {
				if tc.request.ProgramID != "" || len(tc.request.Targets) > 0 {
					if response.Text == FindingsHiddenText {
						t.Fatalf("%s was hidden: %s", tc.name, encoded)
					}
				}
			}
			if !tc.page {
				return
			}
			if !strings.Contains(response.Text, PageReturnLine) || strings.Contains(string(encoded), `"healthy"`) {
				t.Fatalf("%s does not tell the agent to return, or keeps a healthy bit: %s", tc.name, encoded)
			}
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Fatalf("%s took %s; a page's wait must return at once", tc.name, elapsed)
			}
		})
	}
	if !playbookScoped(ToolRequest{Command: "mitigate", Targets: []MitigateTarget{{Name: "fix"}}}) {
		t.Fatal("the CLI's mitigate NAME shape is not playbook-scoped")
	}
	// The production menu offers removing each drift-unexplained object the
	// controller found; each is a finding, so the hidden menu offers none.
	loop.MenuConfig.Unexplained = func(context.Context) (UnexplainedRemovalAssessment, error) {
		return UnexplainedRemovalAssessment{Removals: []UnexplainedRemoval{{FindingFingerprint: "synthetic-unexplained", Ref: sdk.ObjectRef{Kind: "ConfigMap", Namespace: "app", Name: "synthetic-unexplained"}}}}, nil
	}
	encoded, err := json.Marshal(loop.Handle(context.Background(), ToolRequest{Command: "menu", ProgramID: "fix"}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "synthetic-unexplained") {
		t.Fatalf("the hidden menu offers a drift-unexplained removal: %s", encoded)
	}
}

// Corpus captures land in the agent's session directory, so with findings
// hidden they are taken with no finding's objects or routes.
func TestHideFindingsCapturesNameNoFinding(t *testing.T) {
	findings := []sdk.Finding{{DetectorID: "synthetic", PrimaryResource: sdk.ObjectRef{Kind: "Node", Name: "synthetic-node"}}}
	if got := captureFindings(true, findings); len(got) != 0 {
		t.Fatalf("hidden captures keep %v", got)
	}
	if got := captureFindings(false, findings); len(got) != 1 {
		t.Fatalf("captures lost the findings with the setting off: %v", got)
	}
}

func TestHideFindingsSettings(t *testing.T) {
	config := settings.Default()
	config.Agent.Model = "synthetic-model"
	config.Response.Investigators = 2
	digest := config.DetectionDigest()
	if (ControllerConfig{}).WithSettings(config).HideFindings || agentInvestigators(config) != config.Response.Investigators {
		t.Fatal("hide_findings_from_agent is on by default")
	}
	config.Detection.HideFindingsFromAgent = true
	if err := config.Validate(); err == nil || !strings.Contains(err.Error(), "requires detection.pages_only") {
		t.Fatalf("hide_findings_from_agent without pages_only: %v", err)
	}
	config.Detection.PagesOnly = true
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	if !(ControllerConfig{}).WithSettings(config).HideFindings || agentInvestigators(config) != 0 {
		t.Fatal("the setting did not reach the controller or still starts investigators")
	}
	off := settings.Default()
	off.Agent.Model = "synthetic-model"
	off.Response.Investigators = 2
	if off.DetectionDigest() != digest {
		t.Fatal("the default detection digest changed")
	}
}

// A playbook the agent names runs as usual with findings hidden (the agent's
// way to use learned memory by hand); without a name the same commands stay
// hidden. The loop never pulls the controller's current findings in.
func TestHideFindingsNamedPlaybookCommandsRun(t *testing.T) {
	refreshed := false
	loop := &ResponderLoop{HideFindings: true, CurrentEvidence: func() *IncidentRequest {
		refreshed = true
		return &IncidentRequest{IncidentID: "synthetic", Findings: []sdk.Finding{{DetectorID: "synthetic"}}}
	}}
	loop.Request.IncidentID = "synthetic"
	for _, request := range []ToolRequest{
		{Command: "diagnose", ProgramID: "synthetic-playbook"},
		{Command: "menu", ProgramID: "synthetic-playbook"},
		{Command: "mitigate", Selection: &contracts.MitigationSelection{OptionId: "synthetic-playbook"}},
	} {
		response := loop.Handle(context.Background(), request)
		if response.Text == FindingsHiddenText || response.Summary == FindingsHiddenText {
			t.Errorf("%s %s was hidden", request.Command, request.ProgramID)
		}
		if len(response.Findings) != 0 || len(loop.Request.Findings) != 0 {
			t.Errorf("%s pulled findings into the loop or response", request.Command)
		}
	}
	if refreshed {
		t.Fatal("the loop read the controller's current evidence with findings hidden")
	}
	if !playbookScoped(ToolRequest{Command: "diagnose", ProgramID: "x"}) || playbookScoped(ToolRequest{Command: "diagnose"}) ||
		playbookScoped(ToolRequest{Command: "menu"}) || playbookScoped(ToolRequest{Command: "mitigate"}) {
		t.Fatal("playbookScoped misclassifies a command")
	}
}

// countingStage is an automatic stage that records whether it ran.
type countingStage struct{ runs *int }

func (countingStage) Name() string { return "deterministic" }
func (s countingStage) Run(context.Context, *IncidentState) (*contracts.StageReport, error) {
	*s.runs++
	return &contracts.StageReport{}, nil
}

// The 'Generic page + manual playbooks' arm: with the code path's response
// stages overridden to the agent alone (agent.code_path_overrides), a page with
// findings hidden goes straight to the agent and the automatic playbook stage
// never runs; with both stages it runs first.
func TestHideFindingsAgentOnlyStagesNeverRunTheAutomaticStage(t *testing.T) {
	for _, stages := range [][]string{{"agent"}, {"deterministic", "agent"}} {
		runs := 0
		cfg := testControllerConfig()
		cfg.PagesOnly, cfg.HideFindings = true, true
		dispatcher := &stagedDispatcher{recordingDispatcher: recordingDispatcher{requests: make(chan IncidentRequest, 4)}, stage: countingStage{&runs}}
		c, err := NewController(cfg, nil, staticProvider{}, dispatcher, time.Unix(1000, 0).UTC())
		if err != nil {
			t.Fatal(err)
		}
		c.codePath = &CodePath{Selection: CodePathSelection{ResponseStages: stages}}
		request := IncidentRequest{IncidentID: "synthetic-page", Application: "demo", Namespace: cfg.Namespace, Page: syntheticPage,
			ResponseDeadline: time.Now().Add(time.Hour)}
		c.incidentOpen, c.currentIncidentRequest = true, cloneIncidentRequest(&request)
		if _, _, err := c.runResponsePipeline(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		wantRuns := map[int]int{1: 0, 2: 1}[len(stages)]
		if dispatcher.calls != 1 || runs != wantRuns {
			t.Fatalf("stages %v: agent dispatched %d times, automatic stage ran %d times; want 1 and %d", stages, dispatcher.calls, runs, wantRuns)
		}
	}
}

// The whole controller loop on the hidden arm: the page opens the incident,
// the automatic stage applies the learned playbook, Recovered holds and the
// incident closes success with no agent turn (no responder return is awaited:
// the pipeline that ran the stage is the response).
func TestHideFindingsPagedIncidentClosesOnTheLearnedPlaybookWithNoAgentTurn(t *testing.T) {
	ctx := context.Background()
	// Wall-clock start: the incident's response deadline, set from the
	// controller clock, bounds the stage's real-time plan and apply.
	now := time.Now().UTC().Truncate(time.Second)
	c, world, _, _ := pagedRouteController(t, &now, true)
	c.config.ClosureStabilityWindow = 3 * time.Second
	closed := new(IncidentClosure)
	c.OnIncidentClosed = func(closure IncidentClosure) { *closed = closure }
	for range 30 {
		now = now.Add(time.Second)
		if err := c.Step(ctx, now, nil); err != nil {
			t.Fatal(err)
		}
		if effect, ok := c.PendingDispatchEffect(); ok {
			if err := c.ExecuteDispatchEffect(ctx, effect); err != nil {
				t.Fatal(err)
			}
		} else if effect, ok := c.PendingClosureEffect(); ok {
			if err := c.ExecuteClosureEffect(ctx, effect); err != nil {
				t.Fatal(err)
			}
		}
		c.Wait()
		if closed.Result != nil {
			break
		}
	}
	if closed.Result == nil || closed.Result.Status != IncidentCompleted || closed.Result.ResolutionPath != "deterministic" {
		t.Fatalf("the hidden paged incident did not close success on the playbook: %+v", closed.Result)
	}
	if world.restarts.Load() != 1 {
		t.Fatalf("the learned playbook wrote %d times, want one restart", world.restarts.Load())
	}
	if calls := c.dispatcher.(*stagedDispatcher).calls; calls != 0 {
		t.Fatalf("the agent was dispatched %d times", calls)
	}
}
