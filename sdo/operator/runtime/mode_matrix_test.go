package runtime

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/memory"
	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/worker_registry/registrytest"
)

// modeMatrix is every supported configuration of the composable parts, each written as the settings file a user
// would write. Every entry runs through the same wiring (Compose, NewController, PrepareDispatch, AgentHandle) and
// must hold the same invariants.
var modeMatrix = []struct {
	name string
	edit func(*settings.Config)
}{
	{"full", func(*settings.Config) {}},
	{"detectors off", func(c *settings.Config) { c.Mode = settings.ModeExternal }},
	{"detectors as clues", func(c *settings.Config) { c.Mode, c.Response.ExternalClues = settings.ModeExternal, true }},
	{"playbooks off", func(c *settings.Config) { c.Mode, c.Response.Playbooks = settings.ModeFrozen, settings.PlaybooksNone }},
	{"playbooks off, no built-in restore", func(c *settings.Config) {
		c.Mode, c.Response.Playbooks, c.Response.BuiltinRestoreAuto = settings.ModeFrozen, settings.PlaybooksNone, false
	}},
	{"both off", func(c *settings.Config) { c.Mode, c.Response.Playbooks = settings.ModeExternal, settings.PlaybooksNone }},
	{"findings hidden", func(c *settings.Config) { c.Response.Findings = settings.FindingsHidden }},
	{"findings hidden, playbooks off", func(c *settings.Config) {
		c.Mode, c.Response.Playbooks, c.Response.Findings = settings.ModeFrozen, settings.PlaybooksNone, settings.FindingsHidden
	}},
}

// matrixLearnedPlaybook is a learned playbook of the synthetic memory; matrixLearnedNote is its own text.
const (
	matrixLearnedPlaybook = "restart-worker"
	matrixLearnedNote     = "Restart a stuck worker."
)

