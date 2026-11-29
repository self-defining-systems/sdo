package runtime

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"sdo.dev/operator/memory"
	"sdo.dev/operator/notify"
	"sdo.dev/operator/sdk"
)

// notifications records what the controller sent for the people on call.
type notifications struct {
	mu     sync.Mutex
	events []notify.Event
}

func (n *notifications) Notify(event notify.Event) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = append(n.events, event)
}

func (n *notifications) of(kind notify.Kind) []notify.Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []notify.Event
	for _, event := range n.events {
		if event.Kind == kind {
			out = append(out, event)
		}
	}
	return out
}

func (n *notifications) kinds() []notify.Kind {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []notify.Kind
	for _, event := range n.events {
		out = append(out, event.Kind)
	}
	return out
}

// A user test that joins the open incident inside its window is told to the
// people on call once, with the journey and when it began failing; it still
// never reaches the agent. A late page notifies once per key too, and a joined
// key that fails again notifies nothing more.
func TestJoinsAndLatePagesNotifyOncePerKeyWithoutPromptingTheAgent(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	opening := &switchedProbe{id: memory.TrafficDetectorPrefix + "opening", scenario: "ssh"}
	c, _ := alertSetController(t, now, opening)
	c.responderDone = false
	sent := &notifications{}
	c.SetNotifier(sent, "demo-sdo/sdo-controller-state")
	dispatcher := c.dispatcher.(*recordingDispatcher)

	joinerProbe := &switchedProbe{id: memory.TrafficDetectorPrefix + "joiner", scenario: "clone"}
	joiner := joinerProbe.finding()
	failedAt := now.Add(-4 * time.Second)
	joiner.Metadata = map[string]any{sdk.MetaFirstFailureAt: failedAt.Format(time.RFC3339Nano)}
	c.admitActivation(ctx, joiner, now, sdk.DetectorSpec{})
	c.admitActivation(ctx, joiner, now.Add(time.Second), sdk.DetectorSpec{})
	joins := sent.of(notify.Joined)
	if len(joins) != 1 {
		t.Fatalf("joined notifications = %d, want 1: %v", len(joins), sent.kinds())
	}
	join := joins[0]
	if join.IncidentID != "synthetic" || join.Status != notify.StatusFiring || join.IncidentPage != "demo-sdo/sdo-controller-state" ||
		len(join.Alerts) != 1 || join.Alerts[0].Key != findingKey(joiner) || join.Alerts[0].Journey != "clone" ||
		join.Alerts[0].Description != "clone fails" || join.Alerts[0].FirstFailureAt == nil || !join.Alerts[0].FirstFailureAt.Equal(failedAt) {
		t.Fatalf("join notification = %+v", join)
	}
	if !slices.Contains(c.currentIncidentRequest.JoinedKeys, findingKey(joiner)) {
		t.Fatalf("the join itself changed: joined keys %v", c.currentIncidentRequest.JoinedKeys)
	}

	late := c.incidentDetectedAt.Add(AlertJoinWindow + time.Second)
	paged := (&switchedProbe{id: memory.TrafficDetectorPrefix + "late", scenario: "write"}).finding()
	c.admitActivation(ctx, paged, late, sdk.DetectorSpec{})
	c.admitActivation(ctx, paged, late.Add(time.Second), sdk.DetectorSpec{})
	pages := sent.of(notify.Paged)
	if len(pages) != 1 || pages[0].Alerts[0].Journey != "write" || !pages[0].At.Equal(late) {
		t.Fatalf("late-page notifications = %+v", pages)
	}
	if pages[0].ID == join.ID {
		t.Fatal("notification IDs must differ per event")
	}
	if calls := dispatcher.callCount(); calls != 0 {
		t.Fatalf("a join or late page dispatched the agent %d times", calls)
	}
	if got := sent.kinds(); len(got) != 2 {
		t.Fatalf("notifications = %v, want one join and one late page", got)
	}
}

