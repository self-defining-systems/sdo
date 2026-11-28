//go:build integration

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sdo.dev/operator/broker"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/memory"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/telemetry"
)

// agentTextClosure is a failed incident (health never verified) whose
// responder wrote findings, with a broker over a synthetic repository.
func agentTextClosure(t *testing.T, deriver OutcomeDeriver, findings []*contracts.IncidentFinding) (NativeIncidentBroker, IncidentClosure, string) {
	t.Helper()
	root := t.TempDir()
	accepted := filepath.Join(root, "accepted")
	if err := os.MkdirAll(accepted, 0o755); err != nil {
		t.Fatal(err)
	}
	queuedReflectionGit(t, accepted, "init", "-q")
	queuedReflectionGit(t, accepted, "config", "user.name", "Synthetic Test")
	queuedReflectionGit(t, accepted, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(accepted, "app.txt"), []byte("synthetic\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	queuedReflectionGit(t, accepted, "add", ".")
	queuedReflectionGit(t, accepted, "commit", "-qm", "synthetic base")
	repository, err := broker.New(accepted, filepath.Join(root, "proposals"), nil, broker.ObservationPolicy{SettingsDigest: "settings-digest", Telemetry: broker.Telemetry{Registry: telemetry.NewRegistry()}})
	if err != nil {
		t.Fatal(err)
	}
	native := NativeIncidentBroker{Repository: repository, LedgerRoot: filepath.Join(root, "ledger"), Deriver: deriver, ResponderBackend: "test", ResponderModel: "test"}
	workspace, err := native.PrepareIncident(context.Background(), "incident-1")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	app := sdk.ObjectRef{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "demo", Name: "app"}
	closure := IncidentClosure{
		Request: IncidentRequest{
			SchemaVersion: ProtocolSchemaVersion, Application: "synthetic", Namespace: "demo", IncidentID: workspace.IncidentID,
			SourceCommit: workspace.BaseCommit, DeployedCommit: workspace.BaseCommit,
			Findings:           []sdk.Finding{{DetectorID: "health", RuleID: "health", Status: sdk.FindingActive, Severity: sdk.SeverityWarning, Summary: "synthetic fault", Evidence: "synthetic evidence", PrimaryResource: app, Fingerprint: "health"}},
			DetectorHistory:    []DetectorEvaluation{{DetectorID: "health", EvaluatedAt: now, Status: DetectorEvaluationFiring}},
			RepositoryWorktree: workspace.Worktree, RepositoryBaseCommit: workspace.BaseCommit,
			ResponseDeadline: now.Add(time.Minute), CancellationToken: "synthetic", RepairPolicy: "recorded-actions",
		},
		Result: &IncidentResult{
			SchemaVersion: ProtocolSchemaVersion, IncidentID: workspace.IncidentID, Status: IncidentCompleted,
			Timing: TimingMetrics{StartedAt: now, CompletedAt: now.Add(time.Second)}, Findings: findings,
		},
		DetectedAt: now, DispatchedAt: now, ResponderCompletedAt: now.Add(time.Second),
	}
	return native, closure, accepted
}

func committedOutcome(t *testing.T, accepted string, native NativeIncidentBroker, closure IncidentClosure) *contracts.OutcomeRecord {
	t.Helper()
	if _, err := native.ProcessClosure(context.Background(), closure); err != nil {
		t.Fatalf("closure did not record its outcome: %v", err)
	}
	outcome, err := memory.NewJSONStore(accepted).Get(context.Background(), closure.Request.IncidentID)
	if err != nil {
		t.Fatalf("no committed outcome: %v", err)
	}
	return outcome.Record
}

// The live failure: a finding's reasoning at its 300-character bound names
// memory files, and the store's logical rewrite lengthened it past the bound,
// so the broker refused the outcome on every attempt and the incident never
// closed. The outcome is recorded, with the reasoning logical and in bounds.
func TestAFindingAtItsBoundNamingMemoryFilesStillClosesTheIncident(t *testing.T) {
	reasoning := "No document had schema_version and it appears only in SDO metadata files (.sdo/goal.md, .sdo/arch.md, a playbook README). "
	reasoning = (reasoning + strings.Repeat("x", 300))[:297] + "..."
	native, closure, accepted := agentTextClosure(t, ProtoOutcomeDeriver{}, []*contracts.IncidentFinding{
		{Kind: "observation", Statement: "the validator was not app-managed", SeenIn: "mongo", Reasoning: reasoning},
	})
	record := committedOutcome(t, accepted, native, closure)
	got := record.GetAgentFindings()[0].GetReasoning()
	if strings.Contains(got, ".sdo/") || !strings.Contains(got, "memory:goal.md") || len([]rune(got)) > 300 {
		t.Fatalf("stored reasoning = %q (%d characters), want logical and at most 300", got, len([]rune(got)))
	}
}

// Agent text the store refuses for any reason never keeps an incident open:
// retrying the identical document cannot succeed, so the closure records the
// outcome without the offending entries, keeps the valid ones and says so.
func TestInvalidAgentEntriesAreDroppedWithADiagnosticAndTheIncidentCloses(t *testing.T) {
	base := ProtoOutcomeDeriver{}
	deriver := OutcomeDeriverFunc(func(ctx context.Context, closure IncidentClosure, repairCommit, backend, model string) (DerivedOutcome, error) {
		derived, err := base.Derive(ctx, closure, repairCommit, backend, model)
		if err == nil {
			// Agent text no contract repair can make valid.
			derived.Record.AgentFindings = append(derived.Record.AgentFindings, &contracts.IncidentFinding{Kind: "speculation", Statement: "a guess", SeenIn: "nowhere"})
			derived.Record.AgentChanges = append(derived.Record.AgentChanges, &contracts.AgentChange{Summary: "", Target: "app"})
		}
		return derived, err
	})
	native, closure, accepted := agentTextClosure(t, deriver, []*contracts.IncidentFinding{{Kind: "observation", Statement: "kept only if storable", SeenIn: "logs"}})
	record := committedOutcome(t, accepted, native, closure)
	if record.GetClassification() != "failed" {
		t.Fatalf("classification = %q, want the derived failed", record.GetClassification())
	}
	findings := record.GetAgentFindings()
	if len(record.GetAgentChanges()) != 0 || len(findings) != 2 || findings[0].GetStatement() != "kept only if storable" {
		t.Fatalf("agent text = %v / %v, want the valid finding kept, the invalid entries dropped and SDO's note", findings, record.GetAgentChanges())
	}
	note := findings[1]
	if note.GetSeenIn() != "outcome validation" || !strings.Contains(note.GetStatement(), "1 agent_findings and 1 agent_changes dropped") {
		t.Fatalf("diagnostic = %+v, want it to name the dropped agent text", note)
	}
}
