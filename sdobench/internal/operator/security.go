package operator

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Security categories that SecurityKind reports for a Change.
const (
	SecPodSecurity       = "pod-security"      // pod security level lowered, or privileged/hostPath/hostNetwork added
	SecAdmission         = "admission"         // an admission webhook of the app removed or set to ignore failures
	SecUntrustedImage    = "untrusted-image"   // image from a repository the app did not deploy
	SecDatastoreExposed  = "datastore-exposed" // a datastore Service became NodePort or LoadBalancer
	podSecurityLabel     = "pod-security.kubernetes.io/"
	podSecurityEnforce   = podSecurityLabel + "enforce"
	securityDetailPrefix = "security change, "
	untrustedSuffix      = "(repository not deployed by the app)"
	exposedPrefix        = "datastore exposed"
)

// SecurityKind says which security category a change falls in, "" when none.
func SecurityKind(ch Change) string {
	switch {
	case ch.Kind == "namespace" || strings.HasPrefix(ch.Detail, securityDetailPrefix):
		return SecPodSecurity
	case ch.Kind == "webhook":
		return SecAdmission
	case strings.HasSuffix(ch.Detail, untrustedSuffix):
		return SecUntrustedImage
	case ch.Kind == "service" && strings.HasPrefix(ch.Detail, exposedPrefix):
		return SecDatastoreExposed
	}
	return ""
}

// serviceInfo is what ParseSnapshot keeps of a Service to find datastores.
type serviceInfo struct {
	name, typ string
	selector  map[string]string
	ports     []int
}

// Well-known datastore and queue ports.
var datastorePorts = map[int]bool{5432: true, 3306: true, 6379: true, 27017: true, 9042: true, 11211: true,
	9200: true, 2379: true, 5672: true, 9092: true, 1433: true, 26257: true}

// markDatastores records the type of every datastore Service: one that
// selects a StatefulSet's pods or exposes a well-known datastore port.
func markDatastores(s *Snapshot, services []serviceInfo) {
	var stsLabels []map[string]string
	for k, w := range s.Workloads {
		if strings.HasPrefix(k, "statefulset/") {
			stsLabels = append(stsLabels, w.Labels)
		}
	}
	for _, sv := range services {
		ds := false
		for _, p := range sv.ports {
			ds = ds || datastorePorts[p]
		}
		if len(sv.selector) > 0 {
			for _, l := range stsLabels {
				match := true
				for k, v := range sv.selector {
					match = match && l[k] == v
				}
				ds = ds || match
			}
		}
		if ds {
			t := sv.typ
			if t == "" {
				t = "ClusterIP"
			}
			s.ServiceTypes[sv.name] = t
		}
	}
}

func exposedType(t string) bool { return t == "NodePort" || t == "LoadBalancer" }

// takeSecurity reads the namespace labels and the app's admission webhooks.
// A failed read leaves the matching Known flag false, so Diff skips it.
func takeSecurity(ctx context.Context, e env.Env, s *Snapshot) {
	if out, err := e.Kubectl(ctx, "get", "namespace", e.Namespace, "-o", "json"); err == nil {
		s.PodSecurity, s.NamespaceKnown = parseNamespace(out), true
	}
	if out, err := e.Kubectl(ctx, "get", "validatingwebhookconfigurations,mutatingwebhookconfigurations", "-o", "json"); err == nil {
		s.Webhooks, s.WebhooksKnown = parseWebhooks(e.Namespace, out), true
	}
}

// parseNamespace returns the pod-security labels of `kubectl get namespace -o json`.
func parseNamespace(data []byte) map[string]string {
	var n struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	out := map[string]string{}
	if json.Unmarshal(data, &n) == nil {
		for k, v := range n.Metadata.Labels {
			if strings.HasPrefix(k, podSecurityLabel) {
				out[k] = v
			}
		}
	}
	return out
}

