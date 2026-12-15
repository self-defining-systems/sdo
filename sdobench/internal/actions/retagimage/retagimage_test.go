package retagimage

import (
	"slices"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/web", map[string]string{"app": "web"}, map[string]any{"name": "web", "image": "reg/web:dev"})
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		switch {
		case name == "docker" && len(args) > 0 && args[0] == "tag":
			return nil, nil, true
		case name == "kind" && strings.Join(args[:2], " ") == "load docker-image":
			return nil, nil, true
		}
		return nil, nil, false
	})
	return s
}

func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: retagImage{}, World: world,
		Args: action.Args{"workload": "deploy/web", "container": "web", "tag": "3f9c0a11d2"},
		Tamper: func(s *conformance.Sim) {
			cs := s.Objects["deploy/web"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
			cs[0].(map[string]any)["image"] = "reg/web:fixed"
		}})
}

func TestRepository(t *testing.T) {
	for in, want := range map[string]string{"reg/web:dev": "reg/web", "localhost:5000/web:1": "localhost:5000/web", "web": "web", "reg/web@sha256:ab": "reg/web"} {
		if got := repository(in); got != want {
			t.Errorf("repository(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFootprint(t *testing.T) {
	fp := action.FootprintOf(retagImage{}, action.Args{"workload": "deploy/web", "container": "web", "tag": "x"})
	if !slices.Contains(fp, action.Mark{Kind: action.Rollout, On: "deploy/web"}) {
		t.Fatalf("footprint %v has no rollout", fp)
	}
}
