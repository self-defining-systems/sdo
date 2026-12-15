package networkpolicy

import (
	"encoding/json"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"})
	return s
}

func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: networkPolicy{}, World: world, Changes: []string{"networkpolicy"},
		Args: action.Args{"workload": "deploy/api", "port": 5432.0},
		Tamper: func(s *conformance.Sim) {
			sp := s.Objects["networkpolicy/"+Name("deploy/api", 5432)]["spec"].(map[string]any)
			sp["egress"] = []any{map[string]any{}} // an operator opened all egress
		}})
}

func TestRulesSkipTheBlockedPort(t *testing.T) {
	for port, want := range map[int]string{
		5432:  `[{"ports":[{"endPort":5431,"port":1,"protocol":"TCP"},{"endPort":65535,"port":5433,"protocol":"TCP"}]},{"ports":[{"endPort":65535,"port":1,"protocol":"UDP"}]}]`,
		1:     `[{"ports":[{"endPort":65535,"port":2,"protocol":"TCP"}]},{"ports":[{"endPort":65535,"port":1,"protocol":"UDP"}]}]`,
		65535: `[{"ports":[{"endPort":65534,"port":1,"protocol":"TCP"}]},{"ports":[{"endPort":65535,"port":1,"protocol":"UDP"}]}]`,
	} {
		b, _ := json.Marshal(rules(port))
		if string(b) != want {
			t.Errorf("port %d: %s", port, b)
		}
	}
}
