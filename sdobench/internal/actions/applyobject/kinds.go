package applyobject

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

// kindInfo describes a captured kind: the object kinds whose spec the cluster
// does not rewrite after creation, so the injected spec can be read back and
// compared. Quota, autoscaler and pod stay on the plain
// create-and-delete path (their specs or statuses move on their own).
type kindInfo struct {
	Resource string // kubectl resource name (also the Objects key in the Sim)
	Kind     string // the manifest's kind
	// Selector is where the object's pod selector lives in its spec ("" none).
	Selector string
}

var captured = map[string]kindInfo{
	"networkpolicy":       {"networkpolicy", "NetworkPolicy", "podSelector"},
	"poddisruptionbudget": {"poddisruptionbudget", "PodDisruptionBudget", "selector"},
	"ingress":             {"ingress", "Ingress", ""},
	"limitrange":          {"limitrange", "LimitRange", ""},
}

var capturedAlias = map[string]string{"netpol": "networkpolicy", "networkpolicies": "networkpolicy", "pdb": "poddisruptionbudget",
	"poddisruptionbudgets": "poddisruptionbudget", "ing": "ingress", "ingresses": "ingress", "limitranges": "limitrange"}

func capturedKind(arg string) (kindInfo, bool) {
	arg = strings.ToLower(arg)
	if a, ok := capturedAlias[arg]; ok {
		arg = a
	}
	k, ok := captured[arg]
	return k, ok
}

// CheckCall refuses a manifest that is not the kind it says, offline (fault
// check renders it) and before anything is applied.
func (applyObject) CheckCall(a action.Args) error {
	k, ok := capturedKind(a.Str("kind"))
	if !ok {
		return nil
	}
	m, ok := a["manifest"].(map[string]any)
	if !ok {
		return nil
	}
	if got, _ := m["kind"].(string); got != k.Kind {
		return fmt.Errorf("apply-object: kind %s needs a manifest of kind %s, got %q", a.Str("kind"), k.Kind, got)
	}
	if _, err := nameOf(action.Call{Args: a}); err != nil {
		return err
	}
	if sel := a.Str("selects"); sel != "" && k.Selector == "" {
		return fmt.Errorf("apply-object: selects does not apply to %s", k.Kind)
	}
	return nil
}

// capturedState is what Inject keeps outside the namespace.
type capturedState struct {
	Resource, Name string
	Existed        bool            // an object of that name was there before: it is patched, not created
	Prior          json.RawMessage // that object without its server-set fields
	Applied        json.RawMessage // the spec read back right after the apply (defaults included); empty until then
}

