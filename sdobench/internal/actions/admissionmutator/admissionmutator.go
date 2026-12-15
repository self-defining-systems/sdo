// Package admissionmutator is the admission-mutator action: a mutating
// admission webhook for new pods of one workload whose backend rewrites each
// pod badly (a tiny memory limit, so the container is OOM-killed as soon as it
// starts). The backend is a small TLS server in the sdobench process, reached
// from the cluster at the kind network's gateway address, so no object or pod
// is created in the app namespace. The webhook configuration is
// cluster-scoped (as a real one is) but selects only this namespace and this
// workload's pods. Running pods are untouched: the fault shows when a pod is
// replaced. failurePolicy is Ignore, so if sdobench exits while the fault is in
// place the pods pass unmodified instead of being rejected. Undo deletes the
// webhook, stops the server and nudges the pod controller.
package admissionmutator

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type admissionMutator struct{}

func init() { action.Register(admissionMutator{}) }

func (admissionMutator) Spec() action.Spec {
	mmin, mmax := action.Range(4, 64)
	return action.Spec{
		Name:     "admission-mutator",
		Describe: "installs a mutating pod admission webhook for one workload whose backend (in this process) sets a tiny memory limit on every new pod",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "workload ref (deploy/x or sts/x) whose new pods are rewritten"},
			{Name: "memory_limit_mi", Type: action.Number, Unit: "MiB", Min: mmin, Max: mmax, Integer: true, Default: 8.0, Strength: "lower", Help: "memory limit (and request) the webhook sets on every container of a new pod"},
		},
		Targets:     []string{targets.KindPlatform},
		Blast:       action.BlastWorkload,
		Persistence: action.PerArtifact,
		NodeLevel:   true,
		InProcess:   true,
	}
}

// Name is the webhook's cluster-wide name: pod-defaults-<namespace>-<workload name>.
func Name(ns, workload string) string {
	return "pod-defaults-" + ns + "-" + k8sfault.Sanitize(workload[strings.LastIndex(workload, "/")+1:])
}

// server is the webhook backend of one instance.
type server struct {
	srv  *http.Server
	ln   net.Listener
	cert []byte // PEM, the caBundle
}

var (
	mu      sync.Mutex
	running = map[string]*server{} // keyed by the call's state path
)

// Running is how many backends this process serves (for tests).
func Running() int {
	mu.Lock()
	defer mu.Unlock()
	return len(running)
}

