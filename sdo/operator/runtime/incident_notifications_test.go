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

// Joining the alert set and paging late change the incident, not what is
// paged: neither sends a notification of its own (the alert's alert_firing,
// sent from its detector's evaluation, is the page), and neither reaches the
// agent.
func TestJoinsAndLatePagesSendNoNotificationOfTheirOwn(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	opening := &switchedProbe{id: memory.TrafficDetectorPrefix + "opening", scenario: "ssh"}
	c, _ := alertSetController(t, now, opening)
	c.responderDone = false
	sent := &notifications{}
	c.SetNotifier(sent, "demo-sdo/sdo-controller-state")
	dispatcher := c.dispatcher.(*recordingDispatcher)

	joiner := (&switchedProbe{id: memory.TrafficDetectorPrefix + "joiner", scenario: "clone"}).finding()
	c.admitActivation(ctx, joiner, now, sdk.DetectorSpec{})
	if !slices.Contains(c.currentIncidentRequest.JoinedKeys, findingKey(joiner)) {
		t.Fatalf("the join itself changed: joined keys %v", c.currentIncidentRequest.JoinedKeys)
	}
	late := c.incidentDetectedAt.Add(AlertJoinWindow + time.Second)
	paged := (&switchedProbe{id: memory.TrafficDetectorPrefix + "late", scenario: "write"}).finding()
	c.admitActivation(ctx, paged, late, sdk.DetectorSpec{})
	if len(c.currentIncidentRequest.LatePages) != 1 {
		t.Fatalf("the late page itself changed: %v", c.currentIncidentRequest.LatePages)
	}
	if got := sent.kinds(); len(got) != 0 {
		t.Fatalf("a join or late page notified on its own: %v", got)
	}
	if calls := dispatcher.callCount(); calls != 0 {
		t.Fatalf("a join or late page dispatched the agent %d times", calls)
	}
}

