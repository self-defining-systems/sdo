package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/wire"
	"sdo.dev/operator/sdk"
	"testing"
	"time"
)

func TestExternalIncidentHasNoDetectorAuthorityAndClosesOnResponderDone(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	cfg := testControllerConfig()
	cfg = cfg.WithComposition(composeComponents(pagedComponents))
	c, err := NewController(cfg, []sdk.Detector{externalHealthDetector()}, externalUnavailableSnapshots{}, &recordingDispatcher{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Step(context.Background(), now, nil); err != nil {
		t.Fatal("external idle tried to observe health", err)
	}
	alert := ExternalIncident{ID: "external-1", Namespace: cfg.Namespace, Message: "Something is wrong. Find and fix it."}
	if err := c.OpenExternalIncident(context.Background(), now, alert); err != nil {
		t.Fatal(err)
	}
	if err := c.OpenExternalIncident(context.Background(), now, alert); err != nil {
		t.Fatal("retry", err)
	}
	request := c.currentIncidentRequest
	if request.ExternalMessage != alert.Message || len(request.Findings) != 0 || len(request.DetectorHistory) != 0 || len(c.detectors) != 0 || request.StateChanges != nil {
		t.Fatalf("external request contains detector authority: %+v", request)
	}
	if err := validateIncidentRequest(*request); err != nil {
		t.Fatal(err)
	}
	c.maybeCloseIncident(context.Background(), now, nil)
	if c.pendingClosure != nil {
		t.Fatal("closed before responder returned")
	}
	result := completedResult(request.IncidentID)
	c.currentIncidentResult = &result
	c.responderDone = true
	c.responderCompletedAt = now.Add(time.Second)
	c.maybeCloseIncident(context.Background(), now.Add(time.Second), nil)
	if c.pendingClosure == nil || len(c.pendingClosure.FinalDetectorStates) != 0 || c.pendingClosure.UnconfirmedReason != contracts.ClosureUnconfirmedReason_CLOSURE_UNCONFIRMED_REASON_EXTERNAL_COMPLETION {
		t.Fatalf("missing responder-completion closure: %+v", c.pendingClosure)
	}
	state, err := c.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := NewController(cfg, nil, externalUnavailableSnapshots{}, &recordingDispatcher{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := restored.RestoreState(state); err != nil {
		t.Fatal(err)
	}
	if restored.pendingClosure == nil || restored.pendingClosure.Request.ExternalMessage != alert.Message {
		t.Fatal("external identity lost on restart")
	}
}

func TestExternalIncidentContractRejectsFabricatedDetectorEvidence(t *testing.T) {
	request := externalGoldenRequest(t)
	request.Findings = nil
	request.DetectorHistory = nil
	if err := validateIncidentRequest(request); err == nil {
		t.Fatal("detected incident accepted without trigger evidence")
	}
	request.ExternalMessage = "Investigate the namespace"
	if err := validateIncidentRequest(request); err != nil {
		t.Fatal(err)
	}
	request.Findings = externalGoldenRequest(t).Findings
	if err := validateIncidentRequest(request); err == nil {
		t.Fatal("external alert accepted detector evidence")
	}
}

func TestExternalToolsCannotExecuteDetectorsOrClaimHealthy(t *testing.T) {
	request := externalGoldenRequest(t)
	request.ExternalMessage = "Investigate"
	request.Findings = nil
	request.DetectorHistory = nil
	loop, err := composeComponents(pagedComponents).ResponderLoop(request, nil, staticProvider{}, []sdk.Detector{externalHealthDetector()}, PlanExecutor{}, 2, ResponderLoopOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"detect", "check", "verify", "status"} {
		response := loop.Handle(context.Background(), ToolRequest{Command: command})
		if len(response.DetectorStates) != 0 || response.Healthy || response.IncidentVerified != nil || response.VerificationStatus != VerificationAwaitingResponderCompletion {
			t.Fatalf("%s grants detector authority: %+v", command, response)
		}
	}
}

func externalHealthDetector() sdk.Detector {
	health := controllerDetector("health", time.Second, sdk.Finding{})
	health.spec.Class = sdk.DetectorClassHealth
	health.spec.Owner = sdk.DetectorOwnerHealthJudge
	health.spec.Batching = sdk.BatchingPolicy{Severity: sdk.SeverityWarning}
	health.spec.OriginatingCommit = "health-objective"
	health.spec.Persistence = sdk.PersistencePolicy{Firing: 1, Clearing: 1}
	return health
}

// externalUnavailableSnapshots fails every read, so an external-only
// controller that tries to observe health fails the test.
type externalUnavailableSnapshots struct{}

func (externalUnavailableSnapshots) Snapshot(context.Context) (sdk.DetectionContext, error) {
	return nil, errors.New("api server unavailable")
}

// externalGoldenRequest loads the canonical incident request fixture.
func externalGoldenRequest(t *testing.T) IncidentRequest {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("..", "..", "..", "tests", "fixtures", "sdo", "contracts", "incident_request.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	message := &contracts.IncidentRequest{}
	if err := wire.Unmarshal(content, message); err != nil {
		t.Fatalf("fixture is not canonical ProtoJSON: %v", err)
	}
	return *incidentRequestState(message)
}

// The runtime consumes completions outside StepEvents. With no detectors an
// external controller has no scheduled observation to advance closure.
func TestExternalCompletionSchedulesClosureImmediately(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	cfg := testControllerConfig()
	cfg = cfg.WithComposition(composeComponents(pagedComponents))
	c, err := NewController(cfg, nil, externalUnavailableSnapshots{}, &recordingDispatcher{}, now)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now }
	if err := c.OpenExternalIncident(context.Background(), now, ExternalIncident{ID: "external-wake", Namespace: cfg.Namespace, Message: "investigate"}); err != nil {
		t.Fatal(err)
	}
	c.dispatchState = contracts.DispatchState_DISPATCH_STATE_RUNNING
	if wake := c.NextWake(); !wake.After(now) {
		t.Fatalf("open external incident without detectors must have a future wake, got %v", wake)
	}
	c.responderDone = true
	c.responderCompletedAt = now
	if wake := c.NextWake(); wake.After(now) || wake.IsZero() {
		t.Fatalf("completed external responder must wake now, got %v", wake)
	}
	if err := c.Step(context.Background(), now, nil); err != nil {
		t.Fatal(err)
	}
	if c.incidentOpen || c.pendingClosure == nil {
		t.Fatal("external completion did not close on its wake")
	}
}

// A malformed alert is the producer's error: the controller rejects it, keeps
// running, and opens the next valid alert. It never stops on inbox content.
func TestAnInvalidExternalAlertIsRejectedWithoutStoppingTheController(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	cfg := testControllerConfig()
	cfg = cfg.WithComposition(composeComponents(pagedComponents))
	c, err := NewController(cfg, nil, externalUnavailableSnapshots{}, &recordingDispatcher{}, now)
	if err != nil {
		t.Fatal(err)
	}
	inbox := []func() (*ExternalIncident, error){
		func() (*ExternalIncident, error) {
			return &ExternalIncident{ID: "too-long", Namespace: cfg.Namespace, Message: strings.Repeat("x", 4097)}, nil
		},
		func() (*ExternalIncident, error) {
			return nil, fmt.Errorf("decode inbox: %w", ErrInvalidExternalIncident)
		},
		func() (*ExternalIncident, error) {
			return &ExternalIncident{ID: "ok", Namespace: cfg.Namespace, Message: "users see failures"}, nil
		},
	}
	next := 0
	c.ExternalIncidents = func(context.Context) (*ExternalIncident, error) { next++; return inbox[next-1]() }
	for step := 0; step < 2; step++ {
		if err := c.Step(context.Background(), now, nil); err != nil {
			t.Fatalf("step %d stopped the controller: %v", step, err)
		}
		if c.currentIncidentRequest != nil {
			t.Fatalf("step %d opened an incident from an invalid alert", step)
		}
	}
	if err := c.Step(context.Background(), now, nil); err != nil {
		t.Fatal(err)
	}
	if c.currentIncidentRequest == nil || c.currentIncidentRequest.IncidentID != "ok" {
		t.Fatal("the next valid alert did not open")
	}
}
