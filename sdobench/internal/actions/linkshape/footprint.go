package linkshape

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: a qdisc in the workload's running pods.
func (linkShape) Footprint(a action.Args) []action.Mark {
	return []action.Mark{{Kind: action.PodState, On: a.Str("workload")}}
}
