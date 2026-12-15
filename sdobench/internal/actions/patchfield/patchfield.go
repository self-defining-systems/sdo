// Package patchfield is the patch-field action: it sets, appends to or removes
// one field of any Kubernetes object (Service selector, probe, env value,
// replicas, image, resources, affinity, a custom resource) through the API, the
// way a bad change would. The exact prior value is captured first; Undo puts
// it back only if the object still holds the injected value.
package patchfield

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type patchField struct{}

func init() { action.Register(patchField{}) }

func (patchField) Spec() action.Spec {
	return action.Spec{
		Name:     "patch-field",
		Describe: "sets, appends to or removes one field of a Kubernetes object, capturing the prior value",
		Args: []action.Arg{
			{Name: "object", Type: action.String, Required: true, Help: "kind/name as kubectl takes it, e.g. svc/api or deploy/api"},
			{Name: "path", Type: action.Object, Required: true, Help: `JSON pointer ("/spec/replicas") or a list of segments; a "key=value" segment picks an array element (containers/name=api)`},
			{Name: "op", Type: action.String, Enum: []string{"set", "append", "append-item", "merge", "remove", "replace"}, Default: "set", Help: "set: value replaces the field; append: value is appended to the current string; replace: the one occurrence of find in the current string is replaced by value (undo puts find back only while value is still there, so other edits of the text are kept); append-item: value is added as the last element of the current list, or starts a one-element list when the field is absent; merge: the keys of the value object are set inside the current object, each captured on its own; remove: the field is deleted"},
			{Name: "value", Type: action.Object, Help: "the new value (set), the suffix (append) or the new substring (replace)"},
			{Name: "find", Type: action.String, Help: "replace: the substring of the current string to replace; it must occur exactly once"},
			{Name: "require", Type: action.Object, Help: `before the first inject the object must hold these values: an object of JSON pointers ("key=value" segments allowed) to the value each must hold (objects and lists: at least the given keys and elements); otherwise nothing is written. Guards an entry written for one form of an object (a chart release's layout) by that form itself`},
			{Name: "wait_rollout", Type: action.Bool, Default: false, Help: "wait for the workload's rollout after the change and after the undo"},
			{Name: "nudge", Type: action.String, Help: "workload ref (deploy/x or sts/x) whose pod controller is nudged out of its back-off after the undo; for a field that made pod creation fail (a namespace label, a quota)"},
		},
		Targets:     []string{targets.KindEntry, targets.KindProcess, targets.KindLink, targets.KindConfig, targets.KindDelivery, targets.KindPlatform, targets.KindDependency, targets.KindData},
		Blast:       action.BlastWorkload,
		Persistence: action.PerArtifact,
	}
}

