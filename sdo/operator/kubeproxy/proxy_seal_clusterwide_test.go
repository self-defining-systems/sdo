package kubeproxy_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"

	"sdo.dev/operator/kubeproxy"
)

// eventsUpstream stands in for Kubernetes holding one application Event and one Event the notification sink wrote
// into SDO's control namespace. It applies the request's field selector the way the API server does.
type eventsUpstream struct {
	mu    sync.Mutex
	query []string
}

func (u *eventsUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	u.mu.Lock()
	u.query = append(u.query, r.URL.RawQuery)
	u.mu.Unlock()
	selector := fields.Everything()
	for _, raw := range r.URL.Query()["fieldSelector"] {
		parsed, err := fields.ParseSelector(raw)
		if err != nil {
			return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(err.Error())), Request: r}, nil
		}
		selector = fields.AndSelectors(selector, parsed)
	}
	list := corev1.EventList{TypeMeta: metav1.TypeMeta{Kind: "EventList", APIVersion: "v1"}}
	for _, event := range []corev1.Event{
		{ObjectMeta: metav1.ObjectMeta{Name: "api.1", Namespace: "app"}, Reason: "BackOff", Message: "Back-off restarting failed container"},
		{ObjectMeta: metav1.ObjectMeta{Name: "sdo-notify-1", Namespace: "sdo-control"}, Reason: "SDOAlertFiring",
			Message: "alert firing (incident inc-1 open): user test call-packages: synthetic scenario call-packages violates its SLO"},
	} {
		if selector.Matches(fields.Set{"metadata.namespace": event.Namespace, "metadata.name": event.Name}) {
			list.Items = append(list.Items, event)
		}
	}
	body, _ := json.Marshal(list)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
		Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

// With findings hidden, a cluster-wide read never returns the control namespace's objects: the Events the
// notification sink writes there carry finding text, and `kubectl get events -A` must not show them to the agent.
// The application's Events, and the agent's own selector, still come through.
func TestSealedProxyKeepsTheControlNamespaceOutOfClusterWideReads(t *testing.T) {
	for _, path := range []string{
		"/api/v1/events",
		"/api/v1/events?limit=500",
		"/api/v1/events?watch=true",
		"/api/v1/watch/events",
		"/apis/events.k8s.io/v1/events",
		"/api/v1/events?fieldSelector=" + url.QueryEscape("metadata.namespace=sdo-control"),
		"/api/v1/events?fieldSelector=" + url.QueryEscape("metadata.name=api.1") + "&fieldSelector=" + url.QueryEscape("metadata.namespace=sdo-control"),
		"/api/v1/configmaps",
		"/api/v1/watch/configmaps",
		"/api/v1/secrets",
		"/api/v1/pods",
		"/apis/batch/v1/jobs",
	} {
		upstream := &eventsUpstream{}
		address, _ := url.Parse("http://kubernetes.invalid")
		proxy := kubeproxy.NewRecording(address, upstream, upstream, kubeproxy.Config{Seal: kubeproxy.Seal{Namespace: "sdo-control", Result: "incident-1-result"}})
		request := httptest.NewRequest("GET", path, nil)
		request.Header.Set("Authorization", "Bearer agent")
		response := httptest.NewRecorder()
		proxy.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Errorf("GET %s = %d %s, want it forwarded", path, response.Code, response.Body.String())
			continue
		}
		if body := response.Body.String(); strings.Contains(body, "sdo-control") || strings.Contains(body, "alert joined") {
			t.Errorf("GET %s returned the control namespace's objects: %s", path, body)
		}
		if strings.HasPrefix(path, "/api/v1/events?limit") && !strings.Contains(response.Body.String(), "Back-off") {
			t.Errorf("GET %s lost the application's Events: %s", path, response.Body.String())
		}
	}
	// Unsealed (findings shown), the read is forwarded exactly as the agent wrote it.
	upstream := &eventsUpstream{}
	address, _ := url.Parse("http://kubernetes.invalid")
	proxy := kubeproxy.NewRecording(address, upstream, upstream, kubeproxy.Config{})
	proxy.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/events?limit=500", nil))
	if len(upstream.query) != 1 || upstream.query[0] != "limit=500" {
		t.Fatalf("an unsealed read was rewritten: %v", upstream.query)
	}
}

// Cluster-scoped reads are not narrowed: they have no namespace, and the API server refuses a namespace selector
// on them.
func TestSealedProxyLeavesClusterScopedReadsAlone(t *testing.T) {
	for _, path := range []string{"/api/v1/nodes", "/api/v1/namespaces", "/apis/storage.k8s.io/v1/storageclasses", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions"} {
		upstream := &eventsUpstream{}
		address, _ := url.Parse("http://kubernetes.invalid")
		proxy := kubeproxy.NewRecording(address, upstream, upstream, kubeproxy.Config{Seal: kubeproxy.Seal{Namespace: "sdo-control"}})
		proxy.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
		if len(upstream.query) != 1 || upstream.query[0] != "" {
			t.Errorf("GET %s was rewritten: %v", path, upstream.query)
		}
	}
}
