package patchedimage

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: the container image of the workload, set in a rollout.
func (patchedImage) Footprint(a action.Args) []action.Mark {
	w := a.Str("workload")
	return []action.Mark{{Kind: action.Changes, On: w}, {Kind: action.Field, On: w + " " + imagePath(action.Call{Args: a})}, {Kind: action.Rollout, On: w}}
}