// Kubernetes conditions and clues neither join nor page late, so they notify
// nothing while an incident is open.
func TestCluesAndConditionsNotifyNothingWhileAnIncidentIsOpen(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	c, _ := alertSetController(t, now, &switchedProbe{id: memory.TrafficDetectorPrefix + "opening", scenario: "ssh"})
	c.responderDone = false
	sent := &notifications{}
	c.SetNotifier(sent, "")
	for _, at := range []time.Time{now, c.incidentDetectedAt.Add(AlertJoinWindow + time.Second)} {
		condition := sdk.Finding{DetectorID: memory.KubernetesConditionDetectorIDs()[0], RuleID: "stuck", Status: sdk.FindingActive, Severity: sdk.SeverityCritical,
			Summary: "stuck", Evidence: "synthetic", PrimaryResource: sdk.ObjectRef{Kind: "Pod", Namespace: "demo", Name: "web"}}
		clue := sdk.Finding{DetectorID: "resource-saturation", RuleID: "cpu", Status: sdk.FindingActive, Severity: sdk.SeverityWarning,
			Summary: "cpu", Evidence: "synthetic", PrimaryResource: sdk.ObjectRef{Kind: "Pod", Namespace: "demo", Name: "web"}}
		c.admitActivation(ctx, condition, at, sdk.DetectorSpec{})
		c.admitActivation(ctx, clue, at, sdk.DetectorSpec{})
	}
	if got := sent.kinds(); len(got) != 0 {
		t.Fatalf("a clue or condition notified: %v", got)
	}
}

// An incident that opens notifies its opening alert; an operator reset closes
// it with outcome reset.
func TestOpeningAndResetNotify(t *testing.T) {
	runOnOneProcessor(t)
	probe := controllerDetector("traffic-probe", time.Second, userTestFinding("browse-items"))
	dispatcher := &blockingDispatcher{}
	c := openersController(t, dispatcher, probe)
	sent := &notifications{}
	c.SetNotifier(sent, "app-sdo/sdo-controller-state")
	step(t, c, 0)
	executePendingEffect(t, c)
	for !dispatcher.hasStarted() {
		runtime.Gosched()
	}
	first := currentRequest(c).IncidentID
	opened := sent.of(notify.Opened)
	if len(opened) != 1 || opened[0].IncidentID != first || len(opened[0].Alerts) != 1 || opened[0].Alerts[0].Journey != "browse-items" ||
		opened[0].Status != notify.StatusFiring || opened[0].DetectedAt.IsZero() || opened[0].Summary == "" {
		t.Fatalf("opened notifications = %+v", opened)
	}
	if _, err := c.ResetIncidents(context.Background(), time.Unix(1, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	closed := sent.of(notify.Closed)
	if len(closed) != 1 || closed[0].IncidentID != first || closed[0].Outcome != notify.OutcomeReset || closed[0].Status != notify.StatusResolved {
		t.Fatalf("closed notifications = %+v", closed)
	}
	c.Wait()
}

// incident_opened leaves only once the save that holds the incident is
// durable (the incident ID derives from the clock, so an unsaved open may
// never exist after a restart). A restart that restores the open incident
// sends it again with the same ID, for the receiver to drop.
func TestOpenedNotifiesAfterTheDurableSaveAndRepeatsItsIDAfterARestart(t *testing.T) {
	probe := controllerDetector("traffic-probe", time.Second, userTestFinding("browse-items"))
	c := openersController(t, &recordingDispatcher{}, probe)
	store := &memoryStateStore{failSaves: true}
	if err := c.AttachStateStore(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	sent := &notifications{}
	c.SetNotifier(sent, "")
	at := time.Unix(0, 0).UTC()
	c.now = func() time.Time { return at }
	_ = c.Step(context.Background(), at, nil)
	if !c.IncidentOpen() {
		t.Fatal("the incident did not open")
	}
	if got := sent.of(notify.Opened); len(got) != 0 {
		t.Fatalf("incident_opened left before its state was saved: %+v", got)
	}
	store.mu.Lock()
	store.failSaves = false
	store.mu.Unlock()
	if err := c.PersistState(context.Background()); err != nil {
		t.Fatal(err)
	}
	opened := sent.of(notify.Opened)
	if len(opened) != 1 || opened[0].IncidentID != currentRequest(c).IncidentID {
		t.Fatalf("opened notifications after the save = %+v", opened)
	}

	restarted := openersController(t, &recordingDispatcher{}, probe)
	if err := restarted.AttachStateStore(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	again := &notifications{}
	restarted.SetNotifier(again, "")
	if got := again.of(notify.Opened); len(got) != 1 || got[0].ID != opened[0].ID {
		t.Fatalf("a restart must repeat incident_opened with its ID: %+v, want ID %s", got, opened[0].ID)
	}
}
