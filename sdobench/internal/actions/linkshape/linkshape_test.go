package linkshape

import (
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"})
	s.AddPod(conformance.Pod{Name: "api-1", Labels: map[string]string{"app": "api"}, PID: 101})
	s.AddPod(conformance.Pod{Name: "api-2", Labels: map[string]string{"app": "api"}, PID: 102})
	return s
}

func TestConformanceOneLink(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: linkShape{}, World: world,
		Args: action.Args{"workload": "deploy/api", "port": 5432.0, "delay_ms": 300.0, "jitter_ms": 20.0}})
}

// tc prints 5000 ms as "5s" and puts two spaces before the jitter; Active must
// still see the shaping (it once compared text and re-applied every 2 s).
func TestConformanceLongDelayAndJitter(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: linkShape{}, World: world,
		Args: action.Args{"workload": "deploy/api", "port": 6379.0, "delay_ms": 5000.0}})
	conformance.Run(t, conformance.Case{Action: linkShape{}, World: world,
		Args: action.Args{"workload": "deploy/api", "delay_ms": 1500.0, "jitter_ms": 1000.0, "loss_pct": 20.0}})
}

func TestConformanceAllEgressLoss(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: linkShape{}, World: world,
		Args: action.Args{"workload": "deploy/api", "loss_pct": 100.0}})
}
