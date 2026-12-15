package storestatement

import (
	"fmt"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

// world has a fake store with one value "qty" behind psql and redis-cli.
func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("sts/db", map[string]string{"app": "db"})
	s.AddPod(conformance.Pod{Name: "db-0", Labels: map[string]string{"app": "db"}, PID: 3})
	s.Extra["qty"] = "5"
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		if name != "kubectl" || !strings.Contains(line, " exec db-0 ") {
			return nil, nil, false
		}
		switch {
		case strings.HasSuffix(line, "NEGATE"), strings.HasSuffix(line, "-c NEGATE"):
			s.Extra["qty"] = "-" + strings.TrimPrefix(s.Extra["qty"], "-")
		case strings.HasSuffix(line, "RESTORE"):
			s.Extra["qty"] = strings.TrimPrefix(s.Extra["qty"], "-")
		case strings.HasSuffix(line, "CHECK"):
			n := 0
			if strings.HasPrefix(s.Extra["qty"], "-") {
				n = 1
			}
			return []byte(fmt.Sprintf("(integer) %d\n", n)), nil, true
		default:
			return nil, fmt.Errorf("unknown statement %s", line), true
		}
		return nil, nil, true
	})
	return s
}

func TestConformancePostgres(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: storeStatement{}, World: world, Args: action.Args{"workload": "sts/db", "protocol": "postgres",
		"user": "u", "database": "d", "statement": "NEGATE", "undo": "RESTORE", "check": "CHECK"}})
}

func TestConformanceRedis(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: storeStatement{}, World: world, Args: action.Args{"workload": "sts/db", "protocol": "redis",
		"statement": "NEGATE", "undo": "RESTORE", "check": "CHECK"}})
}

// A statement that writes nothing ('true') is the documented cleanup step
// (statement: 'true', check: 'echo 1', undo: <the cleanup>): its check is a
// constant, so it is not fault state. It counts as momentary, so Active and
// ResidueActive read the entry's real state steps, not a check that always
// holds (a lane's post-run safety check read such entries as never undone).
func TestNoopStatementIsACleanupNotState(t *testing.T) {
	s := storeStatement{}
	for _, c := range []struct {
		args action.Args
		want bool
	}{
		{action.Args{"statement": "true", "check": "echo 1", "undo": "mc flush_all"}, true},
		{action.Args{"statement": " true ", "check": "echo 1"}, true},
		{action.Args{"statement": []any{"true"}, "check": "echo 1"}, true},
		{action.Args{"statement": "FLUSHALL", "check": "DBSIZE"}, false},
		{action.Args{"statement": "set k 0", "check": "get k", "momentary": true}, true},
		{action.Args{"statement": "set k 0", "check": "get k"}, false},
		{action.Args{"statement": []any{true}, "check": "echo 1"}, true},
		{action.Args{"statement": true, "check": "echo 1"}, false}, // a bare bool is not a statement the parser takes
		{action.Args{"statement": "true", "check": "get k", "captures": []any{"k"}}, false},
		{action.Args{"statement": "true", "check": "echo 1", "capture": "get k"}, false},
		{action.Args{"statement": "true", "check": "echo 1", "effect": "get k"}, false},
	} {
		if got := s.MomentaryWith(c.args); got != c.want {
			t.Errorf("MomentaryWith(%v) = %v, want %v", c.args, got, c.want)
		}
	}
}
