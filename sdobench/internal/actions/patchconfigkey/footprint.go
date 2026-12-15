package patchconfigkey

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: the ConfigMap and the data key that holds the file (two edits to
// keys of one file overlap: each writes the whole key back); a restart rolls
// the workload out.
func (patchConfigKey) Footprint(a action.Args) []action.Mark {
	obj := a.Str("object")
	out := []action.Mark{
		{Kind: action.Changes, On: obj},
		{Kind: action.Field, On: obj + " " + dataPointer(a.Str("key"))},
	}
	if a.Str("reload") == "restart" && a.Str("workload") != "" {
		out = append(out, action.Mark{Kind: action.Rollout, On: a.Str("workload")})
	}
	return out
}