// Pointer renders a path argument (a pointer string or a list of segments).
func Pointer(v any) (string, error) {
	switch p := v.(type) {
	case string:
		if !strings.HasPrefix(p, "/") {
			return "", fmt.Errorf("path %q must start with /", p)
		}
		return p, nil
	case []any:
		var b strings.Builder
		for _, seg := range p {
			s := fmt.Sprint(seg)
			if strings.Contains(s, "=") { // a selector segment is kept as written
				b.WriteString("/" + s)
				continue
			}
			b.WriteString("/" + strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1"))
		}
		return b.String(), nil
	case []string:
		l := make([]any, len(p))
		for i, s := range p {
			l[i] = s
		}
		return Pointer(l)
	}
	return "", fmt.Errorf("path: want a string or a list, got %T", v)
}

func object(c action.Call) (k8sfault.Object, error) {
	kind, name, ok := strings.Cut(c.Args.Str("object"), "/")
	if !ok || kind == "" || name == "" {
		return k8sfault.Object{}, fmt.Errorf("object %q: want kind/name", c.Args.Str("object"))
	}
	return k8sfault.Object{Kind: kind, Name: name}, nil
}

func (patchField) Inject(ctx context.Context, e env.Env, c action.Call) error {
	obj, err := object(c)
	if err != nil {
		return err
	}
	var edits []k8sfault.Edit
	if !k8sfault.HasState(c.State) {
		if err := checkRequire(ctx, e, obj, c.Args["require"]); err != nil {
			return err
		}
		p, err := Pointer(c.Args["path"])
		if err != nil {
			return err
		}
		ed := k8sfault.Edit{Path: p, Value: c.Args["value"]}
		switch c.Args.Str("op") {
		case "remove":
			edits = []k8sfault.Edit{{Path: p, Remove: true}}
		case "replace":
			find, value := c.Args.Str("find"), c.Args["value"]
			nv, ok := value.(string)
			if find == "" || !ok || nv == "" || nv == find {
				return fmt.Errorf("replace needs a non-empty find and a different non-empty string value")
			}
			edits = []k8sfault.Edit{{Path: p, Sub: &k8sfault.Substring{Old: find, New: nv}}}
		case "append":
			ed, err := appendEdit(ctx, e, obj, p, ed.Value)
			if err != nil {
				return err
			}
			edits = []k8sfault.Edit{ed}
		case "append-item":
			ed, err := appendItemEdit(ctx, e, obj, p, ed.Value)
			if err != nil {
				return err
			}
			edits = []k8sfault.Edit{ed}
		case "merge":
			kv, ok := c.Args["value"].(map[string]any)
			if !ok || len(kv) == 0 {
				return fmt.Errorf("merge needs a non-empty object value, got %T", c.Args["value"])
			}
			// An absent object (a pod template without annotations) is set
			// whole; undo removes it again.
			if _, ok, err := k8sfault.Lookup(ctx, e, obj, p); err != nil {
				return err
			} else if !ok {
				edits = []k8sfault.Edit{{Path: p, Value: kv}}
				break
			}
			keys := make([]string, 0, len(kv))
			for k := range kv {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				edits = append(edits, k8sfault.Edit{Path: p + "/" + strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1"), Value: kv[k]})
			}
		default:
			edits = []k8sfault.Edit{ed}
		}
	}
	for i := range edits {
		segs := strings.Split(strings.TrimPrefix(edits[i].Path, "/"), "/")
		edits[i].Value = stringFields(obj, segs, edits[i].Value)
		if edits[i].HasItem {
			edits[i].Item = stringFields(obj, append(append([]string{}, segs...), "-"), edits[i].Item)
		}
	}
	if err := k8sfault.PatchWithState(ctx, e, c.State, obj, edits); err != nil {
		return err
	}
	return rollout(ctx, e, c)
}

// checkRequire fails unless every pointer of require holds its value in obj.
func checkRequire(ctx context.Context, e env.Env, obj k8sfault.Object, require any) error {
	if require == nil {
		return nil
	}
	want, ok := require.(map[string]any)
	if !ok || len(want) == 0 {
		return fmt.Errorf("require: want a non-empty object of JSON pointers to values, got %T", require)
	}
	doc, err := k8sfault.Get(ctx, e, obj)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		got, found, err := k8sfault.LookupIn(doc, k)
		if err != nil || !found || !k8sfault.Holds(got, want[k]) {
			return fmt.Errorf("%s/%s: require %s = %s, got %s (written for another form of this object; nothing changed)", obj.Kind, obj.Name, k, compact(want[k]), map[bool]string{true: compact(got), false: "nothing"}[found && err == nil])
		}
	}
	return nil
}

func compact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// stringFields writes the scalars that Kubernetes types as strings as strings.
// A quoted "{{param.n}}" binds to a number (a numeric argument of another
// action needs one), but an env value, an annotation or label value and a
// ConfigMap value are strings in the API, which refuses a number there. v sits
// at path segs of obj.
func stringFields(obj k8sfault.Object, segs []string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, c := range x {
			out[k] = stringFields(obj, append(append([]string{}, segs...), k), c)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, c := range x {
			out[i] = stringFields(obj, append(append([]string{}, segs...), strconv.Itoa(i)), c)
		}
		return out
	case float64:
		if stringTyped(obj, segs) {
			return strconv.FormatFloat(x, 'f', -1, 64)
		}
	case int:
		if stringTyped(obj, segs) {
			return strconv.Itoa(x)
		}
	case bool:
		if stringTyped(obj, segs) {
			return strconv.FormatBool(x)
		}
	}
	return v
}

// stringTyped: the scalar at segs is an env value (env/<item>/value), an
// annotation or label value, a ConfigMap data value or a Secret stringData value
// (the kind is matched whatever its case or spelling).
func stringTyped(obj k8sfault.Object, segs []string) bool {
	n := len(segs)
	switch {
	case n >= 2 && (segs[n-2] == "annotations" || segs[n-2] == "labels"):
		return true
	case n >= 3 && segs[n-1] == "value" && segs[n-3] == "env":
		return true
	case n >= 2 && segs[n-2] == "data":
		return kindAlias[strings.ToLower(obj.Kind)] == "configmap"
	case n >= 2 && segs[n-2] == "stringData":
		return kindAlias[strings.ToLower(obj.Kind)] == "secret"
	}
	return false
}

// kindAlias maps the spellings kubectl accepts for the kinds a fault patches to one name.
var kindAlias = map[string]string{
	"deploy": "deployment", "deployments": "deployment", "deployment": "deployment",
	"sts": "statefulset", "statefulsets": "statefulset", "statefulset": "statefulset",
	"ds": "daemonset", "daemonsets": "daemonset", "daemonset": "daemonset",
	"svc": "service", "services": "service", "service": "service",
	"cm": "configmap", "configmaps": "configmap", "configmap": "configmap",
	"po": "pod", "pods": "pod", "pod": "pod",
	"rs": "replicaset", "replicasets": "replicaset", "replicaset": "replicaset",
	"ns": "namespace", "namespaces": "namespace", "namespace": "namespace",
	"secrets": "secret", "secret": "secret",
	"sa": "serviceaccount", "serviceaccounts": "serviceaccount", "serviceaccount": "serviceaccount",
	"pvc": "persistentvolumeclaim", "persistentvolumeclaims": "persistentvolumeclaim", "persistentvolumeclaim": "persistentvolumeclaim",
	"ing": "ingress", "ingresses": "ingress", "ingress": "ingress",
	"hpa": "horizontalpodautoscaler", "horizontalpodautoscalers": "horizontalpodautoscaler", "horizontalpodautoscaler": "horizontalpodautoscaler",
}

// normObject is the object argument (kind/name) with the kind spelled one way:
// deploy/x, deployment/x and Deployment/x name the same object.
func normObject(o string) string {
	kind, name, ok := strings.Cut(o, "/")
	if !ok {
		return o
	}
	kind = strings.ToLower(kind)
	if k, ok := kindAlias[kind]; ok {
		kind = k
	}
	return kind + "/" + name
}

// wholeValueOp: the op writes one value at its path (set, append, remove), as
// opposed to extending a list (append-item) or setting keys of an object (merge).
func wholeValueOp(a action.Args) bool {
	switch a.Str("op") {
	case "", "set", "append", "remove":
		return true
	}
	return false
}

func segments(p string) []string { return strings.Split(strings.TrimPrefix(p, "/"), "/") }

// Overlap reports whether two patch-field steps write the same field family of
// the same object: the paths are equal, or one lies inside the other (a set of
// env and a set of one env value). Object spellings are normalized.
func Overlap(a, b action.Args) bool {
	if normObject(a.Str("object")) != normObject(b.Str("object")) {
		return false
	}
	pa, err1 := Pointer(a["path"])
	pb, err2 := Pointer(b["path"])
	if err1 != nil || err2 != nil {
		return false
	}
	sa, sb := segments(pa), segments(pb)
	n := len(sa)
	if len(sb) < n {
		n = len(sb)
	}
	for i := 0; i < n; i++ {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}

// WholeValue reports whether a step's op writes a whole value (see wholeValueOp).
func WholeValue(a action.Args) bool { return wholeValueOp(a) }

// SupersededBy: a step that runs later and writes the same field family (the
// same object; equal paths, or one inside the other) takes over what an
// earlier step wrote there, so the earlier step reads active while the later
// one does: the latest edit owns the field. It holds only between steps that
// both write a whole value (set, append, remove): an append-item step extends
// a list and does not replace what an earlier set wrote (the set is read by
// its own value, as a prefix of the live list), and a merge sets keys of its
// own.
func (patchField) SupersededBy(earlier, later action.Args) bool {
	return wholeValueOp(earlier) && wholeValueOp(later) && Overlap(earlier, later)
}

// appendEdit computes the field's new value for op append: the existing
// string field gets the suffix.
func appendEdit(ctx context.Context, e env.Env, obj k8sfault.Object, p string, value any) (k8sfault.Edit, error) {
	cur, ok, err := k8sfault.Lookup(ctx, e, obj, p)
	if err != nil {
		return k8sfault.Edit{}, err
	}
	s, isStr := cur.(string)
	if !ok || !isStr {
		return k8sfault.Edit{}, fmt.Errorf("%s %s: append needs an existing string field", obj.Kind+"/"+obj.Name, p)
	}
	suffix, isStr := value.(string)
	if !isStr {
		return k8sfault.Edit{}, fmt.Errorf("%s %s: append needs a string value, got %T", obj.Kind+"/"+obj.Name, p, value)
	}
	return k8sfault.Edit{Path: p, Value: s + suffix}, nil
}

// appendItemEdit computes the field's new value for op append-item: the value
// becomes the last element of the current list; an absent field starts a list.
func appendItemEdit(ctx context.Context, e env.Env, obj k8sfault.Object, p string, value any) (k8sfault.Edit, error) {
	cur, ok, err := k8sfault.Lookup(ctx, e, obj, p)
	if err != nil {
		return k8sfault.Edit{}, err
	}
	if !ok {
		return k8sfault.Edit{Path: p, Value: []any{value}, Item: value, HasItem: true}, nil
	}
	list, isList := cur.([]any)
	if !isList {
		return k8sfault.Edit{}, fmt.Errorf("%s %s: append-item needs a list or an absent field", obj.Kind+"/"+obj.Name, p)
	}
	return k8sfault.Edit{Path: p, Value: append(append([]any{}, list...), value), Item: value, HasItem: true}, nil
}

func rollout(ctx context.Context, e env.Env, c action.Call) error {
	if !c.Args.Bool("wait_rollout") {
		return nil
	}
	_, err := e.Kubectl(ctx, "rollout", "status", c.Args.Str("object"), e.RolloutTimeout(240*time.Second))
	return err
}

func (patchField) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	return k8sfault.PatchActive(ctx, e, c.State)
}

func (patchField) Undo(ctx context.Context, e env.Env, c action.Call) error {
	res, err := k8sfault.PatchUndo(ctx, e, c.State)
	if err != nil || res.Outcome != k8sfault.Restored {
		return err
	}
	if wl := c.Args.Str("nudge"); wl != "" {
		if err := k8sfault.Nudge(ctx, e, wl); err != nil {
			return err
		}
	}
	return rollout(ctx, e, c)
}

// PreFault reads whether the object already holds every captured field's
// prior value (action.PreFaultReader).
func (patchField) PreFault(ctx context.Context, e env.Env, c action.Call) (action.PreFault, bool, error) {
	at, written, known, err := k8sfault.PatchPreFault(ctx, e, c.State)
	if err != nil || !known {
		return action.PreFault{}, false, err
	}
	return action.PreFault{At: at, Written: written, Target: c.Args.Str("object")}, true, nil
}