// Every opener pages when it starts failing, with the journey and when it
// began failing, and resolves once it has passed for the stability window; a
// clue never pages.
func TestOpenersPageFiringAndResolvedAndCluesNever(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	opening := &switchedProbe{id: memory.TrafficDetectorPrefix + "opening", scenario: "ssh"}
	test := &switchedProbe{id: memory.TrafficDetectorPrefix + "joiner", scenario: "clone"}
	clue := &switchedProbe{id: "resource-saturation", scenario: "cpu"}
	c, _ := alertSetController(t, now, opening, test, clue)
	c.config.ClosureStabilityWindow = 10 * time.Second
	sent := &notifications{}
	c.SetNotifier(sent, "demo-sdo/sdo-controller-state")
	test.failing.Store(true)
	clue.failing.Store(true)
	stepFor(t, c, now, 3)
	firing := sent.of(notify.Firing)
	if len(firing) != 1 {
		t.Fatalf("firing pages = %+v, want one for the user test", sent.events)
	}
	page := firing[0]
	if page.Status != notify.StatusFiring || page.IncidentID != "synthetic" || page.IncidentPage != "demo-sdo/sdo-controller-state" ||
		len(page.Alerts) != 1 || page.Alerts[0].Key != findingKey(test.finding()) || page.Alerts[0].Journey != "clone" || page.Alerts[0].Description != "clone fails" {
		t.Fatalf("firing page = %+v", page)
	}
	test.failing.Store(false)
	stepFor(t, c, now.Add(3*time.Second), 5)
	if len(sent.of(notify.Resolved)) != 0 {
		t.Fatal("resolved before the stability window passed")
	}
	stepFor(t, c, now.Add(8*time.Second), 10)
	resolved := sent.of(notify.Resolved)
	if len(resolved) != 1 || resolved[0].Status != notify.StatusResolved || resolved[0].Alerts[0].Key != findingKey(test.finding()) || resolved[0].ID == page.ID {
		t.Fatalf("resolved pages = %+v", resolved)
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
		opened[0].Status != notify.StatusInfo || opened[0].DetectedAt.IsZero() || opened[0].Summary == "" {
		t.Fatalf("opened notifications = %+v", opened)
	}
	if _, err := c.ResetIncidents(context.Background(), time.Unix(1, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	closed := sent.of(notify.Closed)
	if len(closed) != 1 || closed[0].IncidentID != first || closed[0].Outcome != notify.OutcomeReset || closed[0].Status != notify.StatusInfo {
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

// An incident that never closes must not silence later outages. One member
// of the alert set keeps failing (a probe whose leftovers broke it), so the
// incident stays open for hours; outages then arrive one after another, each
// breaking a user test that already joined the alert set and one that already
// paged late, both of which passed in between. Every outage is a new failure
// a person on call must hear about while it happens: each failing test pages
// once per outage (alert_firing) while the outage lasts, even when it lasts
// ten seconds and ends before anything closes, and the agent is never
// prompted again.
func TestEveryOutageInsideALongOpenIncidentPagesOnce(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	leaked := &switchedProbe{id: memory.TrafficDetectorPrefix + "leaked", scenario: "hooks"}
	joined := &switchedProbe{id: memory.TrafficDetectorPrefix + "joined", scenario: "issues"}
	late := &switchedProbe{id: memory.TrafficDetectorPrefix + "late", scenario: "groups"}
	c, closed := alertSetController(t, now, leaked, joined, late)
	c.config.ClosureStabilityWindow = 30 * time.Second
	c.config.ResponseTimeout = 24 * time.Hour
	c.currentIncidentRequest.ResponseDeadline = now.Add(24 * time.Hour)
	clock := now
	c.now = func() time.Time { return clock }
	sent := &notifications{}
	c.SetNotifier(sent, "demo-sdo/sdo-controller-state")
	dispatcher := c.dispatcher.(*recordingDispatcher)
	step := func(seconds int) {
		for range seconds {
			if err := c.Step(context.Background(), clock, nil); err != nil {
				t.Fatal(err)
			}
			clock = clock.Add(time.Second)
		}
	}

	leaked.failing.Store(true)
	joined.failing.Store(true)
	step(3)
	clock = c.incidentDetectedAt.Add(AlertJoinWindow + time.Second)
	late.failing.Store(true)
	step(3)
	if !slices.Contains(c.currentIncidentRequest.JoinedKeys, findingKey(joined.finding())) || len(c.currentIncidentRequest.LatePages) != 1 {
		t.Fatalf("setup: joined %v, notifications %+v", c.currentIncidentRequest.JoinedKeys, sent.events)
	}
	joined.failing.Store(false)
	late.failing.Store(false)
	step(120)

	firing := func(from, to time.Time) map[string]int {
		perKey := map[string]int{}
		for _, event := range sent.events {
			if event.Status == notify.StatusFiring && !event.At.Before(from) && event.At.Before(to) {
				for _, alert := range event.Alerts {
					perKey[alert.Key]++
				}
			}
		}
		return perKey
	}
	calls := dispatcher.callCount()
	for outage := range 3 {
		start := clock
		joined.failing.Store(true)
		late.failing.Store(true)
		step(10)
		joined.failing.Store(false)
		late.failing.Store(false)
		step(120)
		if during := firing(start, start.Add(10*time.Second)); len(during) != 2 {
			t.Fatalf("outage %d: a page must leave while the ten-second outage lasts, not after: %v", outage, during)
		}
		pages := firing(start, clock)
		if pages[findingKey(joined.finding())] != 1 || pages[findingKey(late.finding())] != 1 || len(pages) != 2 {
			t.Fatalf("outage %d: firing pages per key %v, want one for each failing test; notifications %v", outage, pages, sent.kinds())
		}
	}
	if c.currentIncidentRequest == nil || closed.Result != nil {
		t.Fatal("the incident must stay open while its leaked member fails")
	}
	if after := dispatcher.callCount(); after != calls {
		t.Fatalf("a page re-prompted the agent %d times", after-calls)
	}
	// A test that flaps back within the stability window is the same
	// outage, not a new one.
	start := clock
	joined.failing.Store(true)
	step(5)
	joined.failing.Store(false)
	step(5)
	joined.failing.Store(true)
	step(5)
	if pages := firing(start, clock); pages[findingKey(joined.finding())] != 1 {
		t.Fatalf("a flap inside the stability window paged again: %v", pages)
	}
}
