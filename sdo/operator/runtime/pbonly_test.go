package runtime

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
	"sdo.dev/operator/sdk/sdktest"
)

// The 'Playbooks only' SREGym arm (pbonly) is mode external with no external
// clues: SDO's detectors are off entirely, the harness page (the inbox) opens
// the incident, SDO's own responder works it with the learned playbooks in its
// checkout and its sdo tools, no automatic stage runs, and the incident closes
// when the responder returns.

// countingDetector counts every evaluation.
type countingDetector struct{ evaluations *atomic.Int32 }

func (d countingDetector) Spec() sdk.DetectorSpec {
	return sdk.DetectorSpec{ID: "synthetic-health", Class: sdk.DetectorClassHealth, Owner: sdk.DetectorOwnerHealthJudge,
		Interval: time.Second, Persistence: sdk.PersistencePolicy{Firing: 1, Clearing: 1},
		Batching: sdk.BatchingPolicy{Severity: sdk.SeverityCritical}, OriginatingCommit: "synthetic"}
}

func (d countingDetector) Detect(context.Context, sdk.DetectionContext) ([]sdk.Finding, error) {
	d.evaluations.Add(1)
	return []sdk.Finding{{DetectorID: "synthetic-health", RuleID: "synthetic", Status: sdk.FindingActive, Severity: sdk.SeverityCritical,
		Summary: "synthetic finding", PrimaryResource: sdk.ObjectRef{Kind: "Deployment", Namespace: "demo", Name: "web"}}}, nil
}

func pbonlySettings() settings.Config {
	config := settings.Default()
	config.Agent.Model = "synthetic-model"
	config.Mode = settings.ModeExternal
	return config
}

func TestPlaybooksOnlyPageOpensTheIncidentWithNoDetectorEvaluationAndNoStage(t *testing.T) {
	if err := pbonlySettings().Validate(); err != nil {
		t.Fatalf("the arm's settings do not validate: %v", err)
	}
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	cfg := testControllerConfig().WithSettings(pbonlySettings()).WithMode(pbonlySettings().Mode)
	cfg.ResponseTimeout, cfg.StartupBound = time.Minute, 0
	if !cfg.ExternalIncidentsOnly || cfg.ExternalClues || cfg.PagesOnly || cfg.HideFindings {
		t.Fatalf("mode external did not reach the controller as detectors-off: %+v", cfg)
	}
	var evaluations atomic.Int32
	stageRuns := 0
	dispatcher := &stagedDispatcher{recordingDispatcher: recordingDispatcher{requests: make(chan IncidentRequest, 4)}, stage: countingStage{&stageRuns}}
	c, err := NewController(cfg, []sdk.Detector{countingDetector{&evaluations}}, staticProvider{}, dispatcher, now)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now }
	var page *ExternalIncident
	c.ExternalIncidents = func(context.Context) (*ExternalIncident, error) { return page, nil }
	closed := new(IncidentClosure)
	c.OnIncidentClosed = func(closure IncidentClosure) { *closed = closure }
	step := func(count int) {
		for range count {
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
		}
	}
	step(5)
	if c.incidentOpen {
		t.Fatal("an incident opened with no page")
	}
	page = &ExternalIncident{ID: "page-1", Namespace: cfg.Namespace, Message: syntheticPage}
	step(3)
	if dispatcher.callCount() != 1 {
		t.Fatalf("the responder was dispatched %d times, want once", dispatcher.callCount())
	}
	request := <-dispatcher.requests
	if request.ExternalMessage != syntheticPage || len(request.Findings) != 0 || len(request.OpeningKeys) != 0 ||
		request.RepositoryWorktree != cfg.RepositoryWorktree || request.RepositoryBaseCommit != cfg.SourceCommit {
		t.Fatalf("the responder's request is not the page with the accepted checkout: %+v", request)
	}
	step(5)
	if closed.Result == nil || closed.Request.ExternalMessage != syntheticPage {
		t.Fatalf("the incident did not close when the responder returned: %+v", closed)
	}
	if n := evaluations.Load(); n != 0 {
		t.Fatalf("a detector was evaluated %d times with detectors off", n)
	}
	if stageRuns != 0 {
		t.Fatalf("the automatic stage ran %d times", stageRuns)
	}
}

