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

	"sdo.dev/operator/apihistory"
	"sdo.dev/operator/kubeproxy"
)

// sealUpstream stands in for Kubernetes in memory: it answers every request it is sent and remembers each, with
// the Authorization it received.
type sealUpstream struct {
	mu   sync.Mutex
	seen []string
	auth []string
}

func (u *sealUpstream) paths() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.seen...)
}

func (u *sealUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	u.mu.Lock()
	u.seen = append(u.seen, r.Method+" "+r.URL.RequestURI())
	u.auth = append(u.auth, r.Header.Get("Authorization"))
	u.mu.Unlock()
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
		Body: io.NopCloser(strings.NewReader(`{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":"x"}}`))}, nil
}

func serveSealed(t *testing.T, config kubeproxy.Config) (http.Handler, *sealUpstream) {
	t.Helper()
	upstream := &sealUpstream{}
	address, _ := url.Parse("http://kubernetes.invalid")
	return kubeproxy.NewRecording(address, upstream, upstream, config), upstream
}

// sealedCall sends one request to the proxy, its path exactly as written (dot segments included).
func sealedCall(t *testing.T, proxy http.Handler, method, path, body string) (int, string) {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent")
	response := httptest.NewRecorder()
	proxy.ServeHTTP(response, request)
	var status struct{ Reason string }
	_ = json.Unmarshal(response.Body.Bytes(), &status)
	return response.Code, status.Reason
}

// sealedFindingsStores are the requests that read SDO's own stores in its control namespace ("sdo-control"): the
// controller's state, every request, result and execution ConfigMap, the operability report, the paging inbox,
// Events, Secrets, Jobs, worker and controller logs (each log line can carry a finding), node-proxied container logs
// and a cluster-wide ConfigMap read, which lists the control namespace's too.
var sealedFindingsStores = []struct{ method, path string }{
	{"GET", "/api/v1/namespaces/sdo-control/configmaps/sdo-controller-state"},
	{"GET", "/api/v1/namespaces/sdo-control/configmaps/sdo-operability"},
	{"GET", "/api/v1/namespaces/sdo-control/configmaps/sdo-external-incident"},
	{"GET", "/api/v1/namespaces/sdo-control/configmaps/incident-1-request"},
	{"GET", "/api/v1/namespaces/sdo-control/configmaps/incident-0-result"},
	{"GET", "/api/v1/namespaces/sdo-control/configmaps"},
	{"GET", "/api/v1/namespaces/sdo-control/configmaps?watch=true"},
	{"GET", "/api/v1/watch/namespaces/sdo-control/configmaps"},
	{"GET", "/api/v1/namespaces/sdo-control/events"},
	{"GET", "/apis/events.k8s.io/v1/namespaces/sdo-control/events"},
	{"GET", "/api/v1/namespaces/sdo-control/secrets"},
	{"GET", "/apis/batch/v1/namespaces/sdo-control/jobs"},
	{"GET", "/api/v1/namespaces/sdo-control/pods"},
	{"GET", "/api/v1/namespaces/sdo-control/pods/sdo-controller-0/log"},
	{"GET", "/api/v1/namespaces/sdo-control/pods/incident-1-abcde/log?container=agent"},
	{"GET", "/api/v1/namespaces/sdo-control/pods/sdo-controller-0/exec?command=cat&container=controller"},
	{"GET", "/api/v1/namespaces/sdo-control/services/sdo-sink:80/proxy/"},
	{"PATCH", "/api/v1/namespaces/sdo-control/configmaps/sdo-controller-state"},
	{"POST", "/api/v1/namespaces/sdo-control/serviceaccounts/sdo-responder/token"},
	{"GET", "/api/v1/nodes/node-1/proxy/containerLogs/sdo-control/sdo-controller-0/controller"},
	{"GET", "/api/v1/nodes/node-1/proxy/logs/pods/"},
	{"GET", "/api/v1/configmaps"},
	{"GET", "/api/v1/watch/configmaps"},
	{"GET", "/api/v1/configmaps?watch=1"},
	{"POST", "/api/v1/namespaces/app/serviceaccounts/default/token"},
	// Dot segments and empty segments never reach the namespace check unparsed.
	{"GET", "/api/v1/namespaces/app/configmaps/../../sdo-control/configmaps"},
	{"GET", "/api/v1/namespaces//sdo-control/configmaps"},
}

