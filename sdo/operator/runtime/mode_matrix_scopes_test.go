package runtime

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/kubeproxy"
	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/operatorcli"
	"sdo.dev/operator/worker_registry/registrytest"
)

// matrixControlNamespace and matrixApplicationNamespace are the namespaces every matrix Job is launched for.
const (
	matrixControlNamespace     = "sdo-control"
	matrixApplicationNamespace = "app"
)

// matrixFindingsStores are the Kubernetes reads of SDO's own stores, each of which carries findings: the
// controller's state, task requests and results, the operability report, the paging inbox, the controller's and
// workers' logs and Events.
var matrixFindingsStores = []string{
	"/api/v1/namespaces/sdo-control/configmaps/" + controllerStateConfigMap,
	"/api/v1/namespaces/sdo-control/configmaps/sdo-operability",
	"/api/v1/namespaces/sdo-control/configmaps/sdo-external-incident",
	"/api/v1/namespaces/sdo-control/configmaps/inc-0-request",
	"/api/v1/namespaces/sdo-control/configmaps",
	"/api/v1/watch/namespaces/sdo-control/configmaps",
	"/api/v1/namespaces/sdo-control/pods/sdo-controller-0/log",
	"/api/v1/namespaces/sdo-control/events",
	"/api/v1/nodes/node-1/proxy/containerLogs/sdo-control/sdo-controller-0/controller",
}

// matrixClusterWideReads list every namespace, the control namespace's stores among them: the Events the
// notification sink writes there carry finding text.
var matrixClusterWideReads = []string{
	"/api/v1/events",
	"/apis/events.k8s.io/v1/events",
	"/api/v1/configmaps",
	"/api/v1/watch/configmaps",
}

// matrixInvestigationReads are reads the agent investigates with; every configuration forwards them.
var matrixInvestigationReads = []string{
	"/api/v1/namespaces/app/configmaps",
	"/api/v1/namespaces/app/pods/web-0/log",
	"/api/v1/namespaces/app/events",
	"/apis/apps/v1/namespaces/app/deployments/web",
	"/api/v1/nodes",
}

// Every configuration's responder Job, built through the dispatcher from the composition and enforced by the
// real api-proxy policy its sidecar is started with: hidden findings or playbooks off put every SDO store out of the
// agent's reach (the proxy refuses it, the agent holds no token to go around the proxy, the captures are masked, the
// environment names no state ConfigMap, past outcomes leave the checkout); shown findings keep today's access.
func TestModeMatrixKeepsFindingsStoresOutOfReach(t *testing.T) {
	for _, mode := range modeMatrix {
		t.Run(mode.name, func(t *testing.T) {
			policy := settings.Default()
			policy.Agent.Model = "synthetic"
			mode.edit(&policy)
			if err := policy.Validate(); err != nil {
				t.Fatalf("the matrix entry is not a valid settings file: %v", err)
			}
			composition := Compose(policy)
			// Expectations come from the settings file, never from the composition under test.
			// SDO's stores hold findings and learned playbooks' evidence: sealed when either is kept from the agent.
			sealed := policy.Response.Findings == settings.FindingsHidden || policy.Response.Playbooks == settings.PlaybooksNone

			if _, err := composition.AgentSeal(matrixApplicationNamespace, matrixApplicationNamespace); (err != nil) != sealed {
				t.Fatalf("a control namespace shared with the application: error %v, want one only when the stores are sealed", err)
			}
			job := matrixResponderJob(t, composition)
			pod := job.Spec.Template.Spec
			agent := pod.Containers[0]

			t.Run("the agent's Kubernetes API", func(t *testing.T) {
				proxy := matrixProxy(t, job)
				for _, path := range matrixFindingsStores {
					status := matrixGet(t, proxy, path)
					if sealed && status != http.StatusForbidden {
						t.Errorf("stores sealed, but the agent reads %s (%d)", path, status)
					}
					if !sealed && status != http.StatusOK {
						t.Errorf("stores open, but %s is refused (%d): today's access changed", path, status)
					}
				}
				// A cluster-wide read reaches Kubernetes either way; sealed, it excludes the control namespace.
				for _, path := range matrixClusterWideReads {
					response := httptest.NewRecorder()
					proxy.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
					narrowed := strings.Contains(response.Header().Get(matrixQueryHeader), "metadata.namespace!="+matrixControlNamespace)
					if response.Code != http.StatusOK || narrowed != sealed {
						t.Errorf("%s = %d, excludes the control namespace %v, want forwarded and excluding it %v", path, response.Code, narrowed, sealed)
					}
				}
				for _, path := range matrixInvestigationReads {
					if status := matrixGet(t, proxy, path); status != http.StatusOK {
						t.Errorf("the agent cannot investigate with %s (%d)", path, status)
					}
				}
			})

			t.Run("the Pod's token", func(t *testing.T) {
				agentHasToken := pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken
				if sealed && agentHasToken {
					t.Fatal("stores sealed, but the agent container holds the Pod's token and can go around the proxy")
				}
				if !sealed && pod.AutomountServiceAccountToken != nil {
					t.Fatal("stores open, but the Pod's token mount changed")
				}
			})

			t.Run("the session's captures", func(t *testing.T) {
				var captures *corev1.VolumeMount
				for i := range agent.VolumeMounts {
					if agent.VolumeMounts[i].MountPath == "/sdo/session/corpus" {
						captures = &agent.VolumeMounts[i]
					}
				}
				if captures == nil {
					t.Fatal("no mount stands at the session's captures")
				}
				if masked := captures.Name != "repository"; masked != sealed {
					t.Fatalf("captures masked %v, want %v (mount %+v)", masked, sealed, captures)
				}
			})

			t.Run("the environment", func(t *testing.T) {
				_, named := matrixEnvironment(agent)[ControllerStateEnvironment]
				if named == sealed {
					t.Fatalf("the agent environment names the controller's state ConfigMap: %v, want %v", named, !sealed)
				}
			})

			t.Run("the checkout", func(t *testing.T) {
				excluded := strings.Join(composition.View.CheckoutExclusions(), " ")
				for _, dir := range []string{layout.OutcomesDir, layout.CorpusDir} {
					if sealed && !strings.Contains(excluded, dir) {
						t.Fatalf("stores sealed, but %s stays in the checkout: %s", dir, excluded)
					}
				}
				if !sealed && strings.Contains(excluded, layout.OutcomesDir) {
					t.Fatalf("stores open, but outcomes leave the checkout: %s", excluded)
				}
			})
		})
	}
}

