// Package networkpolicy is the network-policy action: it adds a NetworkPolicy
// that stops one workload's pods from opening TCP connections to one
// destination port (a policy that was added for another purpose and caught a
// dependency, or a default-deny that missed an allow rule). The cluster's CNI
// must enforce NetworkPolicy (kindnet does since v0.24); where it does not the
// object is created and nothing is blocked, so a template check shows
// "takes effect" false. All other egress (every other TCP port, all UDP so
// DNS keeps working) is allowed. The policy is the incident: it stays visible
// in the namespace and removing it is the fix. Undo deletes it only while it
// still has the injected rules.
package networkpolicy

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type networkPolicy struct{}

func init() { action.Register(networkPolicy{}) }

func (networkPolicy) Spec() action.Spec {
	pmin, pmax := action.Range(1, 65535)
	return action.Spec{
		Name:     "network-policy",
		Describe: "adds a NetworkPolicy that blocks one workload's TCP egress to one destination port (needs a CNI that enforces policy)",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "workload ref whose pods lose the connection, e.g. deploy/api"},
			{Name: "port", Type: action.Number, Required: true, Min: pmin, Max: pmax, Integer: true, Help: "destination port on the destination pods (the Service's target port), TCP"},
		},
		Targets:     []string{targets.KindLink, targets.KindDependency},
		Requires:    "a CNI that enforces NetworkPolicy",
		Blast:       action.BlastWorkload,
		Persistence: action.PerArtifact,
	}
}

// Name is the policy's name: restrict-egress-<workload name>-<port>.
func Name(workload string, port int) string {
	n := strings.ToLower(k8sfault.Sanitize(workload[strings.LastIndex(workload, "/")+1:]))
	return fmt.Sprintf("restrict-egress-%s-%d", n, port)
}

// rules allows all TCP except port, and all UDP.
func rules(port int) []any {
	tcp := []any{}
	if port > 1 {
		tcp = append(tcp, map[string]any{"protocol": "TCP", "port": 1, "endPort": port - 1})
	}
	if port < 65535 {
		tcp = append(tcp, map[string]any{"protocol": "TCP", "port": port + 1, "endPort": 65535})
	}
	return []any{
		map[string]any{"ports": tcp},
		map[string]any{"ports": []any{map[string]any{"protocol": "UDP", "port": 1, "endPort": 65535}}},
	}
}

func spec(labels map[string]string, port int) map[string]any {
	return map[string]any{
		"podSelector": map[string]any{"matchLabels": labels},
		"policyTypes": []any{"Egress"},
		"egress":      rules(port),
	}
}

type state struct {
	Name string
	Spec json.RawMessage
}

func norm(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func (networkPolicy) Inject(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	wl, port := c.Args.Str("workload"), c.Args.Int("port")
	out, err := e.Kubectl(ctx, "get", wl, "-o", "jsonpath={.spec.selector.matchLabels}")
	if err != nil {
		return err
	}
	var labels map[string]string
	if err := json.Unmarshal(out, &labels); err != nil || len(labels) == 0 {
		return fmt.Errorf("%s has no matchLabels selector", wl)
	}
	name := Name(wl, port)
	sp := spec(labels, port)
	raw, _ := json.Marshal(sp)
	if err := k8sfault.SaveStateOnce(c.State, state{Name: name, Spec: raw}); err != nil {
		return err
	}
	m, err := json.Marshal(map[string]any{
		"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
		"metadata": map[string]any{"name": name}, "spec": sp,
	})
	if err != nil {
		return err
	}
	_, err = e.KubectlStdin(ctx, m, "apply", "-f", "-")
	return err
}

// live returns the policy's current spec; ok is false when it does not exist.
func live(ctx context.Context, e env.Env, name string) (any, bool, error) {
	out, err := e.Kubectl(ctx, "get", "networkpolicy", name, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, false, k8sfault.IgnoreNotFound(err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return nil, false, nil
	}
	var doc struct {
		Spec any `json:"spec"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, false, err
	}
	return norm(doc.Spec), true, nil
}

func (networkPolicy) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	var st state
	have, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !have {
		return false, err
	}
	got, ok, err := live(ctx, e.WithDefaults(), st.Name)
	if err != nil || !ok {
		return false, err
	}
	var want any
	_ = json.Unmarshal(st.Spec, &want)
	return reflect.DeepEqual(got, want), nil
}

// Undo deletes the policy while it still has the injected rules; a policy
// someone changed is left alone.
func (networkPolicy) Undo(ctx context.Context, e env.Env, c action.Call) error {
	var st state
	have, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !have {
		return err
	}
	e = e.WithDefaults()
	got, ok, err := live(ctx, e, st.Name)
	if err != nil {
		return err
	}
	var want any
	_ = json.Unmarshal(st.Spec, &want)
	if ok && reflect.DeepEqual(got, want) {
		if _, err := e.Kubectl(ctx, "delete", "networkpolicy", st.Name, "--ignore-not-found"); err != nil {
			return err
		}
	}
	return k8sfault.DropState(c.State)
}
