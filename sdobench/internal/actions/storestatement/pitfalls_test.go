package storestatement

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
)

func call(protocol string, kv map[string]any) action.Args {
	a := action.Args{"workload": "sts/store", "protocol": protocol, "statement": "x", "undo": "y", "check": "z"}
	for k, v := range kv {
		a[k] = v
	}
	return a
}

// ";;" separates statements, so a shell script that holds one (a case branch)
// is split into broken scripts; the checker refuses it.
func TestCheckCallRefusesDoubleSemicolonInAShellScript(t *testing.T) {
	ss := storeStatement{}
	for _, field := range []string{"statement", "undo", "check", "capture"} {
		err := ss.CheckCall(call("shell", map[string]any{field: `case "$r" in PONG) echo 0;; *) echo 1;; esac`}))
		if err == nil || !strings.Contains(err.Error(), field) || !strings.Contains(err.Error(), ";;") {
			t.Errorf("%s: shell script with ';;' accepted or unclear: %v", field, err)
		}
	}
	if err := ss.CheckCall(call("shell", map[string]any{"check": `if [ -f /x ]; then echo 1; else echo 0; fi`})); err != nil {
		t.Errorf("a script without ';;': %v", err)
	}
	// ";;" joins statements for a store's own client: that is its use
	if err := ss.CheckCall(call("mysql", map[string]any{"statement": "FLUSH USER_RESOURCES ;; SELECT 1"})); err != nil {
		t.Errorf("statements joined with ';;' for mysql: %v", err)
	}
	// a token list quotes its tokens: ';;' inside one stays inside
	if err := ss.CheckCall(call("shell", map[string]any{"statement": []any{"echo", "a;;b"}})); err != nil {
		t.Errorf("a shell token list with ';;' inside a token: %v", err)
	}
}

func TestLintCallWarnsOnAFlatListWhoseFirstTokenHasASpace(t *testing.T) {
	ss := storeStatement{}
	_, warns := ss.LintCall(call("redis", map[string]any{"statement": []any{"CONFIG SET dir /proc", "BGSAVE"}}))
	if len(warns) != 1 || !strings.Contains(warns[0], "statement") || !strings.Contains(warns[0], "separate statements") {
		t.Fatalf("warnings %v", warns)
	}
	for name, v := range map[string]any{
		"an argv":              []any{"CONFIG", "SET", "dir", "/proc"},
		"a list of lists":      []any{[]any{"CONFIG", "SET", "dir", "/proc"}, []any{"BGSAVE"}},
		"a list of statements": []any{"CONFIG SET dir /proc", []any{"BGSAVE"}},
		"one token":            []any{"SELECT 1"},
		"a string":             "CONFIG SET dir /proc ;; BGSAVE",
	} {
		if _, warns := ss.LintCall(call("redis", map[string]any{"undo": v})); len(warns) > 0 {
			t.Errorf("%s: warned: %v", name, warns)
		}
	}
}

func TestLintCallReportsTheShellPitfallAsAnError(t *testing.T) {
	errs, _ := storeStatement{}.LintCall(call("shell", map[string]any{"check": `case "$r" in PONG) echo 0;; esac`}))
	if len(errs) != 1 {
		t.Fatalf("errors %v", errs)
	}
}
