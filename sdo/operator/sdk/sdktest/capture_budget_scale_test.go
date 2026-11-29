package sdktest_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"sdo.dev/operator/sdk/sdktest"
	"sdo.dev/operator/sdk/traffic"
)

// syntheticApp builds a namespace the size of a large microservice app: n
// Deployments, each with one Pod and one Service carrying a realistic amount of
// environment, labels and status. Nothing here is captured cluster data.
func syntheticApp(n int) sdktest.Snapshot {
	s := sdktest.Snapshot{NamespaceName: "app", ObjectSnapshotVersion: 1}
	// A live capture always carries the cluster's Nodes.
	s.NodeList = []corev1.Node{{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Node"}, ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}}
	for i := range n {
		name := fmt.Sprintf("svc-%02d", i)
		labels := map[string]string{"app": name, "tier": "backend", "part-of": "synthetic"}
		var env []corev1.EnvVar
		for e := range 40 {
			env = append(env, corev1.EnvVar{Name: fmt.Sprintf("SETTING_%02d", e), Value: strings.Repeat("v", 40)})
		}
		container := corev1.Container{
			Name: name, Image: "registry.example/" + name + ":1.0", Env: env,
			Ports: []corev1.ContainerPort{{ContainerPort: 8080}},
			Args:  []string{"-Xmx512m", "-Dserver.port=8080", "-jar", "/app/" + name + ".jar"},
		}
		replicas := int32(1)
		s.DeploymentList = append(s.DeploymentList, appsv1.Deployment{
			TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "app", Labels: labels},
			Spec: appsv1.DeploymentSpec{Replicas: &replicas, Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{Containers: []corev1.Container{container}}}},
			Status: appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
		})
		s.PodList = append(s.PodList, corev1.Pod{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
			ObjectMeta: metav1.ObjectMeta{Name: name + "-abc12", Namespace: "app", Labels: labels},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{container}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
				Name: name, Ready: true, Image: container.Image, ImageID: "registry.example/" + name + "@sha256:" + strings.Repeat("0", 64)}}},
		})
		s.ServiceList = append(s.ServiceList, corev1.Service{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "app", Labels: labels},
			Spec:       corev1.ServiceSpec{Selector: labels, Ports: []corev1.ServicePort{{Port: 8080}}},
		})
	}
	return s
}

// syntheticWindow is a probe window over many user operations, each with a
// sample history, sized like a large app's user-test traffic window.
func syntheticWindow(name string, links int) traffic.Window {
	w := traffic.Window{Workload: traffic.Workload{Name: name}}
	for l := range links {
		link := traffic.LinkObservations{Link: traffic.Link{From: fmt.Sprintf("svc-%02d", l), To: fmt.Sprintf("svc-%02d", l+1), Port: 8080}, Qualified: true}
		for i := range 64 {
			link.Samples = append(link.Samples, traffic.LinkSample{
				At: time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC), Duration: 5 * time.Millisecond, OK: true, Status: "200",
			})
		}
		w.Links = append(w.Links, link)
	}
	return w
}

