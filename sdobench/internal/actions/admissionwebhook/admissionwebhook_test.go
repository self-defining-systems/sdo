package admissionwebhook

import (
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"})
	s.Objects["rs/api-1"] = map[string]any{"metadata": map[string]any{"name": "api-1", "labels": map[string]any{"app": "api"}}}
	return s
}

func TestConformanceBlocker(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: admissionWebhook{}, World: world, Args: action.Args{"workload": "deploy/api"}})
}

func TestConformanceSlow(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: admissionWebhook{}, World: world, Args: action.Args{"workload": "deploy/api", "mode": "slow", "timeout_s": 10.0}})
}

func TestConformanceHang(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: admissionWebhook{}, World: world, Args: action.Args{"workload": "deploy/api", "mode": "hang", "timeout_s": 3.0}})
}
