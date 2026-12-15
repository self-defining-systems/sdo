package cgroupthrottle

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: a limit on the workload's running containers; IO limits share the nodes' disk.
func (cgroupThrottle) Footprint(a action.Args) []action.Mark {
	out := []action.Mark{{Kind: action.PodState, On: a.Str("workload")}}
	if a.Str("resource") == "io" {
		out = append(out, action.Mark{Kind: action.Shared, On: "disk"})
	}
	return out
}