func encoded(t *testing.T, s sdktest.Snapshot) []byte {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A large app's capture fits without dropping anything: every detector reading
// a traffic window records the whole window again, and the snapshot already
// holds that window, so those readings carry no information and are not kept.
// This is the large-app closure that never closed: about 50 Pods,
// Deployments and Services plus repeated window readings exceeded 4 MiB.
func TestCaptureOfLargeAppFitsWithoutTrimming(t *testing.T) {
	source := syntheticApp(50)
	window := syntheticWindow("probe-call", 64)
	source.Traffic = map[string]traffic.Window{"probe-call": window}
	reply, err := json.Marshal(struct {
		Result    traffic.Window `json:"result"`
		Available bool           `json:"available"`
	}{window, true})
	if err != nil {
		t.Fatal(err)
	}
	arguments, _ := json.Marshal([]any{"probe-call"})
	reading := sdktest.PrimitiveCall{Method: "TrafficWindow", Arguments: arguments, Result: reply}
	for len(encoded(t, source)) <= 2*sdktest.MaxCapturedSnapshotBytes {
		source.Readings = append(source.Readings, reading)
	}
	other, _ := json.Marshal([]any{"default", "svc-00-abc12"})
	source.Readings = append(source.Readings, sdktest.PrimitiveCall{Method: "Logs", Arguments: other, Result: json.RawMessage(`{"lines":["ok"]}`)})

	snapshot, err := sdktest.CaptureSnapshot(source, "app")
	if err != nil {
		t.Fatalf("a large app's capture must not fail: %v", err)
	}
	raw := encoded(t, snapshot)
	if len(raw) > sdktest.MaxCapturedSnapshotBytes {
		t.Fatalf("snapshot is %d bytes, over the %d budget", len(raw), sdktest.MaxCapturedSnapshotBytes)
	}
	if len(snapshot.TrimmedObjects) != 0 {
		t.Fatalf("trimmed %v: a fitting capture drops nothing", snapshot.TrimmedObjects)
	}
	if len(snapshot.Pods()) != 50 || len(snapshot.Deployments()) != 50 || len(snapshot.Services()) != 50 {
		t.Fatalf("pods=%d deployments=%d services=%d, want 50 each", len(snapshot.Pods()), len(snapshot.Deployments()), len(snapshot.Services()))
	}
	if len(snapshot.Readings) != 1 || snapshot.Readings[0].Method != "Logs" {
		t.Fatalf("readings = %d, want only the read the snapshot cannot answer", len(snapshot.Readings))
	}
	var loaded sdktest.Snapshot
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	replay := &sdktest.ReplayReadView{Snapshot: loaded, Calls: loaded.Readings}
	for range 3 {
		got, ok := replay.TrafficWindow("probe-call")
		if !ok || len(got.Links) != len(window.Links) {
			t.Fatalf("replayed window ok=%v links=%d, want the captured window on every read", ok, len(got.Links))
		}
	}
}

// A reading the snapshot cannot answer the same way stays: an unavailable
// reply for a window the snapshot lacks, and a transport-limited reply, which
// takes precedence over the snapshot in replay.
func TestCaptureKeepsReadingsTheSnapshotCannotAnswer(t *testing.T) {
	source := syntheticApp(1)
	source.Traffic = map[string]traffic.Window{"probe-call": syntheticWindow("probe-call", 1)}
	missing, _ := json.Marshal([]any{"probe-write"})
	limited, _ := json.Marshal([]any{"probe-call"})
	source.Readings = []sdktest.PrimitiveCall{
		{Method: "TrafficWindow", Arguments: missing, Result: json.RawMessage(`{"result":{},"available":false}`)},
		{Method: "TrafficWindow", Arguments: limited, Result: json.RawMessage(`null`), Error: "read reply limit", ErrorClass: "unavailable"},
	}
	snapshot, err := sdktest.CaptureSnapshot(source, "app")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Readings) != 2 {
		t.Fatalf("readings = %+v, want both kept", snapshot.Readings)
	}
}

// When even the objects detectors read most exceed the budget, the capture
// still fits: it drops the largest of them and records each drop by kind, so
// replay reports an evidence gap instead of the closure failing forever.
func TestCaptureOverBudgetProtectedKindsDegradesWithRecordedGap(t *testing.T) {
	source := syntheticApp(3)
	blob := strings.Repeat("x", 1<<20)
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
		source.PodList = append(source.PodList, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "app", Labels: map[string]string{"blob": blob}}})
	}
	snapshot, err := sdktest.CaptureSnapshot(source, "app")
	if err != nil {
		t.Fatalf("capture must degrade, not fail: %v", err)
	}
	if size := len(encoded(t, snapshot)); size > sdktest.MaxCapturedSnapshotBytes {
		t.Fatalf("snapshot is %d bytes, over the %d budget", size, sdktest.MaxCapturedSnapshotBytes)
	}
	if got := snapshot.TrimmedObjects["Pod"]; got == 0 || got+len(snapshot.Pods()) != len(source.PodList) {
		t.Fatalf("trimmed %v with %d pods kept of %d", snapshot.TrimmedObjects, len(snapshot.Pods()), len(source.PodList))
	}
	if len(snapshot.Deployments()) != 3 || len(snapshot.Services()) != 3 {
		t.Fatal("only what the budget needed was dropped")
	}
	for _, kind := range snapshot.CompleteKindList {
		if kind.Kind == "Pod" {
			t.Fatal("a kind with dropped objects is no longer listed completely")
		}
	}
}

