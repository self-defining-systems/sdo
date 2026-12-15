package fdlimit

import (
	"fmt"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func limitsFile(soft, hard string) string {
	return fmt.Sprintf("Limit                     Soft Limit           Hard Limit           Units\nMax cpu time              unlimited            unlimited            seconds\nMax open files            %s                 %s              files\n", soft, hard)
}

// world has one pod whose container runs two processes; prlimit rewrites /proc/PID/limits.
func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"})
	s.AddPod(conformance.Pod{Name: "api-1", Labels: map[string]string{"app": "api"}, PID: 11})
	s.Files["node1:/sys/fs/cgroup/kubepods/pod11/cgroup.procs"] = "11\n12"
	s.Files["node1:/proc/11/limits"] = limitsFile("1024", "1048576")
	s.Files["node1:/proc/12/limits"] = limitsFile("4096", "1048576")
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if name != "docker" || len(args) < 6 || args[2] != "prlimit" {
			return nil, nil, false
		}
		pid := args[4]
		v := strings.TrimPrefix(args[5], "--nofile=")
		soft, hard, _ := strings.Cut(v, ":")
		s.Files["node1:/proc/"+pid+"/limits"] = limitsFile(soft, hard)
		return nil, nil, true
	})
	return s
}

func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: fdLimit{}, World: world, Args: action.Args{"workload": "deploy/api", "nofile": 16.0}})
}

func TestParseLimits(t *testing.T) {
	soft, hard, err := ParseLimits(limitsFile("1024", "524288"))
	if err != nil || soft != "1024" || hard != "524288" {
		t.Fatalf("%q %q %v", soft, hard, err)
	}
	if _, _, err := ParseLimits("nothing"); err == nil {
		t.Fatal("a missing row must be an error")
	}
}

func TestOnlySoftLimitChanges(t *testing.T) {
	s := world()
	a := fdLimit{}
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	c := action.Call{Args: action.Args{"workload": "deploy/api", "nofile": 16.0, "pods": 1.0}, State: t.TempDir() + "/state.json"}
	if err := a.Inject(t.Context(), e, c); err != nil {
		t.Fatal(err)
	}
	if got := s.Files["node1:/proc/11/limits"]; !strings.Contains(got, "16 ") || !strings.Contains(got, "1048576") {
		t.Errorf("limits after inject: %s", got)
	}
}
