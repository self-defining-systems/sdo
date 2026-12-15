package loadshape

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: the surge comes from this process and loads every node.
func (loadShape) Footprint(action.Args) []action.Mark {
	return []action.Mark{{Kind: action.Shared, On: "host-cpu"}}
}
