package storestatement

import (
	"fmt"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

// settingWorld has a fake store with one setting; capture reads it, statement
// sets it to "injected" and undo puts back whatever was captured.
func settingWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("sts/db", map[string]string{"app": "db"})
	s.AddPod(conformance.Pod{Name: "db-0", Labels: map[string]string{"app": "db"}, PID: 3})
	s.Extra["setting"] = "original"
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		if name != "kubectl" || !strings.Contains(line, " exec db-0 ") {
			return nil, nil, false
		}
		switch {
		case strings.HasSuffix(line, "READ"):
			return []byte("setting " + s.Extra["setting"] + "\n"), nil, true
		case strings.HasSuffix(line, "INJECT"):
			s.Extra["setting"] = "injected"
		case strings.Contains(line, "RESTORE "):
			s.Extra["setting"] = line[strings.LastIndex(line, "RESTORE ")+len("RESTORE "):]
		case strings.HasSuffix(line, "CHECK"):
			return []byte(s.Extra["setting"] + "\n"), nil, true
		default:
			return nil, fmt.Errorf("unknown statement %s", line), true
		}
		return nil, nil, true
	})
	return s
}

func TestConformanceCapture(t *testing.T) {
	for _, proto := range []string{"redis", "mysql"} {
		t.Run(proto, func(t *testing.T) {
			conformance.Run(t, conformance.Case{Action: storeStatement{}, World: settingWorld, Args: action.Args{"workload": "sts/db", "protocol": proto,
				"statement": "INJECT", "capture": "READ", "capture_pattern": `setting (\S+)`,
				"undo": "RESTORE {{captured}}", "check": "CHECK", "check_match": "^injected$"}})
		})
	}
}

func TestDriversRegistered(t *testing.T) {
	got := strings.Join(Protocols(), ",")
	for _, p := range []string{"mysql", "postgres", "redis"} {
		if !strings.Contains(got, p) {
			t.Errorf("driver %s missing from %s", p, got)
		}
	}
	if _, err := driverFor("nosuch"); err == nil {
		t.Error("an unknown protocol must be an error")
	}
}

func TestRedisFailedReplies(t *testing.T) {
	d := redis{}
	if !d.Failed("(error) NOAUTH Authentication required.") || !d.AuthRequired("NOAUTH Authentication required.") {
		t.Error("NOAUTH must be a failed reply that asks for a password")
	}
	if d.Failed("OK") || d.Failed("maxmemory\n0") {
		t.Error("ordinary replies are not failures")
	}
}
