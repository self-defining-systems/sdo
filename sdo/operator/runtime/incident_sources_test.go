package runtime

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/sdk"
)

// Synthetic component selections for the incident-source seam.
var (
	pagedComponents = settings.Components{Incidents: settings.IncidentsPaged, Detectors: settings.DetectorsOff,
		Responds: true, LearnedPlaybooks: true, FindingsVisible: true, FrozenMemory: true}
	cluesComponents = settings.Components{Incidents: settings.IncidentsPaged, Detectors: settings.DetectorsClues,
		Responds: true, LearnedPlaybooks: true, FindingsVisible: true, FrozenMemory: true}
	watchOnlyComponents = settings.Components{Incidents: settings.IncidentsDetected, Detectors: settings.DetectorsOpen,
		LearnedPlaybooks: true, FindingsVisible: true, FrozenMemory: true}
)

func sourceController(t *testing.T, composition Composition, now time.Time, detectors ...sdk.Detector) *Controller {
	t.Helper()
	c, err := NewController(testControllerConfig().WithComposition(composition), detectors, staticProvider{}, &recordingDispatcher{}, now)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now }
	return c
}

func stepSource(t *testing.T, c *Controller, now *time.Time, steps int) {
	t.Helper()
	for i := 0; i < steps; i++ {
		*now = now.Add(2 * time.Second)
		if err := c.Step(context.Background(), *now, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// The paged source is the only one wired when detectors are off: no detector, synthetic traffic, state baseline or
// drift runs, and the responder's return closes the incident.
func TestPagedSourceRunsNoDetectorsAndClosesOnResponderReturn(t *testing.T) {
	composition := composeComponents(pagedComponents)
	probe := &switchedProbe{id: "traffic-health", scenario: "browse"}
	if composition.Detectors([]sdk.Detector{probe}) != nil || composition.ObservesWorkload() || composition.DriftDetection() || composition.HealthyBaseline() {
		t.Fatal("detectors off still wires the detector source")
	}
	now := time.Unix(1000, 0).UTC()
	c := sourceController(t, composition, now, probe)
	if len(c.detectors) != 0 {
		t.Fatal("paged controller kept detectors")
	}
	probe.failing.Store(true)
	stepSource(t, c, &now, 2)
	if c.incidentOpen || len(c.tracker.Snapshot()) != 0 {
		t.Fatal("paged controller evaluated or opened on detectors")
	}
	alert := ExternalIncident{ID: "page-1", Namespace: c.config.Namespace, Message: "users see failures"}
	if err := c.OpenExternalIncident(context.Background(), now, alert); err != nil {
		t.Fatal(err)
	}
	if _, why := c.nextWake(); why == "external responder completion" {
		t.Fatal("woke for a return that did not happen")
	}
	result := completedResult(alert.ID)
	c.currentIncidentResult = &result
	c.responderDone, c.responderCompletedAt = true, now
	if _, why := c.nextWake(); why != "external responder completion" {
		t.Fatalf("wake reason = %q, want the responder's return", why)
	}
	stepSource(t, c, &now, 1)
	if c.incidentOpen || c.pendingClosure == nil ||
		c.pendingClosure.UnconfirmedReason != contracts.ClosureUnconfirmedReason_CLOSURE_UNCONFIRMED_REASON_EXTERNAL_COMPLETION {
		t.Fatalf("responder return did not close the paged incident: %+v", c.pendingClosure)
	}
	if got := c.codePath.Selection.ResponseStages; !slices.Equal(got, []string{"agent"}) {
		t.Fatalf("paged response stages = %v, want the agent alone", got)
	}
}

// The clue source evaluates detectors but a clue never opens, joins or closes an incident.
func TestClueSourceEvaluatesDetectorsButNeverOpens(t *testing.T) {
	composition := composeComponents(cluesComponents)
	probe := &switchedProbe{id: "traffic-health", scenario: "browse"}
	if len(composition.Detectors([]sdk.Detector{probe})) != 1 || !composition.ObservesWorkload() {
		t.Fatal("clues must keep the detector source wired")
	}
	if composition.DriftDetection() || composition.HealthyBaseline() {
		t.Fatal("paged incidents adopt no drift or healthy baseline")
	}
	now := time.Unix(1000, 0).UTC()
	c := sourceController(t, composition, now, probe)
	probe.failing.Store(true)
	stepSource(t, c, &now, 3)
	if len(c.tracker.Snapshot()) == 0 {
		t.Fatal("clue source stopped evaluating detectors")
	}
	if c.incidentOpen || c.pendingClosure != nil {
		t.Fatal("a clue opened an incident")
	}
	if !(&ResponderLoop{Incidents: composition.Incidents}).hasCandidateView(IncidentRequest{ExternalMessage: "page"}) {
		t.Fatal("clues give a paged incident the candidate view")
	}
}

// The detected source is today's controller: detectors open, pages join, external entry is refused and the alert
// set, not the responder's return, closes.
func TestDetectedSourceOpensOnDetectorsAndRefusesExternalEntry(t *testing.T) {
	composition := DefaultComposition()
	probe := &switchedProbe{id: "traffic-health", scenario: "browse"}
	if len(composition.Detectors([]sdk.Detector{probe})) != 1 || !composition.ObservesWorkload() || !composition.DriftDetection() ||
		!composition.HealthyBaseline() || !composition.Responds() || composition.FrozenMemory() {
		t.Fatalf("default composition changed: %+v", composition.Selected)
	}
	now := time.Unix(1000, 0).UTC()
	c := sourceController(t, composition, now, probe)
	err := c.OpenExternalIncident(context.Background(), now, ExternalIncident{ID: "page-1", Namespace: c.config.Namespace, Message: "m"})
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("external entry on a detected controller: %v", err)
	}
	if err := c.RestoreState(&contracts.ControllerState{IncidentRequest: &contracts.IncidentRequest{ExternalMessage: "m"}}); err == nil {
		t.Fatal("a detected controller restored a paged request")
	}
	if paged := sourceController(t, composeComponents(pagedComponents), now); paged.RestoreState(&contracts.ControllerState{IncidentRequest: &contracts.IncidentRequest{IncidentId: "i"}}) == nil {
		t.Fatal("a paged controller restored a detected request")
	}
}

// Watch-only wraps the dispatcher and selects no automatic stage.
func TestWatchOnlyCompositionWrapsTheDispatcher(t *testing.T) {
	composition := composeComponents(watchOnlyComponents)
	if _, ok := composition.Dispatcher(&recordingDispatcher{}).(watchOnlyDispatcher); !ok || composition.Responds() {
		t.Fatal("watch-only must replace the dispatcher")
	}
	if got := composition.ResponseStages([]string{"deterministic", "agent"}); !slices.Equal(got, []string{"agent"}) {
		t.Fatalf("watch-only stages = %v", got)
	}
	if responder := (&recordingDispatcher{}); DefaultComposition().Dispatcher(responder) != responder {
		t.Fatal("a responding composition keeps its dispatcher")
	}
}

// A paged incident's `sdo verify`, from the loop and from the controller, is the paged source's answer.
func TestPagedSourceAnswersVerify(t *testing.T) {
	composition := composeComponents(cluesComponents)
	request := externalGoldenRequest(t)
	request.ExternalMessage, request.Findings, request.DetectorHistory = "Investigate", nil, nil
	loop := NewResponderLoop(request, nil, staticProvider{}, nil, PlanExecutor{}, 2)
	loop.Incidents = composition.Incidents
	for _, command := range []string{"check", "verify"} {
		if response := loop.Handle(context.Background(), ToolRequest{Command: command}); response.VerificationStatus != VerificationAwaitingResponderCompletion {
			t.Fatalf("%s on a paged incident: %+v", command, response)
		}
	}
	now := time.Unix(1000, 0).UTC()
	c := sourceController(t, composition, now)
	if response := c.responderVerification(context.Background(), "page-1"); response.VerificationStatus != VerificationAwaitingResponderCompletion {
		t.Fatalf("controller verify on a paged controller: %+v", response)
	}
}

// Every mode composes from settings in one place.
func TestModesComposeIncidentSources(t *testing.T) {
	for _, tc := range []struct {
		mode                          settings.Mode
		detectors, responds, observes bool
		frozen                        bool
	}{
		{settings.ModeOperate, true, true, true, false},
		{settings.ModeFrozen, true, true, true, true},
		{settings.ModeWatchOnly, true, false, true, true},
		{settings.ModeExternal, false, true, false, true},
	} {
		policy := settings.Default()
		policy.Mode = tc.mode
		composition := ControllerConfig{}.WithSettings(policy).Composition
		probe := &switchedProbe{id: "traffic-health", scenario: "browse"}
		if got := len(composition.Detectors([]sdk.Detector{probe})) == 1; got != tc.detectors ||
			composition.Responds() != tc.responds || composition.ObservesWorkload() != tc.observes || composition.FrozenMemory() != tc.frozen {
			t.Fatalf("mode %s composed %+v", tc.mode, composition.Selected)
		}
	}
}

// A clue source gives a paged responder loop the controller's detectors back (sdo detect, the candidate view);
// without clues a paged loop evaluates none, and a detected loop always evaluates the controller's.
func TestResponderLoopDetectorsFollowTheIncidentSource(t *testing.T) {
	detectors := []sdk.Detector{nil}
	for _, tc := range []struct {
		name   string
		source IncidentSource
		want   int
	}{{"detected", detectedIncidents{pages: true}, 1}, {"paged", pagedIncidents{}, 0}, {"paged clues", pagedIncidents{clues: true}, 1}} {
		if got := len(tc.source.responderDetectors(detectors)); got != tc.want {
			t.Errorf("%s: %d detectors, want %d", tc.name, got, tc.want)
		}
	}
}