// A sealed proxy refuses every read of SDO's own stores, and never forwards one.
func TestSealedProxyRefusesEveryControlNamespaceStore(t *testing.T) {
	for _, recorded := range []bool{false, true} {
		config := kubeproxy.Config{Seal: kubeproxy.Seal{Namespace: "sdo-control", Result: "incident-1-result"}}
		var store *apihistory.Store
		var dir string
		if recorded {
			store, dir = openSealStore(t)
			config.Recorder = store
		}
		proxy, upstream := serveSealed(t, config)
		for _, call := range sealedFindingsStores {
			if status, reason := sealedCall(t, proxy, call.method, call.path, `{}`); status != http.StatusForbidden || reason != "Forbidden" {
				t.Errorf("%s %s = %d %q, want 403 Forbidden", call.method, call.path, status, reason)
			}
		}
		if seen := upstream.paths(); len(seen) != 0 {
			t.Fatalf("a sealed request reached Kubernetes: %v", seen)
		}
		if recorded {
			store.Close()
			history, err := apihistory.Read(dir)
			if err != nil {
				t.Fatal(err)
			}
			refused := 0
			for _, event := range history.Events {
				if event.Phase == "end" && event.Status == http.StatusForbidden && event.Omission == "sealed_namespace" {
					refused++
				}
			}
			// The store keeps no event whose names fail its identifier grammar (the dot-segment paths).
			want := 0
			for _, call := range sealedFindingsStores {
				if !strings.Contains(call.path, "..") && !strings.Contains(call.path, "//") {
					want++
				}
			}
			if refused != want {
				t.Fatalf("%d refusals recorded as sealed_namespace, want %d", refused, want)
			}
		}
	}
}

// What the agent investigates with still passes a sealed proxy: the application's own objects, logs and events,
// cluster-scoped objects, discovery, a cluster-wide Pod list, and Pod reads in the control namespace (a worker
// confirms that an earlier worker's Pod ended).
func TestSealedProxyForwardsTheApplicationAndDiscovery(t *testing.T) {
	proxy, upstream := serveSealed(t, kubeproxy.Config{Seal: kubeproxy.Seal{Namespace: "sdo-control", Result: "incident-1-result"}})
	allowed := []struct{ method, path string }{
		{"GET", "/api"},
		{"GET", "/apis/apps/v1"},
		{"GET", "/version"},
		{"GET", "/api/v1/namespaces/app/configmaps"},
		{"GET", "/api/v1/namespaces/app/configmaps/settings"},
		{"GET", "/api/v1/namespaces/app/events"},
		{"GET", "/api/v1/namespaces/app/pods/api-0/log"},
		{"GET", "/apis/apps/v1/namespaces/app/deployments/api"},
		{"PATCH", "/apis/apps/v1/namespaces/app/deployments/api"},
		{"GET", "/api/v1/nodes"},
		{"GET", "/api/v1/namespaces"},
		{"GET", "/api/v1/namespaces/sdo-control"},
		{"GET", "/api/v1/pods"},
		{"GET", "/api/v1/events"},
		{"GET", "/api/v1/namespaces/sdo-control/pods/incident-0-abcde"},
	}
	for _, call := range allowed {
		if status, _ := sealedCall(t, proxy, call.method, call.path, `{}`); status != http.StatusOK {
			t.Errorf("%s %s = %d, want it forwarded", call.method, call.path, status)
		}
	}
	if seen := upstream.paths(); len(seen) != len(allowed) {
		t.Fatalf("upstream saw %d requests, want %d: %v", len(seen), len(allowed), seen)
	}
}

