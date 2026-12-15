package deleteobject

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: the deleted object.
func (deleteObject) Footprint(a action.Args) []action.Mark {
	return []action.Mark{{Kind: action.Changes, On: a.Str("object")}}
}
