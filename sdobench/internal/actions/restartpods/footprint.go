package restartpods

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: the call replaces the workload's pods.
func (restartPods) Footprint(a action.Args) []action.Mark {
	return []action.Mark{{Kind: action.Restarts, On: a.Str("workload")}}
}
