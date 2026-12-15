package cgroupthrottle

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("sts/db", map[string]string{"app": "db"})
	s.AddPod(conformance.Pod{Name: "db-0", Labels: map[string]string{"app": "db"}, PID: 7, CPULimit: "500m", Mounts: map[string]string{"/data": "/var/pv/x"}})
	s.AddPod(conformance.Pod{Name: "db-1", Labels: map[string]string{"app": "db"}, PID: 8, CPULimit: "500m", Mounts: map[string]string{"/data": "/var/pv/y"}})
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if name == "docker" && len(args) > 3 && args[2] == "sh" && strings.Contains(args[4], "readlink -f /sys/dev/block") {
			return []byte("8:0\n"), nil, true
		}
		return nil, nil, false
	})
	return s
}

func TestConformanceCPU(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: cgroupThrottle{}, World: world, Args: action.Args{"workload": "sts/db", "cpu_percent": 5.0}})
}

func TestConformanceIO(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: cgroupThrottle{}, World: world,
		Args: action.Args{"workload": "sts/db", "resource": "io", "mount_path": "/data", "pods": 2.0}})
}

func TestConformanceIOFallback(t *testing.T) {
	w := func() *conformance.Sim {
		s := world()
		delete(s.Files, "node1:/sys/fs/cgroup/kubepods/pod7/io.max")
		delete(s.Files, "node1:/sys/fs/cgroup/kubepods/pod8/io.max")
		return s
	}
	conformance.Run(t, conformance.Case{Action: cgroupThrottle{}, World: w,
		Args: action.Args{"workload": "sts/db", "resource": "io", "mount_path": "/data", "fallback_cpu_percent": 10.0}})
}
