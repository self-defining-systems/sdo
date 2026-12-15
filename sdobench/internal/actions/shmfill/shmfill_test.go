package shmfill

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

// world has one pod whose /dev/shm is the node directory /shm/api-1; the
// handler fakes the node-side scripts over Files.
func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"})
	s.AddPod(conformance.Pod{Name: "api-1", Labels: map[string]string{"app": "api"}, PID: 11, Mounts: map[string]string{"/dev/shm": "/shm/api-1"}})
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if name != "docker" || len(args) < 4 {
			return nil, nil, false
		}
		key := "node1:" + args[len(args)-1]
		switch {
		case args[2] == "sh" && strings.Contains(args[4], "dd if=/dev/zero"):
			s.Files["node1:"+args[5]] = "full:" + args[6]
		case args[2] == "sh" && strings.Contains(args[4], "-s"):
			if s.Files["node1:"+args[5]] != "" {
				return []byte("yes\n"), nil, true
			}
			return []byte("no\n"), nil, true
		case args[2] == "rm":
			delete(s.Files, key)
		default:
			return nil, nil, false
		}
		return nil, nil, true
	})
	return s
}

func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: shmFill{}, World: world, Args: action.Args{"workload": "deploy/api", "percent": 100.0}})
}
