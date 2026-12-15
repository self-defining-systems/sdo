package patchfield

import (
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
)

// Footprint: the object and the field(s) it sets; a change under a
// workload's pod template rolls the workload out; a pod-security label on the
// namespace stops new pods of every workload that does not meet it.
func (patchField) Footprint(a action.Args) []action.Mark {
	obj := a.Str("object")
	out := []action.Mark{{Kind: action.Changes, On: obj}}
	p, err := Pointer(a["path"])
	if err != nil {
		return out
	}
	paths := []string{p}
	if kv, ok := a["value"].(map[string]any); ok && a.Str("op") == "merge" {
		paths = paths[:0]
		for k := range kv {
			paths = append(paths, p+"/"+strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1"))
		}
		sort.Strings(paths)
	}
	for _, x := range paths {
		out = append(out, action.Mark{Kind: action.Field, On: obj + " " + x})
	}
	if w := action.WorkloadOf(obj); w != "" && strings.HasPrefix(p, "/spec/template/") {
		out = append(out, action.Mark{Kind: action.Rollout, On: w})
	}
	if strings.HasPrefix(obj, "ns/") || strings.HasPrefix(obj, "namespace/") {
		if strings.Contains(p, "pod-security.kubernetes.io") {
			out = append(out, action.Mark{Kind: action.BlocksPods, On: "*"})
		}
	}
	return out
}
