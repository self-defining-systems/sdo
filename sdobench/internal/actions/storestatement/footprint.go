package storestatement

import "github.com/self-defining-systems/sdo/sdobench/internal/action"

// Footprint: data stored by the dependency.
func (storeStatement) Footprint(a action.Args) []action.Mark {
	return []action.Mark{{Kind: action.Data, On: a.Str("workload")}}
}

// ExecsIn: every statement runs with kubectl exec in the workload's pod.
func (storeStatement) ExecsIn(a action.Args) []string {
	return []string{a.Str("workload")}
}
