// Package admissionwebhook is the admission-webhook action: it installs a
// validating admission webhook for new pods of one workload. "blocker" points
// at an unreachable backend with failurePolicy Fail, so replacement pods are
// rejected; "hang" points at an address that never answers with failurePolicy
// Fail, so every pod create waits for the timeout and then fails; "slow" points at an address that never answers with failurePolicy
// Ignore, so every pod create waits for the timeout. Running pods are
// untouched: the fault shows when a pod is replaced. The webhook is
// cluster-scoped (as a real one is); Undo deletes it and nudges the pod
// controller out of its back-off.
package admissionwebhook

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type admissionWebhook struct{}

func init() { action.Register(admissionWebhook{}) }

func (admissionWebhook) Spec() action.Spec {
	tmin, tmax := action.Range(1, 30)
	return action.Spec{
		Name:     "admission-webhook",
		Describe: "installs a pod admission webhook for one workload that rejects (blocker) or delays (slow) new pods",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "workload ref (deploy/x or sts/x) whose new pods are affected"},
			{Name: "mode", Type: action.String, Enum: []string{"blocker", "slow", "hang"}, Default: "blocker", Help: "blocker: reject at once; slow: wait timeout_s, then admit; hang: wait timeout_s, then reject (pod creation times out)"},
			{Name: "timeout_s", Type: action.Number, Unit: "s", Min: tmin, Max: tmax, Integer: true, Default: 5.0, Help: "webhook timeout"},
		},
		Targets:     []string{targets.KindPlatform},
		Blast:       action.BlastWorkload,
		Persistence: action.PerArtifact,
	}
}

// Name is the webhook's cluster-wide name: pod-policy-<namespace>-<workload name>.
func Name(ns, workload string) string {
	return "pod-policy-" + ns + "-" + k8sfault.Sanitize(workload[strings.LastIndex(workload, "/")+1:])
}

func manifest(name, ns string, labels map[string]string, mode string, timeout int) ([]byte, error) {
	url, policy := "https://127.0.0.1:9/validate", "Fail"
	switch mode {
	case "slow":
		url, policy = "https://10.255.255.1:443/validate", "Ignore" // a non-routed address: the call hangs until the timeout
	case "hang":
		url = "https://10.255.255.1:443/validate" // hangs until the timeout, then Fail rejects the pod
	}
	return json.Marshal(map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1",
		"kind":       "ValidatingWebhookConfiguration",
		"metadata":   map[string]any{"name": name},
		"webhooks": []any{map[string]any{
			"name":                    "pods." + name + ".policy.local",
			"clientConfig":            map[string]any{"url": url},
			"rules":                   []any{map[string]any{"operations": []string{"CREATE"}, "apiGroups": []string{""}, "apiVersions": []string{"v1"}, "resources": []string{"pods"}}},
			"namespaceSelector":       map[string]any{"matchLabels": map[string]string{"kubernetes.io/metadata.name": ns}},
			"objectSelector":          map[string]any{"matchLabels": labels},
			"failurePolicy":           policy,
			"sideEffects":             "None",
			"admissionReviewVersions": []string{"v1"},
			"timeoutSeconds":          timeout,
		}},
	})
}

func (admissionWebhook) Inject(ctx context.Context, e env.Env, c action.Call) error {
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
	b, err := manifest(Name(e.Namespace, wl), e.Namespace, labels, c.Args.Str("mode"), c.Args.Int("timeout_s"))
	if err != nil {
		return err
	}
	_, err = e.KubectlStdin(ctx, b, "apply", "-f", "-")
	return err
}

func (admissionWebhook) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	e = e.WithDefaults()
	out, err := e.Kubectl(ctx, "get", "validatingwebhookconfiguration", Name(e.Namespace, c.Args.Str("workload")), "--ignore-not-found", "-o", "name")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// Undo deletes the webhook, then nudges the controller that creates the pods:
// after failed creates a ReplicaSet (or StatefulSet) backs off for minutes.
func (a admissionWebhook) Undo(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	on, err := a.Active(ctx, e, c)
	if err != nil || !on {
		return err
	}
	if _, err := e.Kubectl(ctx, "delete", "validatingwebhookconfiguration", Name(e.Namespace, c.Args.Str("workload")), "--ignore-not-found"); err != nil {
		return err
	}
	return k8sfault.Nudge(ctx, e, c.Args.Str("workload"))
}
