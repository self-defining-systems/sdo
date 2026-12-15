package connectionhold

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: connections held inside the dependency's pod by a helper on the node.
func (connectionHold) Footprint(a action.Args) []action.Mark {
	return []action.Mark{{Kind: action.PodState, On: a.Str("workload")}, {Kind: action.Shared, On: "node-helper"}}
}