func TestModeMatrixHoldsSharedInvariants(t *testing.T) {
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
			detectorsOpen := policy.Mode != settings.ModeExternal
			learned := policy.Response.Playbooks == settings.PlaybooksLearned
			if got := slices.Contains(specIDs(composition.Playbooks.Programs(catalogTestRegistry(t, matrixLearnedPlaybook))), matrixLearnedPlaybook); got != learned {
				t.Fatalf("the response's program registry keeps learned playbooks %v, want %v", got, learned)
			}
			if got := composition.Incidents.admitsFindings() && len(composition.Detectors([]sdk.Detector{&switchedProbe{id: "probe"}})) == 1; got != detectorsOpen {
				t.Fatalf("detectors open incidents %v, want %v", got, detectorsOpen)
			}
			findingsHidden := policy.Response.Findings == settings.FindingsHidden

			t.Run("no stage without its inputs", func(t *testing.T) {
				c := sourceController(t, composition, time.Unix(1000, 0).UTC())
				stages := c.codePath.Selection.ResponseStages
				automatic := slices.Contains(stages, "deterministic")
				if automatic != (detectorsOpen && (learned || policy.Response.BuiltinRestoreAuto)) {
					t.Fatalf("stages %v with detectors opening %v, learned playbooks %v, built-in restore %v", stages, detectorsOpen, learned, policy.Response.BuiltinRestoreAuto)
				}
				if !slices.Contains(stages, "agent") {
					t.Fatalf("stages %v: the agent always responds", stages)
				}
			})

			t.Run("no detector runs when detectors are off", func(t *testing.T) {
				if policy.Mode != settings.ModeExternal || policy.Response.ExternalClues {
					t.Skip("detectors are wired")
				}
				probe := &switchedProbe{id: memory.TrafficDetectorPrefix + "matrix", scenario: "browse"}
				probe.failing.Store(true)
				now := time.Unix(1000, 0).UTC()
				c := sourceController(t, composition, now, probe)
				stepSource(t, c, &now, 3)
				if len(c.detectors) != 0 || len(c.tracker.Snapshot()) != 0 || composition.ObservesWorkload() || composition.DriftDetection() {
					t.Fatal("a finding exists with detectors off, so it could reach the agent")
				}
			})

			t.Run("the agent task", func(t *testing.T) {
				task := matrixPreparedTask(t, composition)
				if hidden := strings.Contains(task, hiddenFindingMarker); findingsHidden && hidden {
					t.Fatalf("a hidden finding reached the task:\n%s", task)
				} else if !findingsHidden && !hidden {
					t.Fatal("shown findings must reach the task (the leak check would prove nothing)")
				}
				named := strings.Contains(task, matrixLearnedPlaybook) || strings.Contains(task, matrixLearnedNote)
				if !learned && named {
					t.Fatalf("playbooks off, but the task names a learned playbook:\n%s", task)
				}
				if learned && !findingsHidden && !named {
					t.Fatal("learned playbooks must reach the task (the leak check would prove nothing)")
				}
			})

			t.Run("sdo tools", func(t *testing.T) {
				for _, request := range hiddenToolCommands {
					if request.ProgramID != "" || len(request.Targets) > 0 {
						continue // the agent named the playbook itself
					}
					_, loop := targetLoop(t)
					loop.View = composition.View
					loop.Programs = composition.Playbooks.Programs(loop.Programs)
					loop.Request.Findings = append(loop.Request.Findings, markerFinding())
					encoded, err := json.Marshal(loop.AgentHandle(context.Background(), request))
					if err != nil {
						t.Fatal(err)
					}
					if findingsHidden && strings.Contains(string(encoded), hiddenFindingMarker) {
						t.Fatalf("%s leaked a hidden finding: %s", request.Command, encoded)
					}
					if !learned && strings.Contains(string(encoded), "aware-restart") {
						t.Fatalf("playbooks off, but %s names a learned playbook: %s", request.Command, encoded)
					}
					if request.Command == "menu" && learned && !strings.Contains(string(encoded), "aware-restart") {
						t.Fatalf("learned playbooks must reach the menu (the leak check would prove nothing): %s", encoded)
					}
				}
			})

			t.Run("the checkout", func(t *testing.T) {
				excluded := composition.Playbooks.CheckoutExclusions()
				if learned {
					if len(excluded) != 0 {
						t.Fatalf("learned playbooks keep the full checkout, excluded %v", excluded)
					}
					return
				}
				joined := strings.Join(excluded, " ")
				for _, dir := range []string{layout.PlaybooksDir, layout.LibrariesDir, layout.CorpusDir} {
					if !strings.Contains(joined, dir) {
						t.Fatalf("playbooks off leaves %s in the checkout: %v", dir, excluded)
					}
				}
				if !slices.Contains(excluded, "!"+layout.PlaybookDir(layout.HealthObjectivePlaybook)+"/") {
					t.Fatalf("the designer-owned health objective must stay: %v", excluded)
				}
			})

			t.Run("the incident closes", func(t *testing.T) {
				if !detectorsOpen {
					matrixClosePaged(t, composition)
					return
				}
				matrixCloseDetected(t, composition)
			})
		})
	}
}

