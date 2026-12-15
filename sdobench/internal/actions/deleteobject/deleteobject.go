// Package deleteobject is the delete-object action: it deletes one object (a
// Service, a ConfigMap, a Secret, ...) the way a clean-up or a bad apply would. The full object is captured
// first (outside the namespace); Undo re-creates it only if it is still
// missing, so an operator's own restore is left alone. For a ConfigMap or Secret, running pods keep what they already read; the
// fault shows when a pod is replaced or something reads the object again.
//
// `consumers` (optional) names workloads that resolve the object's address once,
// at start (an nginx proxy_pass without a resolver): a re-created Service gets a
// new ClusterIP they never see. Then Active reads that harm rather than only the
// missing object: the fault is in effect while the object is missing or any
// consumer container started before the object's current creation. Inject and
// Undo are unchanged (Undo re-creates the object; restarting the consumers is a
// separate step, restart-pods when: end).
package deleteobject

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type deleteObject struct{}

func init() { action.Register(deleteObject{}) }

func (deleteObject) Spec() action.Spec {
	return action.Spec{
		Name:     "delete-object",
		Describe: "deletes one object of the namespace (a Service, ConfigMap, Secret, ...), capturing the whole object so Undo can re-create it",
		Args: []action.Arg{
			{Name: "object", Type: action.String, Required: true, Help: "kind/name as kubectl takes it, e.g. svc/api or configmap/settings"},
			{Name: "consumers", Type: action.List, Help: "workloads (deploy/x) that resolve the object's address only at start; Active stays true until each of their containers started after the object was re-created"},
		},
		Targets:     []string{targets.KindEntry, targets.KindConfig},
		Blast:       action.BlastWorkload,
		Persistence: action.PerArtifact,
	}
}

func parse(c action.Call) (kind, name string, err error) {
	kind, name, ok := strings.Cut(c.Args.Str("object"), "/")
	if !ok || kind == "" || name == "" {
		return "", "", fmt.Errorf("object %q: want kind/name, e.g. svc/api", c.Args.Str("object"))
	}
	return kind, name, nil
}

type state struct {
	Kind, Name string
	Manifest   json.RawMessage
}

func exists(ctx context.Context, e env.Env, kind, name string) (bool, error) {
	out, err := e.Kubectl(ctx, "get", kind, name, "--ignore-not-found", "-o", "name")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// clean drops the fields the server set so the object can be created again.
func clean(doc map[string]any) {
	delete(doc, "status")
	if md, ok := doc["metadata"].(map[string]any); ok {
		for _, k := range []string{"resourceVersion", "uid", "creationTimestamp", "managedFields", "selfLink", "generation", "ownerReferences"} {
			delete(md, k)
		}
	}
}

func (deleteObject) Inject(ctx context.Context, e env.Env, c action.Call) error {
	kind, name, err := parse(c)
	if err != nil {
		return err
	}
	if !k8sfault.HasState(c.State) {
		out, err := e.Kubectl(ctx, "get", kind, name, "-o", "json")
		if err != nil {
			return err
		}
		var doc map[string]any
		if err := json.Unmarshal(out, &doc); err != nil {
			return fmt.Errorf("parse %s/%s: %w", kind, name, err)
		}
		clean(doc)
		m, _ := json.Marshal(doc)
		if err := k8sfault.WriteState(c.State, state{Kind: kind, Name: name, Manifest: m}); err != nil {
			return err
		}
	}
	_, err = e.Kubectl(ctx, "delete", kind, name, "--ignore-not-found", "--wait=true")
	return err
}

func (deleteObject) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	var st state
	have, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !have {
		return false, err
	}
	ok, err := exists(ctx, e, st.Kind, st.Name)
	if err != nil || !ok {
		return !ok, err
	}
	return staleConsumers(ctx, e, st.Kind, st.Name, c.Args.Strings("consumers"))
}

// staleConsumers: some container of a consumer workload started before the
// object's current creation, so it still holds the address it resolved then.
func staleConsumers(ctx context.Context, e env.Env, kind, name string, consumers []string) (bool, error) {
	if len(consumers) == 0 {
		return false, nil
	}
	out, err := e.Kubectl(ctx, "get", kind, name, "-o", "json")
	if err != nil {
		return false, err
	}
	var obj struct {
		Metadata struct {
			CreationTimestamp time.Time `json:"creationTimestamp"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(out, &obj); err != nil {
		return false, fmt.Errorf("parse %s/%s: %w", kind, name, err)
	}
	created := obj.Metadata.CreationTimestamp
	if created.IsZero() {
		return false, fmt.Errorf("%s/%s has no creationTimestamp", kind, name)
	}
	for _, w := range consumers {
		sel, err := k8sfault.WorkloadSelector(ctx, e, w)
		if err != nil {
			return false, err
		}
		out, err := e.Kubectl(ctx, "get", "pods", "-l", sel, "-o", "json")
		if err != nil {
			return false, err
		}
		var pods struct {
			Items []struct {
				Status struct {
					ContainerStatuses []struct {
						State struct {
							Running *struct {
								StartedAt time.Time `json:"startedAt"`
							} `json:"running"`
						} `json:"state"`
					} `json:"containerStatuses"`
				} `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal(out, &pods); err != nil {
			return false, fmt.Errorf("parse pods of %s: %w", w, err)
		}
		for _, p := range pods.Items {
			for _, cs := range p.Status.ContainerStatuses {
				if cs.State.Running != nil && cs.State.Running.StartedAt.Before(created) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// Undo re-creates the object when it is still missing.
func (deleteObject) Undo(ctx context.Context, e env.Env, c action.Call) error {
	var st state
	have, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !have {
		return err
	}
	ok, err := exists(ctx, e, st.Kind, st.Name)
	if err != nil {
		return err
	}
	if !ok {
		if _, err := e.KubectlStdin(ctx, st.Manifest, "apply", "-f", "-"); err != nil {
			return err
		}
	}
	return k8sfault.DropState(c.State)
}
