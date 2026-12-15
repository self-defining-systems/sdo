package storestatement

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// argvWorld has one pod and a handler that records the exact argv of every
// "redis-cli" invocation (not the joined line), so a test can tell a
// statement given as a list was passed through untouched.
func argvWorld() (*conformance.Sim, *[][]string) {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/cache", map[string]string{"app": "cache"})
	s.AddPod(conformance.Pod{Name: "cache-1", Labels: map[string]string{"app": "cache"}, PID: 5})
	var seen [][]string
	s.Handlers = append(s.Handlers, func(_ *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if name != "kubectl" {
			return nil, nil, false
		}
		handled := false
		for i, a := range args {
			if a == "redis-cli" {
				cp := append([]string(nil), args[i+1:]...)
				seen = append(seen, cp)
				handled = true
				break
			}
		}
		if !handled {
			return nil, nil, false
		}
		return []byte("OK"), nil, true
	})
	return s, &seen
}

func TestRunStatementAsArgvIsNotReparsed(t *testing.T) {
	s, seen := argvWorld()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	a := action.Args{"workload": "deploy/cache", "protocol": "redis"}

	// A Lua script with embedded spaces and a quote: only safe as one token
	// when the statement is given as a list and never re-split.
	script := `return redis.call('set', KEYS[1], "a value with spaces")`
	stmt := []any{"EVAL", script, "1", "mykey"}
	if _, err := Run(t.Context(), e, a, stmt); err != nil {
		t.Fatal(err)
	}
	if len(*seen) != 1 {
		t.Fatalf("expected one redis-cli call, got %d", len(*seen))
	}
	got := (*seen)[0]
	want := []string{"EVAL", script, "1", "mykey"}
	if len(got) != len(want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("argv[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestRunMultipleStatementsAsListOfLists(t *testing.T) {
	s, seen := argvWorld()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	a := action.Args{"workload": "deploy/cache", "protocol": "redis"}

	stmt := []any{
		[]any{"SET", "a", "one two"},
		"GET a", // legacy plain-text form in the same list
	}
	if _, err := Run(t.Context(), e, a, stmt); err != nil {
		t.Fatal(err)
	}
	if len(*seen) != 2 {
		t.Fatalf("expected two redis-cli calls, got %d: %v", len(*seen), *seen)
	}
	if got := (*seen)[0]; len(got) != 3 || got[2] != "one two" {
		t.Errorf("first call argv = %q, want [SET a \"one two\"]", got)
	}
	if got := (*seen)[1]; len(got) != 2 || got[0] != "GET" || got[1] != "a" {
		t.Errorf("second call argv = %q, want [GET a]", got)
	}
}

func TestParseStatementsLegacyString(t *testing.T) {
	ss, err := parseStatements(`CONFIG SET maxmemory 1 ;; CONFIG SET maxmemory-policy noeviction`)
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 2 || ss[0].Argv != nil || ss[1].Argv != nil {
		t.Fatalf("got %+v", ss)
	}
	if !strings.HasPrefix(ss[0].Text, "CONFIG SET maxmemory 1") {
		t.Errorf("first statement: %q", ss[0].Text)
	}
}

func TestParseStatementsRejectsBadShapes(t *testing.T) {
	if _, err := parseStatements(map[string]any{"x": 1}); err == nil {
		t.Error("a map must be rejected")
	}
	if _, err := parseStatements([]any{[]any{"ok"}, 5}); err == nil {
		t.Error("a non-string, non-list element must be rejected")
	}
}
