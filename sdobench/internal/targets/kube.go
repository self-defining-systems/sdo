package targets

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type meta struct {
	Name        string            `json:"name"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	Generation  int64             `json:"generation"`
}

type container struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	Ports []struct {
		Name          string `json:"name"`
		ContainerPort int    `json:"containerPort"`
		Protocol      string `json:"protocol"`
	} `json:"ports"`
	Env []struct {
		Name      string `json:"name"`
		Value     string `json:"value"`
		ValueFrom *struct {
			ConfigMapKeyRef *keyRef   `json:"configMapKeyRef"`
			SecretKeyRef    *keyRef   `json:"secretKeyRef"`
			FieldRef        *struct{} `json:"fieldRef"`
		} `json:"valueFrom"`
	} `json:"env"`
	EnvFrom []struct {
		Prefix       string `json:"prefix"`
		ConfigMapRef *struct {
			Name string `json:"name"`
		} `json:"configMapRef"`
		SecretRef *struct {
			Name string `json:"name"`
		} `json:"secretRef"`
	} `json:"envFrom"`
	VolumeMounts []struct {
		Name      string `json:"name"`
		MountPath string `json:"mountPath"`
		SubPath   string `json:"subPath"`
	} `json:"volumeMounts"`
	ReadinessProbe json.RawMessage `json:"readinessProbe"`
	LivenessProbe  json.RawMessage `json:"livenessProbe"`
	StartupProbe   json.RawMessage `json:"startupProbe"`
	Resources      struct {
		Requests map[string]string `json:"requests"`
		Limits   map[string]string `json:"limits"`
	} `json:"resources"`
}

type keyRef struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

type workload struct {
	rawContainers []map[string]any // the pod template's containers as the API returned them
	Kind          string           `json:"kind"`
	Metadata      meta             `json:"metadata"`
	Spec          struct {
		Replicas *int `json:"replicas"`
		// Strategy (Deployment) and UpdateStrategy (StatefulSet, DaemonSet) say how a rollout replaces pods.
		Strategy struct {
			Type string `json:"type"`
		} `json:"strategy"`
		UpdateStrategy struct {
			Type string `json:"type"`
		} `json:"updateStrategy"`
		Selector struct {
			MatchLabels map[string]string `json:"matchLabels"`
		} `json:"selector"`
		Template struct {
			Metadata meta `json:"metadata"`
			Spec     struct {
				ServiceAccountName string      `json:"serviceAccountName"`
				Containers         []container `json:"containers"`
				InitContainers     []struct {
					Name string `json:"name"`
				} `json:"initContainers"`
				Volumes []volume `json:"volumes"`
			} `json:"spec"`
		} `json:"template"`
		VolumeClaimTemplates []struct {
			Metadata meta `json:"metadata"`
		} `json:"volumeClaimTemplates"`
	} `json:"spec"`
	Status struct {
		ReadyReplicas  int    `json:"readyReplicas"`
		UpdateRevision string `json:"updateRevision"`
	} `json:"status"`
}

// fileSource is a ConfigMap or Secret a volume (or projected volume) reads.
type fileSource struct {
	Name   string `json:"name"`       // configMap name
	Secret string `json:"secretName"` // secret name
	Items  []struct {
		Key  string `json:"key"`
		Path string `json:"path"`
	} `json:"items"`
}

type volume struct {
	Name string `json:"name"`
	PVC  *struct {
		ClaimName string `json:"claimName"`
	} `json:"persistentVolumeClaim"`
	ConfigMap *fileSource `json:"configMap"`
	Secret    *fileSource `json:"secret"`
	Projected *struct {
		Sources []struct {
			ConfigMap *fileSource `json:"configMap"`
			Secret    *fileSource `json:"secret"`
		} `json:"sources"`
	} `json:"projected"`
}

type role struct {
	Metadata meta             `json:"metadata"`
	Rules    []map[string]any `json:"rules"`
}

type roleBinding struct {
	Metadata meta `json:"metadata"`
	Subjects []struct {
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"subjects"`
	RoleRef struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"roleRef"`
}

type service struct {
	raw      map[string]any // the object as the API returned it
	Metadata meta           `json:"metadata"`
	Spec     struct {
		Type      string            `json:"type"`
		ClusterIP string            `json:"clusterIP"`
		Selector  map[string]string `json:"selector"`
		Ports     []struct {
			Name       string          `json:"name"`
			Port       int             `json:"port"`
			TargetPort json.RawMessage `json:"targetPort"`
			NodePort   int             `json:"nodePort"`
			Protocol   string          `json:"protocol"`
		} `json:"ports"`
	} `json:"spec"`
}

type ingress struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		Rules []struct {
			Host string `json:"host"`
			HTTP struct {
				Paths []struct {
					Path    string `json:"path"`
					Backend struct {
						Service struct {
							Name string `json:"name"`
							Port struct {
								Number int    `json:"number"`
								Name   string `json:"name"`
							} `json:"port"`
						} `json:"service"`
					} `json:"backend"`
				} `json:"paths"`
			} `json:"http"`
		} `json:"rules"`
	} `json:"spec"`
}

type pvc struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		StorageClassName string `json:"storageClassName"`
		Resources        struct {
			Requests map[string]string `json:"requests"`
		} `json:"resources"`
	} `json:"spec"`
}

type pod struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		NodeName string `json:"nodeName"`
	} `json:"spec"`
	Status struct {
		Phase             string `json:"phase"`
		PodIP             string `json:"podIP"`
		ContainerStatuses []struct {
			Name        string `json:"name"`
			ContainerID string `json:"containerID"`
			Ready       bool   `json:"ready"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

type configData struct {
	Kind     string            `json:"kind"`
	Metadata meta              `json:"metadata"`
	Data     map[string]string `json:"data"`
}

// snapshot is the parsed content of one `kubectl get ... -o json` list.
type snapshot struct {
	Workloads []workload
	Services  []service
	Ingresses []ingress
	PVCs      []pvc
	Pods      []pod
	Roles     map[string]role
	Bindings  []roleBinding
	ConfigMap map[string]map[string]string
	Secret    map[string]map[string]string // decoded; values never leave this process
}

func parseSnapshot(raw []byte) (*snapshot, error) {
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse kubectl list: %w", err)
	}
	s := &snapshot{Roles: map[string]role{}, ConfigMap: map[string]map[string]string{}, Secret: map[string]map[string]string{}}
	for _, it := range list.Items {
		var k struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(it, &k); err != nil {
			return nil, err
		}
		var err error
		switch k.Kind {
		case "Deployment", "StatefulSet", "DaemonSet":
			var w workload
			if err = json.Unmarshal(it, &w); err == nil {
				var raw struct {
					Spec struct {
						Template struct {
							Spec struct {
								Containers []map[string]any `json:"containers"`
							} `json:"spec"`
						} `json:"template"`
					} `json:"spec"`
				}
				_ = json.Unmarshal(it, &raw)
				w.rawContainers = raw.Spec.Template.Spec.Containers
				s.Workloads = append(s.Workloads, w)
			}
		case "Service":
			var v service
			if err = json.Unmarshal(it, &v); err == nil {
				_ = json.Unmarshal(it, &v.raw)
				s.Services = append(s.Services, v)
			}
		case "Ingress":
			var v ingress
			if err = json.Unmarshal(it, &v); err == nil {
				s.Ingresses = append(s.Ingresses, v)
			}
		case "PersistentVolumeClaim":
			var v pvc
			if err = json.Unmarshal(it, &v); err == nil {
				s.PVCs = append(s.PVCs, v)
			}
		case "Pod":
			var v pod
			if err = json.Unmarshal(it, &v); err == nil {
				s.Pods = append(s.Pods, v)
			}
		case "Role":
			var v role
			if err = json.Unmarshal(it, &v); err == nil {
				s.Roles[v.Metadata.Name] = v
			}
		case "RoleBinding":
			var v roleBinding
			if err = json.Unmarshal(it, &v); err == nil {
				s.Bindings = append(s.Bindings, v)
			}
		case "ConfigMap":
			var v configData
			if err = json.Unmarshal(it, &v); err == nil {
				s.ConfigMap[v.Metadata.Name] = v.Data
			}
		case "Secret":
			var v configData
			if err = json.Unmarshal(it, &v); err == nil {
				d := map[string]string{}
				for key, val := range v.Data {
					if b, e := base64.StdEncoding.DecodeString(val); e == nil {
						d[key] = string(b)
					}
				}
				s.Secret[v.Metadata.Name] = d
			}
		}
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", k.Kind, err)
		}
	}
	return s, nil
}