// Observations the snapshot itself freezes (traffic windows here) are dropped
// last, largest first, and recorded under their read method.
func TestCaptureOverBudgetObservationsDegradesWithRecordedGap(t *testing.T) {
	source := syntheticApp(1)
	source.Traffic = map[string]traffic.Window{}
	for i := range 6 {
		source.Traffic[fmt.Sprintf("probe-%d", i)] = syntheticWindow("probe", 250)
	}
	if len(encoded(t, source)) <= sdktest.MaxCapturedSnapshotBytes {
		t.Fatal("fixture must exceed the budget")
	}
	snapshot, err := sdktest.CaptureSnapshot(source, "app")
	if err != nil {
		t.Fatalf("capture must degrade, not fail: %v", err)
	}
	if size := len(encoded(t, snapshot)); size > sdktest.MaxCapturedSnapshotBytes {
		t.Fatalf("snapshot is %d bytes, over the %d budget", size, sdktest.MaxCapturedSnapshotBytes)
	}
	if got := snapshot.TrimmedObjects[sdktest.ReadTrimPrefix+"TrafficWindow"]; got == 0 || got+len(snapshot.Traffic) != 6 {
		t.Fatalf("trimmed %v with %d windows kept", snapshot.TrimmedObjects, len(snapshot.Traffic))
	}
	if len(snapshot.Pods()) != 1 || len(snapshot.Deployments()) != 1 {
		t.Fatal("objects stay while observations alone are over budget")
	}
}

// A snapshot with Nodes stores each namespaced object once: Nodes are
// cluster-scoped, so they never forced the whole snapshot into the form that
// writes every object twice (in Objects and in its typed list).
func TestCaptureWithNodesStoresEachObjectOnce(t *testing.T) {
	snapshot, err := sdktest.CaptureSnapshot(syntheticApp(5), "app")
	if err != nil {
		t.Fatal(err)
	}
	raw := encoded(t, snapshot)
	var form map[string]json.RawMessage
	if err := json.Unmarshal(raw, &form); err != nil {
		t.Fatal(err)
	}
	if _, typed := form["pods"]; typed {
		t.Fatal("pods are written twice: in objects and in the typed list")
	}
	var loaded sdktest.Snapshot
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	if len(loaded.Pods()) != 5 || len(loaded.Deployments()) != 5 || len(loaded.Nodes()) != 1 {
		t.Fatalf("loaded pods=%d deployments=%d nodes=%d", len(loaded.Pods()), len(loaded.Deployments()), len(loaded.Nodes()))
	}
	again, err := json.Marshal(loaded)
	if err != nil || string(again) != string(raw) {
		t.Fatalf("the stored form must round-trip byte for byte (err %v)", err)
	}
}

