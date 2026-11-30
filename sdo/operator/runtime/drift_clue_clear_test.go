package runtime

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
	"sdo.dev/operator/sdk/sdktest"
)

// sourceWorld answers every source comparison from the live replicas of one
// Deployment whose accepted source declares replicas 1.
type sourceWorld struct {
	*sdktest.ReplayReadView
	replicas *int32
	calls    *int
}

func (w sourceWorld) DiffAgainstSource(sdk.ObjectRef) (program.Diff, error) {
	*w.calls++
	accepted, _ := json.Marshal(map[string]any{"spec": map[string]any{"replicas": 1}})
	observed, _ := json.Marshal(map[string]any{"spec": map[string]any{"replicas": *w.replicas}})
	return program.Diff{Changed: *w.replicas != 1, Text: sdk.SourceComparisonText(accepted, observed)}, nil
}

func scaledDeployment(replicas int32) *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app", ManagedFields: []metav1.ManagedFieldsEntry{{Manager: sdk.DeployerFieldManager, Operation: metav1.ManagedFieldsOperationApply, FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:replicas":{}}}`)}}}}, Spec: appsv1.DeploymentSpec{Replicas: &replicas}}
}

type driftClueWorld struct {
	c        *Controller
	queue    *requeueingChanges
	replicas int32
	calls    int
	start    time.Time
}

func newDriftClueWorld(t *testing.T, start time.Time) *driftClueWorld {
	t.Helper()
	w := &driftClueWorld{start: start, replicas: 1, queue: &requeueingChanges{}}
	config := testControllerConfig()
	config.Namespace = "app"
	c, err := NewController(config, nil, staticProvider{snapshot: sdktest.Snapshot{NamespaceName: "app"}}, &recordingDispatcher{requests: make(chan IncidentRequest, 1)}, start)
	if err != nil {
		t.Fatal(err)
	}
	c.ConfigureDrift(DriftControllerConfig{Events: w.queue, View: func(s sdk.DetectionContext) program.ReadView {
		return sourceWorld{ReplayReadView: &sdktest.ReplayReadView{Snapshot: s.(sdktest.Snapshot)}, replicas: &w.replicas, calls: &w.calls}
	}})
	w.c = c
	return w
}

// scale writes the live replicas and, when observed, delivers the change.
func (w *driftClueWorld) scale(t *testing.T, replicas int32, observed bool) {
	t.Helper()
	old := w.replicas
	w.replicas = replicas
	if observed {
		w.queue.pending = append(w.queue.pending, objectChange(t, scaledDeployment(old), scaledDeployment(replicas), "apps/v1", "Deployment"))
	}
}

// unrelated delivers a change that is not drift, so a step takes a snapshot.
func (w *driftClueWorld) unrelated(t *testing.T) {
	t.Helper()
	other := driftService(8080)
	other.Name = "other"
	w.queue.pending = append(w.queue.pending, ObjectChange{Initial: true, New: objectChange(t, nil, other, "v1", "Service").New})
}

func (w *driftClueWorld) stepAt(t *testing.T, elapsed time.Duration) {
	t.Helper()
	if err := w.c.StepEvents(context.Background(), w.start.Add(elapsed), nil); err != nil {
		t.Fatal(err)
	}
}

func activeDriftClues(c *Controller) []FindingState {
	var active []FindingState
	for _, state := range c.tracker.Snapshot() {
		if state.DetectorID == "drift.unexplained" && state.Active {
			active = append(active, state)
		}
	}
	return active
}

// An unexplained-drift clue raised by a live drift event clears once the live
// object's drifted fields match accepted source again, with no incident open:
// the restoring write itself clears it.
func TestEventDriftClueClearsWhenTheObjectReturnsToAcceptedSource(t *testing.T) {
	w := newDriftClueWorld(t, time.Unix(1000, 0))
	w.scale(t, 0, true)
	w.stepAt(t, 0)
	if got := activeDriftClues(w.c); len(got) != 1 || got[0].Finding.PrimaryResource.Name != "web" {
		t.Fatalf("after scaling to 0, active drift clues = %+v, want one on web", got)
	}
	w.stepAt(t, 10*time.Second)
	if got := activeDriftClues(w.c); len(got) != 1 {
		t.Fatalf("a still-drifted object cleared its clue: %+v", got)
	}
	w.scale(t, 1, true)
	w.stepAt(t, 20*time.Second)
	if got := activeDriftClues(w.c); len(got) != 0 {
		t.Fatalf("after scaling back to the accepted 1, active drift clues = %+v, want none", got)
	}
	state := w.c.tracker.Snapshot()
	for _, s := range state {
		if s.DetectorID == "drift.unexplained" && s.Clears != 1 {
			t.Fatalf("clears = %d, want 1", s.Clears)
		}
	}
}

// A restore the controller never saw as a change (it happened while the
// controller was down, or the watch dropped it) still clears the clue on a
// bounded recheck, including after a restart restored the active clue.
func TestDriftClueClearsOnRecheckWithoutARestoringChange(t *testing.T) {
	w := newDriftClueWorld(t, time.Unix(1000, 0))
	w.scale(t, 0, true)
	w.stepAt(t, 0)
	if len(activeDriftClues(w.c)) != 1 {
		t.Fatal("drift clue did not activate")
	}
	state, err := w.c.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	restarted := newDriftClueWorld(t, time.Unix(1000, 0))
	restarted.replicas = 1
	if err := restarted.c.RestoreState(state); err != nil {
		t.Fatal(err)
	}
	if len(activeDriftClues(restarted.c)) != 1 {
		t.Fatal("restart lost the active clue")
	}
	restarted.unrelated(t)
	restarted.stepAt(t, time.Minute)
	if got := activeDriftClues(restarted.c); len(got) != 0 {
		t.Fatalf("restored object still has active drift clues after a restart: %+v", got)
	}
}

// The recheck is bounded: a clue on an object that stays drifted is compared
// with accepted source at most once per recheck interval when nothing about
// the object changed, not on every step.
func TestDriftClueRecheckIsBounded(t *testing.T) {
	w := newDriftClueWorld(t, time.Unix(1000, 0))
	w.scale(t, 0, true)
	w.stepAt(t, 0)
	before := w.calls
	for second := 1; second < int(driftClueRecheck/time.Second); second++ {
		w.unrelated(t)
		w.stepAt(t, time.Duration(second)*time.Second)
	}
	if w.calls != before {
		t.Fatalf("source compared %d times within one recheck interval, want 0", w.calls-before)
	}
	w.unrelated(t)
	w.stepAt(t, driftClueRecheck+time.Second)
	if w.calls != before+1 {
		t.Fatalf("source compared %d times after the interval, want 1", w.calls-before)
	}
	if len(activeDriftClues(w.c)) != 1 {
		t.Fatal("a still-drifted object cleared its clue")
	}
}
