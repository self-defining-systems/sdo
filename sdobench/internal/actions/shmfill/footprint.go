package shmfill

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: a file in the running pods' shared memory.
func (shmFill) Footprint(a action.Args) []action.Mark {
	return []action.Mark{{Kind: action.PodState, On: a.Str("workload")}}
}
