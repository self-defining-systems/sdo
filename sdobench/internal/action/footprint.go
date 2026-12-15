package action

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// A footprint says what one call of an action touches, so that faults can be
// composed without stepping on each other (internal/composite). It is a list
// of marks: a kind and what it is on.
type Mark struct {
	Kind string `json:"kind"`
	On   string `json:"on"` // an object ("deploy/api"), a field ("deploy/api /spec/replicas"), a resource ("disk"); "*" = the whole namespace
}

func (m Mark) String() string { return m.Kind + " " + m.On }

// Mark kinds.
const (
	// Changes: the call changes this object (or creates or deletes it).
	Changes = "changes"
	// Field: the call sets this field of an object ("<object> <JSON pointer>").
	Field = "field"
	// Rollout: the call rolls this workload out (its pods are replaced).
	Rollout = "rollout"
	// Restarts: the call restarts this workload's containers or replaces its pods.
	Restarts = "restarts"
	// BlocksPods: new pods of this workload ("*": of any workload) cannot be
	// created or started while the call is in effect.
	BlocksPods = "blocks-pods"
	// PodState: the effect lives in the running pods of this workload; a
	// replaced pod loses it until it is put back.
	PodState = "pod-state"
	// Data: the call changes data stored by this workload.
	Data = "data"
	// Shared: the call uses a resource beyond its namespace ("disk",
	// "host-cpu", "node-helper"); two calls sharing one never run at once on
	// one cluster.
	Shared = "shared"
)

// MarkKinds lists the mark kinds.
var MarkKinds = []string{Changes, Field, Rollout, Restarts, BlocksPods, PodState, Data, Shared}

// Footprinter is optional: an action that knows more about what a call
// touches than the default (FootprintOf) says so.
type Footprinter interface {
	Footprint(a Args) []Mark
}

// ExecHoster is optional: an action whose steps run commands inside the pods
// of a workload (kubectl exec) says which, so that nothing else (background
// churn, internal/churn) replaces those pods while a step may need them.
type ExecHoster interface {
	ExecsIn(a Args) []string
}

// ExecHostsOf lists the workloads one call runs commands in (none when the
// action does not say).
func ExecHostsOf(a Action, args Args) []string {
	if h, ok := a.(ExecHoster); ok {
		return h.ExecsIn(args)
	}
	return nil
}

// FootprintOf is what one call touches: the action's own Footprint when it
// has one, otherwise a mark "changes" on the object or workload its arguments
// name ("object", else "workload"). The marks are sorted and unique.
func FootprintOf(a Action, args Args) []Mark {
	var out []Mark
	if f, ok := a.(Footprinter); ok {
		out = f.Footprint(args)
	} else {
		for _, k := range []string{"object", "workload"} {
			if s := args.Str(k); s != "" {
				out = append(out, Mark{Changes, s})
				break
			}
		}
	}
	return Normalize(out)
}

// Normalize sorts marks and drops duplicates and marks with nothing to be on.
func Normalize(ms []Mark) []Mark {
	var out []Mark
	for _, m := range ms {
		if m.On != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// CheckMarks reports a mark with an unknown kind or nothing to be on.
func CheckMarks(ms []Mark) error {
	for _, m := range ms {
		if !slices.Contains(MarkKinds, m.Kind) {
			return fmt.Errorf("footprint: unknown mark kind %q (one of %s)", m.Kind, strings.Join(MarkKinds, ", "))
		}
		if strings.TrimSpace(m.On) == "" {
			return fmt.Errorf("footprint: mark %q is on nothing", m.Kind)
		}
	}
	return nil
}

// WorkloadOf is the workload part of an object reference: "deploy/api" for
// "deploy/api", "deployment/api" or "deploy/api/api" ("" for anything else).
func WorkloadOf(ref string) string {
	parts := strings.Split(ref, "/")
	if len(parts) < 2 {
		return ""
	}
	switch strings.ToLower(parts[0]) {
	case "deploy", "deployment", "deployments", "deployment.apps":
		return "deploy/" + parts[1]
	case "sts", "statefulset", "statefulsets", "statefulset.apps":
		return "sts/" + parts[1]
	case "ds", "daemonset", "daemonsets", "daemonset.apps":
		return "ds/" + parts[1]
	}
	return ""
}