// Dropping every trimmable object is tried, and re-measured, before any
// protected object goes; a pass never drops more than the excess needs.
func TestCaptureTrimsProtectedKindsOnlyAfterTrimmableOnesProveInsufficient(t *testing.T) {
	source := syntheticApp(1)
	pod := strings.Repeat("p", 60<<10)
	for i := range 70 {
		source.PodList = append(source.PodList, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("big-%02d", i), Namespace: "app", Labels: map[string]string{"blob": pod}}})
	}
	config := strings.Repeat("c", 30<<10)
	for i := range 40 {
		source.ConfigMapList = append(source.ConfigMapList, corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("cfg-%02d", i), Namespace: "app", Labels: map[string]string{"blob": config}}})
	}
	snapshot, err := sdktest.CaptureSnapshot(source, "app")
	if err != nil {
		t.Fatal(err)
	}
	size := len(encoded(t, snapshot))
	if size > sdktest.MaxCapturedSnapshotBytes {
		t.Fatalf("snapshot is %d bytes, over the budget", size)
	}
	if snapshot.TrimmedObjects["ConfigMap"] != 40 || snapshot.TrimmedObjects["Pod"] == 0 {
		t.Fatalf("trimmed %v: every ConfigMap goes before any Pod, and this fixture needs both", snapshot.TrimmedObjects)
	}
	// About 61 KB per dropped Pod: the result stays within a few Pods of the budget.
	if size < sdktest.MaxCapturedSnapshotBytes-4*(61<<10) {
		t.Fatalf("snapshot is %d bytes after dropping %d Pods: far more than the budget needed", size, snapshot.TrimmedObjects["Pod"])
	}
}

// A frozen observation stored under an empty key is dropped like any other.
func TestCaptureTrimsObservationWithEmptyKey(t *testing.T) {
	source := syntheticApp(1)
	source.Traffic = map[string]traffic.Window{"": syntheticWindow("", 1000), "x": syntheticWindow("x", 600)}
	snapshot, err := sdktest.CaptureSnapshot(source, "app")
	if err != nil {
		t.Fatalf("capture must degrade, not fail: %v", err)
	}
	if _, kept := snapshot.Traffic[""]; kept {
		t.Fatalf("the largest window, under the empty key, must be the one dropped (trimmed %v)", snapshot.TrimmedObjects)
	}
}

// The live path: a recording view keeps one reading per detector read of a
// window. The capture freezes the window once and keeps none of the copies.
func TestCaptureFromRecordingViewKeepsOneCopyOfEachWindow(t *testing.T) {
	source := syntheticApp(50)
	source.Traffic = map[string]traffic.Window{"probe-call": syntheticWindow("probe-call", 64)}
	recorder := &sdktest.RecordingReadView{ReadView: &sdktest.ReplayReadView{Snapshot: source}}
	for range 40 {
		if _, ok := recorder.TrafficWindow("probe-call"); !ok {
			t.Fatal("fixture window unavailable")
		}
	}
	snapshot, err := sdktest.CaptureSnapshot(recorder, "app")
	if err != nil {
		t.Fatalf("a large app's capture must not fail: %v", err)
	}
	if size := len(encoded(t, snapshot)); size > sdktest.MaxCapturedSnapshotBytes || len(snapshot.TrimmedObjects) != 0 {
		t.Fatalf("snapshot is %d bytes, trimmed %v", size, snapshot.TrimmedObjects)
	}
	if len(snapshot.Readings) != 0 || len(snapshot.Traffic["probe-call"].Links) != 64 {
		t.Fatalf("readings = %d, window links = %d", len(snapshot.Readings), len(snapshot.Traffic["probe-call"].Links))
	}
}

// Recapturing a captured snapshot (the healthy baseline does) keeps its gaps.
func TestRecaptureKeepsRecordedGaps(t *testing.T) {
	source := syntheticApp(1)
	source.TrimmedObjects = map[string]int{"Pod": 2, sdktest.ReadTrimPrefix + "TrafficWindow": 1}
	snapshot, err := sdktest.CaptureSnapshot(source, "app")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.TrimmedObjects["Pod"] != 2 || snapshot.TrimmedObjects[sdktest.ReadTrimPrefix+"TrafficWindow"] != 1 {
		t.Fatalf("trimmed %v, want the original's gaps", snapshot.TrimmedObjects)
	}
}