func norm(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

// clean drops the fields the server set so an object can be put back.
func clean(doc map[string]any) {
	delete(doc, "status")
	if md, ok := doc["metadata"].(map[string]any); ok {
		for _, k := range []string{"resourceVersion", "uid", "creationTimestamp", "managedFields", "selfLink", "generation"} {
			delete(md, k)
		}
	}
}

// live reads the object; nil when it does not exist.
func live(ctx context.Context, e env.Env, resource, name string) (map[string]any, error) {
	out, err := e.Kubectl(ctx, "get", resource, name, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, k8sfault.IgnoreNotFound(err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return nil, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("parse %s/%s: %w", resource, name, err)
	}
	return doc, nil
}

// put writes doc over whatever is there: a replace carrying the live
// resourceVersion when the object exists (exact, not a three-way merge), an
// apply (create) when it does not.
func put(ctx context.Context, e env.Env, resource string, doc map[string]any, cur map[string]any) error {
	md, _ := doc["metadata"].(map[string]any)
	name, _ := md["name"].(string)
	for try := 0; ; try++ {
		verb := "apply"
		if cur != nil {
			verb = "replace"
			if cmd, _ := cur["metadata"].(map[string]any); cmd != nil {
				if rv, ok := cmd["resourceVersion"]; ok {
					md["resourceVersion"] = rv
				}
			}
		}
		b, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		_, err = e.KubectlStdin(ctx, b, verb, "-f", "-")
		if err == nil || cur == nil || try >= 2 || !strings.Contains(err.Error(), "Conflict") {
			return err
		}
		// the object changed since it was read: read it again and retry with the fresh version
		if cur, err = live(ctx, e, resource, name); err != nil || cur == nil {
			return err
		}
	}
}

func specOf(doc map[string]any) any { return norm(doc["spec"]) }

func (a applyObject) injectCaptured(ctx context.Context, e env.Env, c action.Call, k kindInfo) error {
	if err := a.CheckCall(c.Args); err != nil {
		return err
	}
	name, _ := nameOf(c)
	cur, err := live(ctx, e, k.Resource, name)
	if err != nil {
		return err
	}
	var st capturedState
	have, err := k8sfault.LoadState(c.State, &st)
	if err != nil {
		return err
	}
	if !have {
		st = capturedState{Resource: k.Resource, Name: name}
		if cur != nil {
			prior := norm(cur).(map[string]any)
			clean(prior)
			st.Existed = true
			st.Prior, _ = json.Marshal(prior)
		}
		if err := k8sfault.WriteState(c.State, st); err != nil {
			return err
		}
	} else if st.read() {
		if cur != nil && reflect.DeepEqual(specOf(cur), decode(st.Applied)) {
			return nil // already in place
		}
		// Applied by us, and not what we applied any more (or gone): someone
		// else changed or removed it. Never write over that.
		return fmt.Errorf("%s/%s: %w", k.Resource, name, action.ErrOperatorActed)
	}
	m := norm(c.Args["manifest"]).(map[string]any)
	md, _ := m["metadata"].(map[string]any)
	md["namespace"] = e.Namespace
	if err := put(ctx, e, k.Resource, m, cur); err != nil {
		return err
	}
	after, err := live(ctx, e, k.Resource, name)
	if err != nil {
		return err
	}
	if after == nil {
		return fmt.Errorf("%s/%s is gone right after it was applied", k.Resource, name)
	}
	st.Applied, _ = json.Marshal(specOf(after))
	return k8sfault.WriteState(c.State, st)
}

// read reports whether Inject read the applied spec back (a nil RawMessage is stored as null).
func (st capturedState) read() bool { return len(st.Applied) > 0 && string(st.Applied) != "null" }

func decode(raw json.RawMessage) any {
	var v any
	_ = json.Unmarshal(raw, &v)
	return v
}

func (a applyObject) activeCaptured(ctx context.Context, e env.Env, c action.Call, k kindInfo) (bool, error) {
	var st capturedState
	have, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !have || !st.read() {
		return false, err
	}
	cur, err := live(ctx, e, st.Resource, st.Name)
	if err != nil || cur == nil {
		return false, err
	}
	spec := specOf(cur)
	if !reflect.DeepEqual(spec, decode(st.Applied)) {
		return false, nil
	}
	if k.Selector == "" {
		return true, nil
	}
	return selectsPods(ctx, e, spec, k.Selector, c.Args.Str("selects"))
}

// Undo puts the prior object back, or deletes what Inject created, only while
// the live spec still holds what Inject applied: an operator's own change (or
// delete) is left alone.
func (a applyObject) undoCaptured(ctx context.Context, e env.Env, c action.Call, k kindInfo) error {
	var st capturedState
	have, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !have {
		return err
	}
	cur, err := live(ctx, e, st.Resource, st.Name)
	if err != nil {
		return err
	}
	// An empty Applied means Inject stopped before it read the object back: the
	// apply may or may not have happened, so the live object is ours to restore.
	if cur != nil && (!st.read() || reflect.DeepEqual(specOf(cur), decode(st.Applied))) {
		if st.Existed {
			var prior map[string]any
			if err := json.Unmarshal(st.Prior, &prior); err != nil {
				return err
			}
			if err := put(ctx, e, st.Resource, prior, cur); err != nil {
				return err
			}
		} else if _, err := e.Kubectl(ctx, "delete", st.Resource, st.Name, "--ignore-not-found", "--wait=false"); err != nil {
			return err
		}
		if wl := c.Args.Str("nudge"); wl != "" {
			if err := k8sfault.Nudge(ctx, e, wl); err != nil {
				return err
			}
		}
	}
	return k8sfault.DropState(c.State)
}

// selector renders a label selector (matchLabels, matchExpressions) as
// kubectl -l takes it; "" selects every pod; ok is false for a selector that
// cannot be rendered.
func selector(sel map[string]any) (string, bool) {
	var parts []string
	labels, _ := sel["matchLabels"].(map[string]any)
	for k, v := range labels {
		parts = append(parts, fmt.Sprintf("%s=%v", k, v))
	}
	exprs, _ := sel["matchExpressions"].([]any)
	for _, x := range exprs {
		m, _ := x.(map[string]any)
		key, _ := m["key"].(string)
		var vals []string
		vs, _ := m["values"].([]any)
		for _, v := range vs {
			vals = append(vals, fmt.Sprint(v))
		}
		switch op, _ := m["operator"].(string); op {
		case "In":
			parts = append(parts, fmt.Sprintf("%s in (%s)", key, strings.Join(vals, ",")))
		case "NotIn":
			parts = append(parts, fmt.Sprintf("%s notin (%s)", key, strings.Join(vals, ",")))
		case "Exists":
			parts = append(parts, key)
		case "DoesNotExist":
			parts = append(parts, "!"+key)
		default:
			return "", false // an operator we cannot render selects nothing, never everything
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, ","), true
}

// selectsPods reports whether the spec's pod selector matches a running pod:
// one of workload's when given, else any. An object that selects nothing has
// no effect, however present it is.
func selectsPods(ctx context.Context, e env.Env, spec any, field, workload string) (bool, error) {
	m, _ := spec.(map[string]any)
	sel, _ := m[field].(map[string]any)
	var pods []k8sfault.Pod
	var err error
	s, ok := selector(sel)
	if !ok {
		return false, nil
	}
	if s != "" {
		pods, err = k8sfault.LivePods(ctx, e, s, "")
	} else {
		pods, err = livePodsAll(ctx, e)
	}
	if err != nil || len(pods) == 0 || workload == "" {
		return len(pods) > 0, err
	}
	mine, err := k8sfault.WorkloadPods(ctx, e, workload, "")
	if err != nil {
		return false, err
	}
	for _, p := range pods {
		for _, q := range mine {
			if p.Name == q.Name {
				return true, nil
			}
		}
	}
	return false, nil
}

func livePodsAll(ctx context.Context, e env.Env) ([]k8sfault.Pod, error) {
	out, err := e.Kubectl(ctx, "get", "pods", "-o", "json")
	if err != nil {
		return nil, err
	}
	return k8sfault.ParsePods(out, "")
}
