package kubeproxy

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"sdo.dev/operator/apihistory"
)

// Seal keeps an agent out of one namespace, the one SDO keeps its own state in: every request into it is refused
// with 403 (omission "sealed_namespace") and never forwarded. A cluster-wide read of a namespaced kind (a list or
// watch across all namespaces: `kubectl get events -A`) would list the sealed namespace's objects too, among them
// the Events the notification sink writes there with finding text: it is forwarded narrowed by a field selector
// that excludes the sealed namespace, so the agent still sees every other namespace. So is a node proxy (the kubelet serves every container's logs), and a service-account token
// request anywhere (a minted token would reach Kubernetes without the proxy). Two kinds of request still pass into
// the sealed namespace: a Pod get by name (a worker confirms an earlier worker's Pod ended; a Pod object carries no
// state), and the worker's own Result ConfigMap, its create (the body must name it) and its get by name. The result
// calls are SDO's worker publishing its answer, not the agent: they are never recorded, fenced, refused by a
// read-only scope or given a field manager. The zero value seals nothing.
type Seal struct {
	// Namespace is the sealed namespace.
	Namespace string
	// Result is the name of the worker's own result ConfigMap in it; empty refuses every result call too.
	Result string
}

type sealDecision int

const (
	sealForwarded sealDecision = iota
	sealRefused
	sealOwnResult
	sealNarrowed
)

// maxResultBody bounds the result create a sealed proxy reads to check its name: Kubernetes' own request limit.
const maxResultBody = 3 << 20

func (s Seal) admit(r *http.Request, e apihistory.Event) sealDecision {
	if trimmed := strings.Trim(r.URL.Path, "/"); trimmed != "" {
		// A dot or empty segment would let the parsed namespace differ from the one Kubernetes resolves.
		for _, segment := range strings.Split(trimmed, "/") {
			if segment == "" || segment == "." || segment == ".." {
				return sealRefused
			}
		}
	}
	switch {
	case e.Resource == "serviceaccounts" && e.Subresource == "token":
		return sealRefused
	case e.Group == "" && e.Resource == "nodes" && e.Subresource == "proxy":
		return sealRefused
	case e.Namespace == "" && e.Name == "" && (e.Verb == "list" || e.Verb == "watch") && namespacedKinds[e.Group+"/"+e.Resource]:
		return sealNarrowed
	case e.Namespace != s.Namespace:
		return sealForwarded
	case e.Group == "" && e.Resource == "pods" && e.Name != "" && e.Subresource == "" && e.Verb == "get":
		return sealForwarded
	case s.Result == "" || e.Group != "" || e.Resource != "configmaps" || e.Subresource != "":
		return sealRefused
	case e.Verb == "get" && e.Name == s.Result:
		return sealOwnResult
	case e.Verb == "post" && e.Name == "" && s.createsResult(r):
		return sealOwnResult
	}
	return sealRefused
}

// namespacedKinds are the built-in namespaced kinds (group/resource), the ones a cluster-wide read of which spans
// the sealed namespace. SDO keeps only built-in kinds there. A cluster-scoped kind is not narrowed: the API server
// refuses a namespace field selector on it.
var namespacedKinds = map[string]bool{
	"/configmaps": true, "/endpoints": true, "/events": true, "/limitranges": true, "/persistentvolumeclaims": true,
	"/pods": true, "/podtemplates": true, "/replicationcontrollers": true, "/resourcequotas": true, "/secrets": true,
	"/serviceaccounts": true, "/services": true,
	"apps/controllerrevisions": true, "apps/daemonsets": true, "apps/deployments": true, "apps/replicasets": true,
	"apps/statefulsets": true, "autoscaling/horizontalpodautoscalers": true, "batch/cronjobs": true, "batch/jobs": true,
	"coordination.k8s.io/leases": true, "discovery.k8s.io/endpointslices": true, "events.k8s.io/events": true,
	"networking.k8s.io/ingresses": true, "networking.k8s.io/networkpolicies": true,
	"policy/poddisruptionbudgets": true, "rbac.authorization.k8s.io/rolebindings": true,
	"rbac.authorization.k8s.io/roles": true, "storage.k8s.io/csistoragecapacities": true,
}

// narrow adds a field selector excluding the sealed namespace to a cluster-wide read, ANDed with the agent's own.
func (s Seal) narrow(r *http.Request) {
	query := r.URL.Query()
	selectors := []string{}
	for _, selector := range query["fieldSelector"] {
		if selector != "" {
			selectors = append(selectors, selector)
		}
	}
	query.Set("fieldSelector", strings.Join(append(selectors, "metadata.namespace!="+s.Namespace), ","))
	r.URL.RawQuery = query.Encode()
}

// createsResult reads a ConfigMap create's body and reports whether it names the worker's result. The body is
// restored for forwarding.
func (s Seal) createsResult(r *http.Request) bool {
	if r.Body == nil || r.URL.RawQuery != "" {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxResultBody+1))
	if err != nil || len(body) > maxResultBody {
		return false
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	var object struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	return json.Unmarshal(body, &object) == nil && object.Metadata.Name == s.Result
}

// forwardUnrecorded forwards one of SDO's own worker calls with the Pod's credential and nothing else.
func forwardUnrecorded(upstream *url.URL, transport http.RoundTripper, w http.ResponseWriter, r *http.Request) {
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.Transport = transport
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	director := proxy.Director
	proxy.Director = func(req *http.Request) {
		director(req)
		req.Host = upstream.Host
		req.Header.Del("Authorization")
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		writeStatus(w, http.StatusBadGateway, "BadGateway", "upstream_error", "Kubernetes upstream unavailable")
	}
	proxy.ServeHTTP(w, r)
}
