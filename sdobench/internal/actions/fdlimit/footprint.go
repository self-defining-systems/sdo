package fdlimit

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: a limit on the workload's running processes.
func (fdLimit) Footprint(a action.Args) []action.Mark {
	return []action.Mark{{Kind: action.PodState, On: a.Str("workload")}}
}
