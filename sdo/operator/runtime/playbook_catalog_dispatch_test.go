package runtime

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/runtime/internal/lifecycleio"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/worker_registry/registrytest"
)

// With playbooks none the prepared agent task carries no learned playbook: not in its memory snapshot, not in its
// findings, surfaced playbooks, prior outcomes or coverage. The controller's own request keeps the detector hints.
func TestPreparedTaskWithPlaybooksNoneCarriesNoLearnedPlaybook(t *testing.T) {
	now := lifecycleio.Now().UTC()
	request := IncidentRequest{
		SchemaVersion: ProtocolSchemaVersion, Application: "app", Namespace: "default", IncidentID: "incident-none",
		Findings: []sdk.Finding{{DetectorID: "health", RuleID: "health", Status: sdk.FindingActive, Severity: sdk.SeverityWarning, Summary: "fault", Evidence: "evidence",
			PrimaryResource: sdk.ObjectRef{Kind: "Deployment", Name: "api"}, Fingerprint: "health", Playbooks: []string{"restart-worker", layout.HealthObjectivePlaybook}}},
		DetectorHistory:   []DetectorEvaluation{{DetectorID: "health", EvaluatedAt: now, Status: DetectorEvaluationFiring}},
		SurfacedPlaybooks: []SurfacedPlaybook{{PlaybookID: "restart-worker"}},
		RelevantOutcomes:  []PriorOutcomeEvidence{{IncidentID: "earlier", MatchReason: "exact-fingerprint", AppliedPlaybookIDs: []string{"restart-worker"}, SourceCommit: "base"}},
		PlaybookCoverage:  &contracts.PlaybookCoverage{Matches: []*contracts.PlaybookMatch{{PlaybookId: "restart-worker", MitigateCommand: "sdo mitigate restart-worker"}}},
		SourceCommit:      "base", DeployedCommit: "base", RepositoryWorktree: "/proposal", RepositoryBaseCommit: syntheticPathsBase,
		ResponseDeadline: now.Add(time.Minute), CancellationToken: "token", RepairPolicy: "commit",
	}
	snapshot := &contracts.OperationalMemorySnapshot{
		AcceptedCommit: syntheticPathsBase, PlaybookIndexMarkdown: "# Playbooks\n\n- [Restart a stuck worker](restart-worker/README.md)\n",
		Playbooks: []*contracts.MemoryPlaybook{{Id: "restart-worker", Markdown: "Restart a stuck worker."}, {Id: layout.HealthObjectivePlaybook, Markdown: "Users can sign in."}},
		Detectors: []*contracts.MemoryDetector{{Id: "health", PossiblePlaybookIds: []string{"restart-worker"}}},
	}
	registry := registrytest.BuiltIn(t)
	agentID, err := registry.AgentFor(&contracts.IncidentRequest{})
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(edit func(*settings.Components)) (IncidentRequest, string) {
		t.Helper()
		components := DefaultComposition().Selected
		edit(&components)
		dispatcher := KubernetesJobDispatcher{Registry: registry, AgentID: agentID, Catalog: pathsCatalog{snapshot: snapshot}, Playbooks: composeComponents(components).Playbooks}
		prepared, err := dispatcher.PrepareDispatch(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		task := new(contracts.AgentTask)
		if err := protojson.Unmarshal([]byte(prepared.PreparedAgentTask), task); err != nil {
			t.Fatal(err)
		}
		return prepared, protojson.Format(task)
	}

	if _, learned := prepare(defaultSettings); !strings.Contains(learned, "restart-worker") {
		t.Fatal("the learned catalog must keep today's task")
	}
	prepared, task := prepare(playbooksNone)
	if strings.Contains(task, "restart-worker") || strings.Contains(task, "Restart a stuck worker") {
		t.Fatalf("the agent task names a learned playbook:\n%s", task)
	}
	if !strings.Contains(task, "Users can sign in.") {
		t.Fatalf("the designer-owned health objective must stay:\n%s", task)
	}
	if !slices.Contains(prepared.Findings[0].Playbooks, "restart-worker") || len(prepared.SurfacedPlaybooks) != 1 {
		t.Fatalf("the controller's request lost its detector hints: %+v", prepared.Findings[0].Playbooks)
	}
}
