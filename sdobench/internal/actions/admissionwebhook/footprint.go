package admissionwebhook

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: a blocker or a hang stops new pods of the workload; a slow
// webhook (failure policy Ignore) only delays them.
func (admissionWebhook) Footprint(a action.Args) []action.Mark {
	w := a.Str("workload")
	out := []action.Mark{{Kind: action.Changes, On: w}}
	if a.Str("mode") != "slow" {
		out = append(out, action.Mark{Kind: action.BlocksPods, On: w})
	}
	return out
}
