package processsignal

import (
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"})
	s.AddPod(conformance.Pod{Name: "api-1", Labels: map[string]string{"app": "api"}, PID: 11})
	s.AddPod(conformance.Pod{Name: "api-2", Labels: map[string]string{"app": "api"}, PID: 12})
	return s
}

func TestConformanceStop(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: processSignal{}, World: world,
		Args: action.Args{"workload": "deploy/api", "pods": 2.0}})
}

// kill is checked with a world whose cgroup.kill file exists; the kit allows
// a momentary effect (nothing to restore).
type killAction struct{ processSignal }

func (k killAction) Spec() action.Spec {
	s := k.processSignal.Spec()
	s.Momentary = true
	return s
}

func TestConformanceKill(t *testing.T) {
	w := func() *conformance.Sim {
		s := world()
		s.Files["node1:/sys/fs/cgroup/kubepods/pod11/cgroup.kill"] = "0"
		return s
	}
	conformance.Run(t, conformance.Case{Action: killAction{}, World: w, Args: action.Args{"workload": "deploy/api", "signal": "kill"}})
}

func TestKillIsMomentaryStopIsNot(t *testing.T) {
	if !action.IsMomentary(processSignal{}, action.Args{"signal": "kill"}) || action.IsMomentary(processSignal{}, action.Args{"signal": "stop"}) {
		t.Fatal("kill must be momentary and stop must not")
	}
}
