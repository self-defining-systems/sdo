package httpcall

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: data behind the service it calls.
func (httpCall) Footprint(a action.Args) []action.Mark {
	return []action.Mark{{Kind: action.Data, On: "svc/" + a.Str("service")}}
}
