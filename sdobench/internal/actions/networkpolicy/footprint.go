package networkpolicy

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: a policy on the workload's egress.
func (networkPolicy) Footprint(a action.Args) []action.Mark {
	return []action.Mark{{Kind: action.Changes, On: a.Str("workload")}}
}
