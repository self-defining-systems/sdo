package worker_registry

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
)

func launchedSealed(t *testing.T, message proto.Message, seal ControlSeal, corpus bool) *batchv1.Job {
	t.Helper()
	request, err := anypb.New(message)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset()
	executor := KubernetesExecutor{Client: client, Namespace: "sdo-control", RepositoryPVC: "repo", RepositoryMountPath: t.TempDir(),
		SessionPVCSubPath: "sessions/s1", APIProxyImage: "operator-image", ServiceAccount: "sdo-responder", Seal: seal, CapturedCorpusReadOnly: corpus}
	task := &contracts.AgentTask{TaskId: "task-1", Request: request, Workspace: &contracts.ProposalWorkspace{CheckoutPath: "/work", BaseCommit: "abc"}}
	if err := executor.ensureJob(context.Background(), task, &contracts.KubernetesJobLaunch{Image: "worker"}, "job-1", requestSource{ConfigMap: "job-1-request"}, "job-1-result", ""); err != nil {
		t.Fatal(err)
	}
	job, err := client.BatchV1().Jobs("sdo-control").Get(context.Background(), "job-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func tokenMounted(container corev1.Container, pod corev1.PodSpec) bool {
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		return true
	}
	return slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.MountPath == serviceAccountMountPath
	})
}

func mountAt(container corev1.Container, path string) *corev1.VolumeMount {
	for i := range container.VolumeMounts {
		if container.VolumeMounts[i].MountPath == path {
			return &container.VolumeMounts[i]
		}
	}
	return nil
}

// A sealed Job (response.findings hidden) reaches Kubernetes only through its proxy: the agent container holds no
// service-account token, so no client can go around the proxy, and only the proxy sidecar is given one. The proxy
// seals SDO's control namespace and lets the worker publish its own result.
func TestASealedJobGivesTheTokenOnlyToItsProxy(t *testing.T) {
	for name, message := range map[string]proto.Message{
		"responder":  &contracts.IncidentRequest{IncidentId: "inc-1"},
		"reflection": &contracts.ReflectionRequest{},
	} {
		t.Run(name, func(t *testing.T) {
			job := launchedSealed(t, message, ControlSeal{Namespace: "sdo-control"}, true)
			pod := job.Spec.Template.Spec
			if tokenMounted(pod.Containers[0], pod) {
				t.Fatal("the agent container holds the Pod's service-account token: a client can bypass the sealed proxy")
			}
			side := sidecar(job)
			if !tokenMounted(*side, pod) {
				t.Fatal("the proxy sidecar has no service-account token to reach Kubernetes with")
			}
			command := side.Command
			if i := slices.Index(command, "--seal-namespace"); i < 0 || command[i+1] != "sdo-control" {
				t.Fatalf("sidecar command %v does not seal the control namespace", command)
			}
			if i := slices.Index(command, "--seal-result"); i < 0 || command[i+1] != "job-1-result" {
				t.Fatalf("sidecar command %v does not name the worker's own result", command)
			}
			for _, container := range pod.InitContainers {
				if container.Name != side.Name && tokenMounted(container, pod) {
					t.Fatalf("init container %s holds the token", container.Name)
				}
			}
		})
	}
}

// A sealed responder Job does not see the incident's controller captures (the snapshot SDO's findings chose and
// each join's alerts): an empty read-only directory stands over them inside the session mount.
func TestASealedResponderDoesNotSeeTheControllerCaptures(t *testing.T) {
	job := launchedSealed(t, &contracts.IncidentRequest{IncidentId: "inc-1"}, ControlSeal{Namespace: "sdo-control"}, true)
	agent := job.Spec.Template.Spec.Containers[0]
	mount := mountAt(agent, "/sdo/session/corpus")
	if mount == nil || !mount.ReadOnly {
		t.Fatalf("no read-only mask over the captures: %+v", mount)
	}
	for _, volume := range job.Spec.Template.Spec.Volumes {
		if volume.Name == mount.Name && volume.EmptyDir == nil {
			t.Fatalf("the captures mount is %+v, want an empty directory", volume)
		}
	}
	// The closing turn replays its playbook against the incident's captures (the broker's own check): it keeps them.
	reflection := launchedSealed(t, &contracts.ReflectionRequest{}, ControlSeal{Namespace: "sdo-control"}, true)
	if m := mountAt(reflection.Spec.Template.Spec.Containers[0], "/sdo/session/corpus"); m == nil || m.Name != "repository" {
		t.Fatalf("the closing turn lost the incident's captures: %+v", m)
	}
}

