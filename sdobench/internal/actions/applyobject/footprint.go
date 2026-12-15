package applyobject

import (
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
)

// Footprint: the object it creates (a policy or budget also marks the workload it selects); a quota or limit range stops new pods of
// every workload; an autoscaler changes the workload it scales; a pinned pod
// shares its workload's node.
func (applyObject) Footprint(a action.Args) []action.Mark {
	kind := strings.ToLower(a.Str("kind"))
	m, _ := a["manifest"].(map[string]any)
	md, _ := m["metadata"].(map[string]any)
	name, _ := md["name"].(string)
	if k, ok := capturedKind(kind); ok {
		kind = k.Resource
	}
	out := []action.Mark{{Kind: action.Changes, On: kind + "/" + name}}
	switch kind {
	case "networkpolicy", "poddisruptionbudget":
		// Traffic to, or evictions of, the selected workload change while it is in effect.
		out = append(out, action.Mark{Kind: action.Changes, On: action.WorkloadOf(a.Str("selects"))})
	case "resourcequota", "quota", "limitrange", "limits":
		out = append(out, action.Mark{Kind: action.BlocksPods, On: "*"})
	case "hpa", "horizontalpodautoscaler":
		spec, _ := m["spec"].(map[string]any)
		ref, _ := spec["scaleTargetRef"].(map[string]any)
		k, _ := ref["kind"].(string)
		n, _ := ref["name"].(string)
		out = append(out, action.Mark{Kind: action.Changes, On: action.WorkloadOf(strings.ToLower(k) + "/" + n)})
	}
	if w := a.Str("colocate_with"); w != "" {
		out = append(out, action.Mark{Kind: action.PodState, On: w})
	}
	return out
}