// matrixPreparedTask prepares a detected incident's agent task through PrepareDispatch, with findings and memory that
// carry the hidden-finding marker and a learned playbook.
func matrixPreparedTask(t *testing.T, composition Composition) string {
	t.Helper()
	request := markedIncident(t)
	request.Findings[len(request.Findings)-1].Playbooks = []string{matrixLearnedPlaybook, layout.HealthObjectivePlaybook}
	request.SurfacedPlaybooks = append(request.SurfacedPlaybooks, SurfacedPlaybook{PlaybookID: matrixLearnedPlaybook})
	snapshot := &contracts.OperationalMemorySnapshot{
		AcceptedCommit:        request.RepositoryBaseCommit,
		PlaybookIndexMarkdown: "# Playbooks\n\n- [" + matrixLearnedNote + "](" + matrixLearnedPlaybook + "/README.md)\n",
		Playbooks:             []*contracts.MemoryPlaybook{{Id: matrixLearnedPlaybook, Markdown: matrixLearnedNote}, {Id: layout.HealthObjectivePlaybook, Markdown: "Users can sign in."}},
		Detectors:             []*contracts.MemoryDetector{{Id: "health", PossiblePlaybookIds: []string{matrixLearnedPlaybook}}},
	}
	registry := registrytest.BuiltIn(t)
	agentID, err := registry.AgentFor(&contracts.IncidentRequest{})
	if err != nil {
		t.Fatal(err)
	}
	dispatcher := KubernetesJobDispatcher{Registry: registry, AgentID: agentID, Catalog: pathsCatalog{snapshot: snapshot}, View: composition.View}
	prepared, err := dispatcher.PrepareDispatch(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	task := new(contracts.AgentTask)
	if err := protojson.Unmarshal([]byte(prepared.PreparedAgentTask), task); err != nil {
		t.Fatal(err)
	}
	if len(prepared.Findings) == 0 || len(prepared.OpeningKeys) == 0 {
		t.Fatal("preparing the agent's task edited the controller's request")
	}
	return protojson.Format(task)
}

// matrixCloseDetected: a detected incident (opened on a held Kubernetes condition) whose responder returned closes
// once its alert set recovered.
func matrixCloseDetected(t *testing.T, composition Composition) {
	t.Helper()
	now := time.Unix(1000, 0).UTC()
	probe := &switchedProbe{id: memory.KubernetesConditionDetectorIDs()[0], scenario: "not-ready"}
	cfg := testControllerConfig().WithComposition(composition)
	cfg.ClosureStabilityWindow = time.Second
	c, err := NewController(cfg, []sdk.Detector{probe}, staticProvider{}, &recordingDispatcher{}, now)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now }
	opening := sdk.Finding{DetectorID: probe.id, RuleID: "workload-container-not-ready", Status: sdk.FindingActive, Severity: sdk.SeverityCritical,
		Summary: "web not ready", Evidence: "synthetic", PrimaryResource: sdk.ObjectRef{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "demo", Name: "web"}}
	opening.Fingerprint = FindingFingerprint(opening)
	c.incidentOpen, c.responderDone = true, true
	c.dispatchState = contracts.DispatchState_DISPATCH_STATE_COMPLETED
	c.currentIncidentRequest = &IncidentRequest{IncidentID: "matrix", Application: "demo", Findings: []sdk.Finding{opening},
		OpeningKeys: findingKeys([]sdk.Finding{opening}), ResponseDeadline: now.Add(time.Hour)}
	c.incidentFindingKeys = findingKeys([]sdk.Finding{opening})
	c.incidentDetectedAt, c.incidentDispatchedAt, c.responderCompletedAt = now.Add(-3*time.Second), now.Add(-2*time.Second), now.Add(-time.Second)
	result := completedResult("matrix")
	result.RepairActions = []RepairActionReceipt{{ActionID: "synthetic-scale", Kind: "kubectl-scale", Success: true}}
	c.currentIncidentResult = &result
	closed := new(IncidentClosure)
	c.OnIncidentClosed = func(closure IncidentClosure) { *closed = closure }
	for step := 0; step < 30 && closed.Result == nil; step++ {
		stepFor(t, c, now, 1)
		now = now.Add(time.Second)
	}
	if closed.Result == nil || c.incidentOpen {
		t.Fatalf("the detected incident did not close after its alert set recovered: open %v pending %+v", c.incidentOpen, c.pendingClosure)
	}
}

// matrixClosePaged: a paged incident closes when its responder returns.
func matrixClosePaged(t *testing.T, composition Composition) {
	t.Helper()
	now := time.Unix(1000, 0).UTC()
	c := sourceController(t, composition, now)
	alert := ExternalIncident{ID: "page-matrix", Namespace: c.config.Namespace, Message: "users see failures"}
	if err := c.OpenExternalIncident(context.Background(), now, alert); err != nil {
		t.Fatal(err)
	}
	result := completedResult(alert.ID)
	c.currentIncidentResult = &result
	c.responderDone, c.responderCompletedAt = true, now
	stepSource(t, c, &now, 1)
	if c.incidentOpen || c.pendingClosure == nil {
		t.Fatal("the paged incident did not close on the responder's return")
	}
}