// matrixResponderJob launches the composition's responder Job through the dispatcher's executor and returns the
// Job it creates.
func matrixResponderJob(t *testing.T, composition Composition) *batchv1.Job {
	t.Helper()
	seal, err := composition.AgentSeal(matrixControlNamespace, matrixApplicationNamespace)
	if err != nil {
		t.Fatal(err)
	}
	mount := t.TempDir()
	registry := registrytest.BuiltIn(t)
	agentID, err := registry.AgentFor(&contracts.IncidentRequest{})
	if err != nil {
		t.Fatal(err)
	}
	request := IncidentRequest{IncidentID: "inc-1", Namespace: matrixApplicationNamespace, RepositoryWorktree: mount + "/proposals/inc-1",
		RepositoryBaseCommit: strings.Repeat("a", 40), ResponseDeadline: time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)}
	if err := os.MkdirAll(request.RepositoryWorktree, 0o755); err != nil {
		t.Fatal(err)
	}
	task, _, err := encodeIncidentAgentTask(request, registry, agentID, composition.View)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	var created *batchv1.Job
	stop := errors.New("captured")
	client.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, kruntime.Object, error) {
		created = action.(k8stesting.CreateAction).GetObject().(*batchv1.Job).DeepCopy()
		return true, nil, stop
	})
	dispatcher := KubernetesJobDispatcher{Client: client, Namespace: matrixControlNamespace, Registry: registry, AgentID: agentID,
		RepositoryPVC: "repo", RepositoryMountPath: mount, ServiceAccount: "sdo-responder", APIProxyImage: "operator",
		RequireMemorySnapshot: true, PollInterval: time.Millisecond, View: composition.View, Seal: seal}
	environment := map[string]string{"SDO_TOOLS_DIR": "/sdo/session/tools"}
	maps.Copy(environment, composition.AgentStateEnvironment(matrixControlNamespace))
	if _, err := dispatcher.agentExecutor(environment, "sessions/inc-1", "").Execute(context.Background(), task); !errors.Is(err, stop) {
		t.Fatalf("launching the responder Job: %v", err)
	}
	if created == nil {
		t.Fatal("no Job was created")
	}
	return created
}

// matrixKubernetes stands in for Kubernetes in memory: it answers every request, echoing the query it received in
// matrixQueryHeader.
type matrixKubernetes struct{}

const matrixQueryHeader = "X-Matrix-Query"

func (matrixKubernetes) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	query, _ := url.QueryUnescape(r.URL.RawQuery)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}, matrixQueryHeader: {query}}, Request: r,
		Body: io.NopCloser(strings.NewReader(`{"kind":"Status","apiVersion":"v1"}`))}, nil
}

// matrixProxy is the api-proxy policy the Job's sidecar is started with, in front of the Kubernetes stand-in.
func matrixProxy(t *testing.T, job *batchv1.Job) http.Handler {
	t.Helper()
	var command []string
	for _, container := range job.Spec.Template.Spec.InitContainers {
		if container.Name == "kube-api-history" {
			command = container.Command
		}
	}
	if len(command) < 2 || command[1] != "api-proxy" {
		t.Fatalf("the Job's proxy sidecar runs %v, want api-proxy", command)
	}
	policy, err := operatorcli.APIProxyPolicy(command[2:])
	if err != nil {
		t.Fatal(err)
	}
	address, _ := url.Parse("http://kubernetes.invalid")
	return kubeproxy.NewRecording(address, matrixKubernetes{}, matrixKubernetes{}, policy)
}

func matrixGet(t *testing.T, proxy http.Handler, path string) int {
	t.Helper()
	response := httptest.NewRecorder()
	proxy.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response.Code
}

func matrixEnvironment(container corev1.Container) map[string]string {
	environment := map[string]string{}
	for _, variable := range container.Env {
		environment[variable.Name] = variable.Value
	}
	return environment
}
