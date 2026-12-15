package connectionhold

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

// world fakes the node side: building the helper writes a file; the start
// script records a running helper in the pod's namespace; stop removes it.
func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("sts/db", map[string]string{"app": "db"})
	s.AddPod(conformance.Pod{Name: "db-0", Labels: map[string]string{"app": "db"}, PID: 21})
	s.Objects["secret/db"] = map[string]any{"metadata": map[string]any{"name": "db"}, "data": map[string]any{"PW": "c2VjcmV0"}}
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		switch {
		case name == "env":
			for i, a := range args {
				if a == "-o" {
					_ = os.MkdirAll(filepath.Dir(args[i+1]), 0o755)
					_ = os.WriteFile(args[i+1], []byte("bin"), 0o755)
				}
			}
			return nil, nil, true
		case name == "kubectl" && strings.Contains(line, "get nodes"):
			return []byte("node1"), nil, true
		case name == "docker" && strings.Contains(line, "uname -m"):
			return []byte("x86_64\n"), nil, true
		case name == "docker" && strings.Contains(line, "cat > "+helperPath+".new"):
			return nil, nil, true
		case name == "docker" && len(args) > 4 && args[3] == "-c" && args[4] == startScript:
			if args[5] != "secret" && !strings.Contains(line, "-protocol tcp") {
				return nil, nil, true // no password: refuse to start (tcp needs none)
			}
			s.Extra["helper"] = "netns-of-" + args[7]
			return nil, nil, true
		case name == "docker" && len(args) > 4 && args[3] == "-c" && args[4] == activeScript:
			if s.Extra["helper"] == "netns-of-"+args[6] {
				return []byte("yes\n"), nil, true
			}
			return []byte("no\n"), nil, true
		case name == "docker" && len(args) > 4 && args[3] == "-c" && args[4] == stopScript:
			delete(s.Extra, "helper")
			return nil, nil, true
		}
		return nil, nil, false
	})
	return s
}

func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: connectionHold{}, World: world, Args: action.Args{"workload": "sts/db", "port": 5432.0,
		"protocol": "postgres", "user": "u", "database": "d", "password_secret": "db#PW"}})
}

// TestConformanceTCP covers the handshake-free mode: any TCP server, no login.
func TestConformanceTCP(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: connectionHold{}, World: world, Args: action.Args{"workload": "sts/db", "port": 9090.0,
		"protocol": "tcp", "connections": 4000.0, "evict": false}})
}
