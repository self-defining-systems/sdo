package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"sdo.dev/operator/broker"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/internal/testutil"
	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/telemetry"
	"sdo.dev/operator/worker_registry"
	"sdo.dev/operator/worker_registry/registrytest"
)

// historyLearnedMarker is in every learned memory file of the matrix repository, in the history that retired one and
// in the accepted commit messages; the learned playbook and detector IDs are needles too.
const (
	historyLearnedMarker   = "MATRIX-LEARNED-9c1e"
	historyLearnedDetector = "worker-stuck"
)

var historyNeedles = []string{historyLearnedMarker, matrixLearnedPlaybook, historyLearnedDetector, "retired-fix"}

// historyLearnedFiles hold or name learned memory: a playbook-free checkout has none of them.
var historyLearnedFiles = []string{
	layout.PlaybookIndexFile, ".sdo/playbooks/" + matrixLearnedPlaybook + "/README.md", ".sdo/playbooks/" + matrixLearnedPlaybook + "/diagnose.go",
	".sdo/lib/helpers/helpers.go", ".sdo/corpus/" + matrixLearnedPlaybook + "/labels.json",
	layout.OutcomesDir + "/" + strings.Repeat("b", 64) + ".json",
	".sdo/diagnostics/detectors/learned/" + historyLearnedDetector + "/manifest.yaml", ".sdo/diagnostics/detectors/learned/" + historyLearnedDetector + "/detector.go",
}

// historyKeptFiles are what every checkout holds.
var historyKeptFiles = []string{"app.txt", ".sdo/goal.md", ".sdo/playbooks/health-objective/README.md", ".sdo/diagnostics/detectors/health/availability/manifest.yaml"}

