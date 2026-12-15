package storestatement

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

// consulWorld has a fake consul agent with one registration "srv-a" behind sh.
func consulWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/consul", map[string]string{"app": "consul"})
	s.AddPod(conformance.Pod{Name: "consul-0", Labels: map[string]string{"app": "consul"}, PID: 5})
	s.Extra["srv-a"] = "registered"
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		if name != "kubectl" || !strings.Contains(line, " exec consul-0 -- sh -c ") {
			return nil, nil, false
		}
		switch args[len(args)-1] {
		case "consul services deregister -id=srv-a":
			delete(s.Extra, "srv-a")
		case "consul services register -name=srv-a":
			s.Extra["srv-a"] = "registered"
		case `consul catalog services | grep -qx srv-a && echo 0 || echo 1`:
			if s.Extra["srv-a"] == "" {
				return []byte("1\n"), nil, true
			}
			return []byte("0\n"), nil, true
		default:
			return nil, nil, false
		}
		return nil, nil, true
	})
	return s
}

func TestConformanceConsul(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: storeStatement{}, World: consulWorld, Args: action.Args{"workload": "deploy/consul", "protocol": "consul",
		"statement": "consul services deregister -id=srv-a",
		"undo":      "consul services register -name=srv-a",
		"check":     `consul catalog services | grep -qx srv-a && echo 0 || echo 1`}})
}