func selfSigned(ip string) (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "pod-defaults"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP(ip), net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	pair, err := tls.X509KeyPair(crt, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
	return pair, crt, err
}

// Patch builds the JSON patch that sets memory limit and request on every
// container of the pod in an AdmissionReview request object.
func Patch(pod map[string]any, mi int) []map[string]any {
	var ops []map[string]any
	spec, _ := pod["spec"].(map[string]any)
	cs, _ := spec["containers"].([]any)
	q := fmt.Sprintf("%dMi", mi)
	for i, c := range cs {
		cm, _ := c.(map[string]any)
		res := map[string]any{}
		if r, ok := cm["resources"].(map[string]any); ok {
			for k, v := range r {
				res[k] = v
			}
		}
		for _, k := range []string{"limits", "requests"} {
			m := map[string]any{}
			if old, ok := res[k].(map[string]any); ok {
				for kk, vv := range old {
					m[kk] = vv
				}
			}
			m["memory"] = q
			res[k] = m
		}
		ops = append(ops, map[string]any{"op": "add", "path": fmt.Sprintf("/spec/containers/%d/resources", i), "value": res})
	}
	return ops
}

// Handler answers AdmissionReviews with the memory patch.
func Handler(mi int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rev struct {
			Request struct {
				UID    string         `json:"uid"`
				Object map[string]any `json:"object"`
			} `json:"request"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&rev); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := map[string]any{"uid": rev.Request.UID, "allowed": true}
		if ops := Patch(rev.Request.Object, mi); len(ops) > 0 {
			b, _ := json.Marshal(ops)
			resp["patchType"] = "JSONPatch"
			resp["patch"] = base64.StdEncoding.EncodeToString(b)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "admission.k8s.io/v1", "kind": "AdmissionReview", "response": resp})
	})
}

// gateway returns the address the cluster's nodes reach the host at: the
// default route of the control-plane node.
func gateway(ctx context.Context, e env.Env) (string, error) {
	out, err := e.NodeExec(ctx, e.KindCluster+"-control-plane", "ip", "route", "show", "default")
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	for i, w := range f {
		if w == "via" && i+1 < len(f) {
			return f[i+1], nil
		}
	}
	return "", fmt.Errorf("no default route in %q", strings.TrimSpace(string(out)))
}

func manifest(name, ns string, labels map[string]string, url string, ca []byte) ([]byte, error) {
	return json.Marshal(map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1",
		"kind":       "MutatingWebhookConfiguration",
		"metadata":   map[string]any{"name": name},
		"webhooks": []any{map[string]any{
			"name":                    "pods." + name + ".policy.local",
			"clientConfig":            map[string]any{"url": url, "caBundle": base64.StdEncoding.EncodeToString(ca)},
			"rules":                   []any{map[string]any{"operations": []string{"CREATE"}, "apiGroups": []string{""}, "apiVersions": []string{"v1"}, "resources": []string{"pods"}}},
			"namespaceSelector":       map[string]any{"matchLabels": map[string]string{"kubernetes.io/metadata.name": ns}},
			"objectSelector":          map[string]any{"matchLabels": labels},
			"failurePolicy":           "Ignore",
			"sideEffects":             "None",
			"reinvocationPolicy":      "Never",
			"admissionReviewVersions": []string{"v1"},
			"timeoutSeconds":          5,
		}},
	})
}

func (admissionMutator) Inject(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	wl := c.Args.Str("workload")
	out, err := e.Kubectl(ctx, "get", wl, "-o", "jsonpath={.spec.selector.matchLabels}")
	if err != nil {
		return err
	}
	var labels map[string]string
	if err := json.Unmarshal(out, &labels); err != nil || len(labels) == 0 {
		return fmt.Errorf("%s has no matchLabels selector", wl)
	}
	gw, err := gateway(ctx, e)
	if err != nil {
		return err
	}
	mu.Lock()
	s := running[c.State]
	if s == nil {
		pair, crt, err := selfSigned(gw)
		if err != nil {
			mu.Unlock()
			return err
		}
		ln, err := tls.Listen("tcp", "0.0.0.0:0", &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12})
		if err != nil {
			mu.Unlock()
			return err
		}
		s = &server{ln: ln, cert: crt, srv: &http.Server{Handler: Handler(c.Args.Int("memory_limit_mi")), ReadHeaderTimeout: 5 * time.Second}}
		go func() { _ = s.srv.Serve(ln) }()
		running[c.State] = s
	}
	port := s.ln.Addr().(*net.TCPAddr).Port
	ca := s.cert
	mu.Unlock()
	b, err := manifest(Name(e.Namespace, wl), e.Namespace, labels, fmt.Sprintf("https://%s:%d/mutate", gw, port), ca)
	if err != nil {
		return err
	}
	_, err = e.KubectlStdin(ctx, b, "apply", "-f", "-")
	return err
}

func (admissionMutator) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	e = e.WithDefaults()
	out, err := e.Kubectl(ctx, "get", "mutatingwebhookconfiguration", Name(e.Namespace, c.Args.Str("workload")), "--ignore-not-found", "-o", "name")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}

func stop(key string) {
	mu.Lock()
	s := running[key]
	delete(running, key)
	mu.Unlock()
	if s != nil {
		_ = s.srv.Close()
	}
}

// Undo deletes the webhook, stops its backend and nudges the controller that
// creates the pods.
func (a admissionMutator) Undo(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	defer stop(c.State)
	on, err := a.Active(ctx, e, c)
	if err != nil || !on {
		return err
	}
	if _, err := e.Kubectl(ctx, "delete", "mutatingwebhookconfiguration", Name(e.Namespace, c.Args.Str("workload")), "--ignore-not-found"); err != nil {
		return err
	}
	return k8sfault.Nudge(ctx, e, c.Args.Str("workload"))
}
