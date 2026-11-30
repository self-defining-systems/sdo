package sinks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/notify"
)

// handlerDoer serves requests in memory through an http.Handler.
type handlerDoer struct{ handler http.Handler }

func (d handlerDoer) Do(request *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	d.handler.ServeHTTP(recorder, request)
	return recorder.Result(), nil
}

func sample() notify.Event {
	at := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	first := at.Add(-20 * time.Second)
	return notify.Event{
		Schema: notify.Schema, ID: "n1", Kind: notify.Firing, Status: notify.StatusFiring, IncidentID: "inc-1",
		Namespace: "app", At: at, DetectedAt: at.Add(-time.Minute), Summary: "alert firing (incident inc-1 open): checkout failing",
		Alerts:       []notify.Alert{{Key: "k", Detector: "d", Rule: "r", Description: "checkout failing", Journey: "checkout", FirstFailureAt: &first}},
		IncidentPage: "app-sdo/sdo-controller-state",
	}
}

func TestWebhookPostsTheNotificationAsJSONWithTheBearerToken(t *testing.T) {
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got notify.Event
	var auth, contentType, method string
	hook := Webhook{URL: "http://inbox.example/", TokenFile: token, Client: handlerDoer{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, auth, contentType = r.Method, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("body is not JSON: %v", err)
		}
	})}}
	if err := hook.Deliver(context.Background(), sample()); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost || auth != "Bearer s3cret" || contentType != "application/json" {
		t.Fatalf("request: method=%s auth=%q content-type=%q", method, auth, contentType)
	}
	if got.ID != "n1" || got.Status != "firing" || got.Alerts[0].Journey != "checkout" || got.IncidentPage == "" {
		t.Fatalf("payload = %+v", got)
	}
}

func TestWebhookClassifiesAnswers(t *testing.T) {
	for code, want := range map[int]string{200: "ok", 202: "ok", 500: "retry", 503: "retry", 429: "retry", 408: "retry", 400: "permanent", 401: "permanent", 404: "permanent"} {
		hook := Webhook{URL: "http://inbox.example/", Client: handlerDoer{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })}}
		err := hook.Deliver(context.Background(), sample())
		got := "ok"
		if err != nil {
			got = "retry"
			if notify.IsPermanent(err) {
				got = "permanent"
			}
		}
		if got != want {
			t.Errorf("HTTP %d: %s, want %s (%v)", code, got, want, err)
		}
	}
	missing := Webhook{URL: "http://inbox.example/", TokenFile: filepath.Join(t.TempDir(), "absent"), Client: handlerDoer{http.NotFoundHandler()}}
	if err := missing.Deliver(context.Background(), sample()); err == nil || notify.IsPermanent(err) {
		t.Fatalf("an unreadable token file is a retried failure (the Secret may still mount), got %v", err)
	}
}

// The Event name derives from the notification ID, so a repeated delivery is
// one Event, and a resolved notification is a Normal Event.
func TestKubeEventsWritesOneEventPerNotification(t *testing.T) {
	client := fake.NewSimpleClientset()
	sink := KubeEvents{Client: client, Namespace: "app-sdo"}
	event := sample()
	for range 2 {
		if err := sink.Deliver(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}
	closed := sample()
	closed.ID, closed.Kind, closed.Status, closed.Summary = "n2", notify.Closed, notify.StatusInfo, "incident inc-1 recovered"
	if err := sink.Deliver(context.Background(), closed); err != nil {
		t.Fatal(err)
	}
	list, err := client.CoreV1().Events("app-sdo").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("events = %d, want 2", len(list.Items))
	}
	reasons := map[string]string{}
	for _, item := range list.Items {
		reasons[item.Reason] = item.Type
		if item.InvolvedObject.Kind != "ConfigMap" || item.InvolvedObject.Name != StateConfigMap || item.Annotations["sdo.dev/incident-id"] != "inc-1" {
			t.Errorf("event %s: involved=%+v annotations=%v", item.Name, item.InvolvedObject, item.Annotations)
		}
	}
	if reasons["SDOAlertFiring"] != "Warning" || reasons["SDOIncidentClosed"] != "Normal" {
		t.Fatalf("reasons and types = %v", reasons)
	}
}

func TestFromSettingsSelectsTheConfiguredRoutes(t *testing.T) {
	client := fake.NewSimpleClientset()
	cfg := settings.Default().Notify
	routes, err := build(notify.Target{Settings: cfg, Client: client, ControlNamespace: "app-sdo"}, handlerDoer{http.NotFoundHandler()})
	if err != nil || len(routes) != 1 || routes[0].Deliverer.Name() != "kubernetes-event" {
		t.Fatalf("defaults must select Events only: %v %v", routes, err)
	}
	cfg.Events, cfg.WebhookURL, cfg.WebhookAttempts, cfg.WebhookTimeout = false, "https://hooks.example/sdo", 3, settings.Duration(2*time.Second)
	routes, err = build(notify.Target{Settings: cfg, Client: client, ControlNamespace: "app-sdo"}, handlerDoer{http.NotFoundHandler()})
	if err != nil || len(routes) != 1 || routes[0].Deliverer.Name() != "webhook" || routes[0].Policy.Attempts != 3 || routes[0].Policy.Timeout != 2*time.Second {
		t.Fatalf("a webhook URL with events off must select the webhook only: %+v %v", routes, err)
	}
}
