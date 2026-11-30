package worker_registry

import (
	"errors"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
)

// ControlSeal keeps an agent Job out of SDO's own stores. The composition root selects it (response.findings
// hidden); the zero value seals nothing and leaves the Job exactly as it was.
//
// A sealed Job's proxy refuses the agent's requests into SDO's control namespace, where the controller keeps its
// state, every task's request and result, the operability report, the paging inbox and the logs of its own Pods
// (kubeproxy.Seal), narrows every cluster-wide read so it excludes that namespace, and lets the worker create and read only its own result ConfigMap there. The agent container
// holds no service-account token, so no client can go around the proxy: only the proxy sidecar gets one. A sealed
// responder does not see the incident's controller captures in its session directory either (the snapshot SDO's
// findings chose and each join's alerts). The closing turn keeps them: it replays its playbook against them with
// the same check the broker runs.
type ControlSeal struct {
	// Namespace is SDO's control namespace.
	Namespace string
}

// serviceAccountMountPath is where Kubernetes clients find the in-cluster token, CA and namespace.
const serviceAccountMountPath = "/var/run/secrets/kubernetes.io/serviceaccount"

const (
	sealIdentityVolume = "kube-api-identity"
	sealCapturesVolume = "sealed-captures"
)

func (s ControlSeal) masksCaptures(task *contracts.AgentTask) bool {
	return s.Namespace != "" && task.GetRequest().MessageIs(&contracts.IncidentRequest{})
}

// maskCaptures stands an empty read-only directory over the session's captures.
func maskCaptures(mounts []corev1.VolumeMount, volumes []corev1.Volume) ([]corev1.VolumeMount, []corev1.Volume) {
	mounts = append(mounts, corev1.VolumeMount{Name: sealCapturesVolume, MountPath: "/sdo/session/corpus", ReadOnly: true})
	volumes = append(volumes, corev1.Volume{Name: sealCapturesVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	return mounts, volumes
}

// apply moves the Pod's credential to the proxy sidecar alone and seals the control namespace at the proxy.
func (s ControlSeal) apply(job *batchv1.Job, resultName string) error {
	if s.Namespace == "" {
		return nil
	}
	pod := &job.Spec.Template.Spec
	var proxy *corev1.Container
	for i := range pod.InitContainers {
		if pod.InitContainers[i].Name == "kube-api-history" {
			proxy = &pod.InitContainers[i]
		}
	}
	if proxy == nil {
		return errors.New("a sealed agent Job needs its API proxy (a session mount): without it the agent would hold the Pod's token")
	}
	no := false
	mode := int32(0644)
	pod.AutomountServiceAccountToken = &no
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: sealIdentityVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{DefaultMode: &mode, Sources: []corev1.VolumeProjection{
		{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token"}},
		{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"}, Items: []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}}}},
		{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{Path: "namespace", FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.namespace"}}}}},
	}}}})
	proxy.VolumeMounts = append(proxy.VolumeMounts, corev1.VolumeMount{Name: sealIdentityVolume, MountPath: serviceAccountMountPath, ReadOnly: true})
	proxy.Command = append(proxy.Command, "--seal-namespace", s.Namespace, "--seal-result", resultName)
	return nil
}