// Unsealed (findings shown), the Job is exactly today's: the agent keeps the Pod token and the captures, and the
// proxy seals nothing.
func TestAnUnsealedJobIsUnchanged(t *testing.T) {
	job := launchedSealed(t, &contracts.IncidentRequest{IncidentId: "inc-1"}, ControlSeal{}, true)
	pod := job.Spec.Template.Spec
	if pod.AutomountServiceAccountToken != nil {
		t.Fatalf("automount changed: %v", *pod.AutomountServiceAccountToken)
	}
	if slices.Contains(sidecar(job).Command, "--seal-namespace") || mountAt(*sidecar(job), serviceAccountMountPath) != nil {
		t.Fatalf("an unsealed sidecar changed: %+v", sidecar(job))
	}
	if m := mountAt(pod.Containers[0], "/sdo/session/corpus"); m == nil || m.Name != "repository" {
		t.Fatalf("the captures mount changed: %+v", m)
	}
}

// A sealed Job without the proxy (no session mount) would hand the agent the token: it is refused, not launched.
func TestASealedJobWithoutAProxyIsRefused(t *testing.T) {
	request, _ := anypb.New(&contracts.IncidentRequest{IncidentId: "inc-1"})
	executor := KubernetesExecutor{Client: fake.NewSimpleClientset(), Namespace: "sdo-control", RepositoryPVC: "repo", Seal: ControlSeal{Namespace: "sdo-control"}}
	task := &contracts.AgentTask{TaskId: "task-1", Request: request, Workspace: &contracts.ProposalWorkspace{CheckoutPath: "/work"}}
	if err := executor.ensureJob(context.Background(), task, &contracts.KubernetesJobLaunch{Image: "worker"}, "job-1", requestSource{ConfigMap: "r"}, "job-1-result", ""); err == nil {
		t.Fatal("a sealed Job without its proxy was launched")
	}
}

// A standby's proxy learns the bound task's result ConfigMap from the environment the binding writes first.
func TestAStandbyInboxNamesItsResultConfigMap(t *testing.T) {
	inbox := t.TempDir()
	if err := writeStandbyJSON(filepath.Join(inbox, StandbyEnvironmentFile), map[string]string{"SDO_RESULT_CONFIGMAP": "job-7-result"}); err != nil {
		t.Fatal(err)
	}
	if name, err := StandbyResultConfigMap(inbox); err != nil || name != "job-7-result" {
		t.Fatalf("result = %q, %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(inbox, StandbyEnvironmentFile), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := StandbyResultConfigMap(inbox); err == nil {
		t.Fatal("an environment without a result ConfigMap was accepted")
	}
	executor := KubernetesExecutor{Seal: ControlSeal{Namespace: "sdo-control"}, standbySubPath: "standby/a"}
	job := launchedSealed(t, &contracts.IncidentRequest{IncidentId: "inc-1"}, ControlSeal{Namespace: "sdo-control"}, true)
	executor.configureStandby(job, &contracts.KubernetesJobLaunch{Command: []string{"worker"}})
	if command := sidecar(job).Command; command[1] != "standby-history" || !slices.Contains(command, "--seal-namespace") {
		t.Fatalf("standby sidecar command %v does not seal the control namespace", command)
	}
}