func shortKind(k string) string {
	switch k {
	case "Deployment":
		return "deploy"
	case "StatefulSet":
		return "sts"
	case "DaemonSet":
		return "ds"
	}
	return k
}

// updateStrategy is the rollout strategy type ("RollingUpdate" when unset).
func (w workload) updateStrategy() string {
	for _, t := range []string{w.Spec.Strategy.Type, w.Spec.UpdateStrategy.Type} {
		if t != "" {
			return t
		}
	}
	return "RollingUpdate"
}

// podSelector is the workload's selector as kubectl -l takes it ("a=b,c=d").
func (w workload) podSelector() string {
	parts := make([]string, 0, len(w.Spec.Selector.MatchLabels))
	for k, v := range w.Spec.Selector.MatchLabels {
		parts = append(parts, k+"="+v)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

func (w workload) ref() string { return shortKind(w.Kind) + "/" + w.Metadata.Name }

func (w workload) selects(labels map[string]string) bool {
	if len(w.Spec.Selector.MatchLabels) == 0 {
		return false
	}
	for k, v := range w.Spec.Selector.MatchLabels {
		if labels[k] != v {
			return false
		}
	}
	return true
}

func (v service) selects(labels map[string]string) bool {
	if len(v.Spec.Selector) == 0 {
		return false
	}
	for k, x := range v.Spec.Selector {
		if labels[k] != x {
			return false
		}
	}
	return true
}

// targetPort resolves a service port's targetPort against a pod's workload containers.
func (v service) targetPort(i int, w *workload) int {
	p := v.Spec.Ports[i]
	raw := string(p.TargetPort)
	if raw == "" || raw == "null" {
		return p.Port
	}
	if n, err := strconv.Atoi(raw); err == nil {
		return n
	}
	var name string
	_ = json.Unmarshal(p.TargetPort, &name)
	if w != nil {
		for _, c := range w.Spec.Template.Spec.Containers {
			for _, cp := range c.Ports {
				if cp.Name == name {
					return cp.ContainerPort
				}
			}
		}
	}
	return p.Port
}

// manifest is the Service as an operator could re-apply it: name, labels and spec
// without the addresses the API server assigns (a headless Service keeps its "None").
func (v service) manifest() map[string]any {
	spec := map[string]any{}
	if raw, ok := v.raw["spec"].(map[string]any); ok {
		for k, x := range raw {
			spec[k] = x
		}
	}
	if v.Spec.ClusterIP != "None" {
		delete(spec, "clusterIP")
		delete(spec, "clusterIPs")
	}
	md := map[string]any{"name": v.Metadata.Name}
	if len(v.Metadata.Labels) > 0 {
		md["labels"] = v.Metadata.Labels
	}
	return map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": md, "spec": spec}
}

// containerCopy returns the container's spec under the name <name>-sidecar with its
// probes removed (a pod template entry that duplicates the container), or nil.
func (w workload) containerCopy(name string) map[string]any {
	for _, c := range w.rawContainers {
		if c["name"] != name {
			continue
		}
		out := map[string]any{}
		for k, v := range c {
			switch k {
			case "readinessProbe", "livenessProbe", "startupProbe":
			default:
				out[k] = v
			}
		}
		out["name"] = name + "-sidecar"
		return out
	}
	return nil
}
