package processsignal

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: a stop lives in the running containers; a kill restarts them.
func (processSignal) Footprint(a action.Args) []action.Mark {
	if a.Str("signal") == "kill" {
		return []action.Mark{{Kind: action.Restarts, On: a.Str("workload")}}
	}
	return []action.Mark{{Kind: action.PodState, On: a.Str("workload")}}
}
