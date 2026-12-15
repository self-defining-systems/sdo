package admissionmutator

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: new pods of the workload are rewritten so they cannot work.
func (admissionMutator) Footprint(a action.Args) []action.Mark {
	w := a.Str("workload")
	return []action.Mark{{Kind: action.Changes, On: w}, {Kind: action.BlocksPods, On: w}}
}
