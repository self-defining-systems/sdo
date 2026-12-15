// Package k8sfault holds the cluster mechanics that fault code shares:
// finding a pod on its node (pod, node, host PID), cgroup files, netem on a
// pod's interface, captured prior state under Env.StateDir, a patch that
// remembers and restores the exact prior values, and the nudge that gets a
// pod controller out of its create back-off.
//
// Both internal/fault (the built-in faults) and internal/template (fault
// templates) build on it, so neither keeps its own copy. The package knows
// nothing about faults or templates; it imports only internal/env.
package k8sfault