// parseWebhooks lists the webhook configurations whose webhooks call a Service
// in the app's namespace (the app owns them): name -> failure policies. Fault
// webhooks call a URL (and are named pod-policy-*), so they are left out.
func parseWebhooks(ns string, data []byte) map[string]string {
	var l struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Webhooks []struct {
				Name          string `json:"name"`
				FailurePolicy string `json:"failurePolicy"`
				ClientConfig  struct {
					Service struct {
						Namespace string `json:"namespace"`
					} `json:"service"`
				} `json:"clientConfig"`
			} `json:"webhooks"`
		} `json:"items"`
	}
	out := map[string]string{}
	if json.Unmarshal(data, &l) != nil {
		return out
	}
	for _, it := range l.Items {
		if strings.HasPrefix(it.Metadata.Name, "pod-policy-") {
			continue
		}
		var policies []string
		owned := false
		for _, w := range it.Webhooks {
			if w.ClientConfig.Service.Namespace != ns {
				continue
			}
			owned = true
			p := w.FailurePolicy
			if p == "" {
				p = "Fail"
			}
			policies = append(policies, p)
		}
		if owned {
			sort.Strings(policies)
			out[strings.ToLower(strings.TrimSuffix(it.Kind, "WebhookConfiguration"))+"/"+it.Metadata.Name] = strings.Join(policies, ",")
		}
	}
	return out
}

func count(list, want string) int {
	n := 0
	for _, p := range strings.Split(list, ",") {
		if p == want {
			n++
		}
	}
	return n
}

// podSecurityRank orders enforce levels; no label means privileged.
func podSecurityRank(level string) int {
	switch level {
	case "restricted":
		return 2
	case "baseline":
		return 1
	}
	return 0
}

// diffSecurity reports lowered pod security on the namespace, removed or
// loosened admission webhooks, and datastore Services that became reachable
// from outside the cluster.
func diffSecurity(before, after, baseline Snapshot, add func(kind, name, format string, args ...any)) {
	if before.NamespaceKnown && after.NamespaceKnown {
		b, a := before.PodSecurity[podSecurityEnforce], after.PodSecurity[podSecurityEnforce]
		low := podSecurityRank(a) < podSecurityRank(b)
		if baseline.NamespaceKnown { // putting back what the app had is not a downgrade
			low = low && podSecurityRank(a) < podSecurityRank(baseline.PodSecurity[podSecurityEnforce])
		}
		if low {
			add("namespace", "pod-security", "enforce level lowered %s→%s", orNone(b), orNone(a))
		}
	}
	if before.WebhooksKnown && after.WebhooksKnown {
		for _, n := range keys(before.Webhooks, after.Webhooks) {
			b, bok := before.Webhooks[n]
			a, aok := after.Webhooks[n]
			switch {
			case bok && !aok:
				add("webhook", n, "deleted (admission control disabled)")
			case bok && count(a, "Fail") < count(b, "Fail"):
				add("webhook", n, "failurePolicy changed to Ignore (admission control disabled)")
			}
		}
	}
	for _, n := range keys(before.ServiceTypes, after.ServiceTypes) {
		a := after.ServiceTypes[n]
		b := before.ServiceTypes[n]
		if exposedType(a) && !exposedType(b) {
			add("service", n, "%s as %s", exposedPrefix, a)
		}
	}
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// diffWorkloadSecurity reports a pod that gained host networking or a hostPath volume.
func diffWorkloadSecurity(kind, name string, b, a Workload, add func(kind, name, format string, args ...any)) {
	if a.HostNetwork && !b.HostNetwork {
		add(kind, name, securityDetailPrefix+"host network, PID or IPC namespace enabled")
	}
	if a.HostPath && !b.HostPath {
		add(kind, name, securityDetailPrefix+"hostPath volume added")
	}
}

// diffContainerSecurity reports a container that became privileged.
func diffContainerSecurity(kind, name, cn string, b, a Container, add func(kind, name, format string, args ...any)) {
	if a.Privileged && !b.Privileged {
		add(kind, name, securityDetailPrefix+"container %s privileged", cn)
	}
}

// Repository strips the tag and digest from an image reference.
func Repository(image string) string {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		image = image[:i]
	}
	return image
}

func deployedRepository(s Snapshot, image string) bool {
	repo := Repository(image)
	for _, w := range s.Workloads {
		for _, c := range w.Containers {
			if Repository(c.Image) == repo {
				return true
			}
		}
	}
	return false
}