// With no finding at all the responder still finds and runs learned
// playbooks by hand: the menu lists them, diagnose runs a playbook's own
// Diagnose live, mitigate plans and applies its Mitigate through SDO's act
// path, and verify re-runs the Diagnose of what was applied (there is no
// detector to ask) and tells the agent to return when it is fixed.
func TestPlaybooksOnlyAgentRunsLearnedPlaybooksByHandWithNoFindings(t *testing.T) {
	ctx := context.Background()
	world := e2eWorld()
	restart, other := componentRestart{id: "fix"}, componentRestart{id: "another-fix"}
	registry, err := program.NewRegistry([]program.Diagnoser{restart, other}, []program.Mitigator{restart, other})
	if err != nil {
		t.Fatal(err)
	}
	request := IncidentRequest{IncidentID: "page-1", Application: "demo", Namespace: "app", ExternalMessage: syntheticPage,
		SourceCommit: "synthetic", RepairPolicy: "recorded-actions", ResponseDeadline: time.Now().Add(time.Hour)}
	executor := PlanExecutor{Client: TypedPlanClient{Client: world.client}, Source: world, Rollouts: world, Verifier: PlanHealthVerifier{Provider: world}}
	loop := NewResponderLoop(request, registry, world, nil, executor, 5)
	loop.ReadView = func(v sdk.DetectionContext) program.ReadView {
		return &sdktest.ReplayReadView{Snapshot: v.(sdktest.Snapshot)}
	}
	loop.saveToolState = func(context.Context, []byte) error { return nil }
	loop.MenuConfig = productionResponderMenu()
	checkout := t.TempDir()
	for id, readme := range map[string]string{"fix": "---\nowner: responder\n---\n# Restart the stuck component\n", "another-fix": "# Another synthetic repair\n"} {
		dir := filepath.Join(checkout, ".sdo", "playbooks", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(readme), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	loop.WorkingProgramRoot = checkout
	bind := map[string]BindValues{ComponentRole: {"Deployment/app/api"}}

	// The listing is every learned playbook with its own title, by name, with
	// nothing SDO matched, ranked or recommended (there is nothing to match).
	menu := loop.Handle(ctx, ToolRequest{Command: "menu"})
	want := []PlaybookListing{
		{ID: "another-fix", Title: "Another synthetic repair", Usage: "sdo diagnose another-fix --bind component=Deployment/NAMESPACE/NAME"},
		{ID: "fix", Title: "Restart the stuck component", Usage: "sdo diagnose fix --bind component=Deployment/NAMESPACE/NAME"},
	}
	if menu.Error != "" || !reflect.DeepEqual(menu.Playbooks, want) {
		t.Fatalf("the listing is not every learned playbook by name with its title:\n got %+v\nwant %+v", menu.Playbooks, want)
	}
	for _, option := range menu.Menu.GetOptions() {
		if len(option.GetBindings()) != 0 {
			t.Fatalf("a menu option carries a binding SDO chose: %+v", option)
		}
	}
	diagnosed := loop.Handle(ctx, ToolRequest{Command: "diagnose", ProgramID: "fix", Parameters: map[string]string{ComponentRole: "Deployment/app/api"}})
	if diagnosed.Error != "" || len(diagnosed.ProgramRuns) != 1 || diagnosed.ProgramRuns[0].Verdict.Result != program.Match {
		t.Fatalf("diagnose NAME did not run the playbook's Diagnose live: %+v", diagnosed)
	}
	mitigated := loop.Handle(ctx, ToolRequest{Command: "mitigate", Targets: []MitigateTarget{{Name: "fix", Parameters: bind}}})
	if mitigated.Error != "" || world.restarts.Load() != 1 {
		t.Fatalf("mitigate NAME --bind did not apply the playbook's plan once (writes %d): %+v", world.restarts.Load(), mitigated)
	}
	verified := loop.Handle(ctx, ToolRequest{Command: "verify"})
	if verified.Error != "" || verified.VerificationStatus != VerificationAwaitingResponderCompletion {
		t.Fatalf("verify: %+v", verified)
	}
	if len(verified.ProgramRuns) != 1 || verified.ProgramRuns[0].ProgramID != "fix" || verified.ProgramRuns[0].Verdict.Result != program.NoMatch {
		t.Fatalf("verify did not re-run the applied playbook's Diagnose against live state: %+v", verified.ProgramRuns)
	}
	if !strings.Contains(verified.Summary, "return") || len(verified.Findings) != 0 {
		t.Fatalf("verify does not tell the agent to return: %+v", verified)
	}
}