// historyRepository is an accepted repository whose history learned, packed and retired playbook memory.
func historyRepository(t *testing.T) (accepted string, commits []string) {
	t.Helper()
	accepted = filepath.Join(t.TempDir(), "accepted")
	files := map[string]string{
		"app.txt": "app\n", ".sdo/goal.md": "goal\n", ".sdo/playbooks/health-objective/README.md": "# Health objective\n",
		".sdo/diagnostics/detectors/health/availability/manifest.yaml": "id: availability\npossiblePlaybooks:\n  - health-objective\n",
		".sdo/playbooks/retired-fix/README.md":                         "# Retired " + historyLearnedMarker + "\n",
	}
	for _, path := range historyLearnedFiles {
		files[path] = matrixLearnedPlaybook + " " + historyLearnedDetector + " " + historyLearnedMarker + "\n"
	}
	for path, content := range files {
		target := filepath.Join(accepted, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	testutil.InitGit(t, accepted)
	testutil.Git(t, accepted, "add", "-A")
	testutil.Git(t, accepted, "commit", "-qm", "learn "+matrixLearnedPlaybook+" "+historyLearnedMarker)
	commits = append(commits, testutil.Git(t, accepted, "rev-parse", "HEAD"))
	testutil.Git(t, accepted, "rm", "-rq", ".sdo/playbooks/retired-fix")
	testutil.Git(t, accepted, "commit", "-qm", "retire retired-fix")
	commits = append(commits, testutil.Git(t, accepted, "rev-parse", "HEAD"))
	testutil.Git(t, accepted, "gc", "-q")
	return accepted, commits
}

// learnedProbe is a learned detector: detection runs it in every configuration.
type learnedProbe struct{ switchedProbe }

func (d *learnedProbe) Spec() sdk.DetectorSpec {
	spec := d.switchedProbe.Spec()
	spec.Class, spec.Owner, spec.Playbooks = sdk.DetectorClassLearned, sdk.DetectorOwnerResponder, []string{matrixLearnedPlaybook}
	return spec
}

// Every configuration's incident checkout is what its playbook catalog says, built by a real broker from the
// catalog's exclusions (as run.go wires them): with playbooks off, no Git command in the checkout reveals learned
// memory, the task, the responder loop and its program probe carry no learned detector or playbook, and accepted
// state is still read from the accepted repository; with learned playbooks the checkout is the full clone.
func TestModeMatrixIncidentCheckoutHistory(t *testing.T) {
	accepted, commits := historyRepository(t)
	head := commits[len(commits)-1]
	for _, mode := range modeMatrix {
		t.Run(mode.name, func(t *testing.T) {
			ctx := context.Background()
			policy := settings.Default()
			policy.Agent.Model = "synthetic"
			mode.edit(&policy)
			if err := policy.Validate(); err != nil {
				t.Fatalf("the matrix entry is not a valid settings file: %v", err)
			}
			composition := Compose(policy)
			learned := policy.Response.Playbooks == settings.PlaybooksLearned

			repository, err := broker.New(accepted, filepath.Join(t.TempDir(), "proposals"), func(context.Context, string, []string) error { return nil },
				broker.ObservationPolicy{SettingsDigest: "settings-digest", Telemetry: broker.Telemetry{Registry: telemetry.NewRegistry()}})
			if err != nil {
				t.Fatal(err)
			}
			repository.ProposalCheckoutExclusions = composition.Playbooks.CheckoutExclusions()
			workspace, err := NativeIncidentBroker{Repository: repository}.PrepareIncidentAt(ctx, "matrix-history", head)
			if err != nil {
				t.Fatal(err)
			}
			if workspace.BaseCommit != head {
				t.Fatalf("the workspace base %s is not the accepted commit %s", workspace.BaseCommit, head)
			}

			t.Run("git history", func(t *testing.T) {
				traces := testutil.HistoryTraces(t, workspace.Worktree, historyNeedles, commits)
				if learned {
					if !slices.Contains(traces, "hidden commit "+head+" resolves") {
						t.Fatalf("learned playbooks keep the full clone, but its history is missing: %v", traces)
					}
					return
				}
				if len(traces) > 0 {
					t.Fatalf("playbooks off, but the incident checkout reveals learned memory:\n%s", strings.Join(traces, "\n"))
				}
			})

			t.Run("working tree", func(t *testing.T) {
				for _, path := range historyKeptFiles {
					if _, err := os.Stat(filepath.Join(workspace.Worktree, path)); err != nil {
						t.Fatalf("%s is missing from the checkout: %v", path, err)
					}
				}
				for _, path := range historyLearnedFiles {
					if _, err := os.Stat(filepath.Join(workspace.Worktree, path)); learned == os.IsNotExist(err) {
						t.Fatalf("%s present = %v with learned playbooks %v", path, !os.IsNotExist(err), learned)
					}
				}
			})

			t.Run("compiled memory", func(t *testing.T) {
				// The agent's pod mounts the controller's build cache (every accepted playbook compiled) only with
				// learned playbooks.
				if isolated := (KubernetesJobDispatcher{View: composition.View}).View.isolatesMemory(); isolated == learned {
					t.Fatalf("the agent pod's compiled memory is isolated %v with learned playbooks %v", isolated, learned)
				}
			})

			t.Run("accepted reads", func(t *testing.T) {
				loop := &ResponderLoop{Request: IncidentRequest{RepositoryWorktree: workspace.Worktree, SourceCommit: head}, AcceptedRepository: accepted}
				if _, err := loop.gitRead()(ctx, loop.acceptedRepository(), "show", head+":"+layout.GoalFile); err != nil {
					t.Fatalf("accepted state is unreadable: %v", err)
				}
			})

			t.Run("program probe", func(t *testing.T) {
				if learned {
					t.Skip("the registry holds the learned playbook")
				}
				loop := &ResponderLoop{Request: IncidentRequest{RepositoryWorktree: workspace.Worktree, SourceCommit: head}, AcceptedRepository: accepted,
					WorkingProgramRoot: workspace.Worktree, Programs: composition.Playbooks.Programs(catalogTestRegistry(t, matrixLearnedPlaybook, layout.HealthObjectivePlaybook))}
				if err := loop.loadWorkingPrograms(ctx, matrixLearnedPlaybook); err != nil {
					t.Fatalf("diagnosing an unknown ID tells the agent about accepted memory: %v", err)
				}
			})

			t.Run("learned detectors", func(t *testing.T) {
				learnedDetector := &learnedProbe{switchedProbe{id: historyLearnedDetector}}
				health := &switchedProbe{id: "availability"}
				sees := newAgentDetectors(composition.Playbooks, []sdk.Detector{learnedDetector, health})
				finding := sdk.Finding{DetectorID: historyLearnedDetector, Summary: historyLearnedMarker, Playbooks: []string{matrixLearnedPlaybook}}
				request := sees.request(IncidentRequest{Findings: []sdk.Finding{finding}, DetectorHistory: []DetectorEvaluation{{DetectorID: historyLearnedDetector}}})
				tool := sees.tool(ToolResponse{Findings: []sdk.Finding{finding}, ControllerFindings: []sdk.Finding{finding}, DetectorStates: []DetectorEvaluation{{DetectorID: historyLearnedDetector}}})
				evaluated := sees.detectors([]sdk.Detector{learnedDetector, health})
				visible := len(request.Findings)+len(request.DetectorHistory)+len(tool.Findings)+len(tool.ControllerFindings)+len(tool.DetectorStates) > 0 || len(evaluated) == 2
				if visible != learned {
					t.Fatalf("the responder loop sees the learned detector %v, want %v", visible, learned)
				}
				task := historyPreparedTask(t, composition, finding)
				named := strings.Contains(task, historyLearnedDetector) || strings.Contains(task, historyLearnedMarker)
				if !learned && named {
					t.Fatalf("playbooks off, but the task names the learned detector:\n%s", task)
				}
				if learned && policy.Response.Findings != settings.FindingsHidden && !named {
					t.Fatal("learned detectors must reach the task (the leak check would prove nothing)")
				}
			})
		})
	}
}

// historyPreparedTask prepares a detected incident's task whose findings include one from a learned detector and whose
// memory snapshot describes that detector.
func historyPreparedTask(t *testing.T, composition Composition, learned sdk.Finding) string {
	t.Helper()
	request := markedIncident(t)
	learned.RuleID, learned.Status, learned.Severity, learned.Evidence = "stuck", sdk.FindingActive, sdk.SeverityWarning, historyLearnedMarker
	learned.PrimaryResource = sdk.ObjectRef{Kind: "Deployment", Namespace: "app", Name: "worker"}
	learned.Fingerprint = FindingFingerprint(learned)
	request.Findings = append(request.Findings, learned)
	request.DetectorHistory = append(request.DetectorHistory, DetectorEvaluation{DetectorID: historyLearnedDetector, EvaluatedAt: time.Unix(900, 0).UTC(), Status: DetectorEvaluationStatus("firing")})
	snapshot := &contracts.OperationalMemorySnapshot{
		AcceptedCommit: request.RepositoryBaseCommit,
		Detectors: []*contracts.MemoryDetector{
			{Id: historyLearnedDetector, DetectorClass: string(sdk.DetectorClassLearned), Description: historyLearnedMarker, PredicateExcerpt: historyLearnedMarker, PossiblePlaybookIds: []string{matrixLearnedPlaybook}},
			{Id: "availability", DetectorClass: string(sdk.DetectorClassHealth), PossiblePlaybookIds: []string{layout.HealthObjectivePlaybook}},
		},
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
	return protojson.Format(task)
}

// A pre-warmed standby binds the checkout its task names: in every configuration, the commit the task says its
// checkout is at is the incident checkout's HEAD, built by a real broker from the view's exclusions (as run.go
// wires them). Playbooks off and findings hidden isolate the checkout into a parentless commit that is not the
// accepted commit; a task that named only the accepted commit sent every standby claim to its death.
func TestModeMatrixStandbyBindsTheIncidentCheckout(t *testing.T) {
	accepted, commits := historyRepository(t)
	head := commits[len(commits)-1]
	for _, mode := range modeMatrix {
		t.Run(mode.name, func(t *testing.T) {
			ctx := context.Background()
			policy := settings.Default()
			policy.Agent.Model = "synthetic"
			mode.edit(&policy)
			composition := Compose(policy)
			repository, err := broker.New(accepted, filepath.Join(t.TempDir(), "proposals"), func(context.Context, string, []string) error { return nil },
				broker.ObservationPolicy{SettingsDigest: "settings-digest", Telemetry: broker.Telemetry{Registry: telemetry.NewRegistry()}})
			if err != nil {
				t.Fatal(err)
			}
			repository.ProposalCheckoutExclusions = composition.View.CheckoutExclusions()
			workspace, err := NativeIncidentBroker{Repository: repository}.PrepareIncidentAt(ctx, "matrix-standby", head)
			if err != nil {
				t.Fatal(err)
			}
			request := markedIncident(t)
			request.useWorkspace(workspace)
			registry := registrytest.BuiltIn(t)
			agentID, err := registry.AgentFor(&contracts.IncidentRequest{})
			if err != nil {
				t.Fatal(err)
			}
			snapshot := &contracts.OperationalMemorySnapshot{AcceptedCommit: head}
			dispatcher := KubernetesJobDispatcher{Registry: registry, AgentID: agentID, Catalog: pathsCatalog{snapshot: snapshot}, View: composition.View}
			prepared, err := dispatcher.PrepareDispatch(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			task := new(contracts.AgentTask)
			if err := protojson.Unmarshal([]byte(prepared.PreparedAgentTask), task); err != nil {
				t.Fatal(err)
			}
			if task.GetWorkspace().GetBaseCommit() != head {
				t.Fatalf("the task's accepted commit is %s, want %s", task.GetWorkspace().GetBaseCommit(), head)
			}
			checkoutHead := strings.TrimSpace(testutil.Git(t, workspace.Worktree, "rev-parse", "HEAD"))
			if expected := worker_registry.ExpectedCheckoutCommit(task.GetWorkspace()); expected != checkoutHead {
				t.Fatalf("a standby claiming this task expects its checkout at %q, but the incident checkout is at %s", expected, checkoutHead)
			}
		})
	}
}