// The worker publishes its own result through a sealed proxy: the create names that ConfigMap, and its get reads
// it back. They are SDO's worker answering, not an agent call: no record, no incident fence, no field manager, and
// a read-only scope still lets them through. Creating or reading any other ConfigMap there is refused.
func TestSealedProxyLetsTheWorkerPublishItsOwnResult(t *testing.T) {
	store, dir := openSealStore(t)
	gate, err := apihistory.PrepareMutationGate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	observation, err := gate.TryObserve()
	if err != nil || observation == nil {
		t.Fatal(err)
	}
	if err := observation.Seal(); err != nil { // the incident has ended: every agent write is now refused
		t.Fatal(err)
	}
	observation.Close()
	for _, readOnly := range []bool{false, true} {
		config := kubeproxy.Config{Recorder: store, Gate: gate, FieldManager: "sdo-responder", ReadOnly: readOnly,
			Seal: kubeproxy.Seal{Namespace: "sdo-control", Result: "incident-1-result"}}
		proxy, upstream := serveSealed(t, config)
		own := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"incident-1-result","namespace":"sdo-control"},"data":{"agent-result.json":"{}"}}`
		if status, _ := sealedCall(t, proxy, "POST", "/api/v1/namespaces/sdo-control/configmaps", own); status != http.StatusOK {
			t.Fatalf("read-only %v: creating the worker's own result = %d, want it forwarded", readOnly, status)
		}
		if status, _ := sealedCall(t, proxy, "GET", "/api/v1/namespaces/sdo-control/configmaps/incident-1-result", ""); status != http.StatusOK {
			t.Fatalf("read-only %v: reading the worker's own result back = %d", readOnly, status)
		}
		seen := upstream.paths()
		if len(seen) != 2 || strings.Contains(strings.Join(seen, " "), "fieldManager") {
			t.Fatalf("read-only %v: upstream saw %v, want the create and the get, no forced field manager", readOnly, seen)
		}
		if upstream.auth[0] != "" {
			t.Fatalf("the agent's Authorization header reached Kubernetes")
		}
		for _, body := range []string{
			`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"sdo-external-incident"}}`,
			`{"metadata":{"generateName":"incident-1-result"}}`,
			`not json`,
			`{"metadata":{"name":"incident-1-result"},"data":{"x":"` + strings.Repeat("y", 4<<20) + `"}}`,
		} {
			if status, _ := sealedCall(t, proxy, "POST", "/api/v1/namespaces/sdo-control/configmaps", body); status != http.StatusForbidden {
				t.Errorf("read-only %v: create %.60s = %d, want 403", readOnly, body, status)
			}
		}
		for _, other := range []string{"incident-0-result", "incident-1-request"} {
			if status, _ := sealedCall(t, proxy, "GET", "/api/v1/namespaces/sdo-control/configmaps/"+other, ""); status != http.StatusForbidden {
				t.Errorf("read-only %v: get %s = %d, want 403", readOnly, other, status)
			}
		}
		if status, _ := sealedCall(t, proxy, "PUT", "/api/v1/namespaces/sdo-control/configmaps/incident-1-result", own); status != http.StatusForbidden {
			t.Errorf("read-only %v: replacing the result = %d, want 403: only its create and get pass", readOnly, status)
		}
		if len(upstream.paths()) != 2 {
			t.Fatalf("read-only %v: a refused call reached Kubernetes: %v", readOnly, upstream.paths())
		}
	}
	store.Close()
	history, err := apihistory.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	refusedIDs := map[string]bool{}
	for _, event := range history.Events {
		if event.Phase == "end" && event.Status == http.StatusForbidden {
			refusedIDs[event.RequestID] = true
		}
	}
	for _, event := range history.Events {
		if !refusedIDs[event.RequestID] {
			t.Fatalf("the worker's own result call was recorded as an agent call: %+v", event)
		}
	}
}

// Without a seal (findings shown) the proxy forwards the control namespace exactly as before.
func TestUnsealedProxyForwardsTheControlNamespace(t *testing.T) {
	proxy, upstream := serveSealed(t, kubeproxy.Config{})
	for _, call := range sealedFindingsStores {
		if strings.Contains(call.path, "/exec") || strings.Contains(call.path, "..") || strings.Contains(call.path, "//") {
			continue
		}
		if status, _ := sealedCall(t, proxy, call.method, call.path, `{}`); status != http.StatusOK {
			t.Errorf("%s %s = %d, want it forwarded without a seal", call.method, call.path, status)
		}
	}
	if len(upstream.paths()) == 0 {
		t.Fatal("nothing was forwarded")
	}
}

func openSealStore(t *testing.T) (*apihistory.Store, string) {
	t.Helper()
	dir := t.TempDir() + "/history"
	if err := apihistory.BeginGeneration(dir); err != nil {
		t.Fatal(err)
	}
	store, err := apihistory.Open(dir, "incident", apihistory.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return store, dir
}
