package template

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mongoFaultFiles returns every shipped template and example fault that runs
// a mongo store-statement, keyed by file path.
func mongoFaultFiles(t *testing.T) map[string]*Entry {
	t.Helper()
	var paths []string
	for _, g := range []string{"../../templates/*.yaml", "../../examples/*/faults/*.yaml"} {
		m, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, m...)
	}
	out := map[string]*Entry{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		en, err := Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if en.Action == "store-statement" && en.Args["protocol"] == "mongo" {
			out[p] = en
		}
	}
	if len(out) == 0 {
		t.Fatal("no mongo store-statement faults found")
	}
	return out
}

// mongosh leaves the fields of the db.currentOp() helper's result undefined
// (db.currentOp().fsyncLock), so a lock check built on it reads "unlocked"
// forever; the command form works in the legacy shell and in mongosh.
func TestMongoFaultsDoNotReadCurrentOpHelper(t *testing.T) {
	for p, en := range mongoFaultFiles(t) {
		for _, k := range []string{"statement", "undo", "check"} {
			if s, _ := en.Args[k].(string); strings.Contains(s, ".currentOp()") {
				t.Errorf("%s: args.%s uses db.currentOp(); use db.runCommand({currentOp: 1})", p, k)
			}
		}
	}
}

// A fault that sets a collection validator must capture the prior one and
// restore it on undo, not clear it: the app may have had its own.
func TestMongoValidatorFaultsRestoreCapturedValidator(t *testing.T) {
	for p, en := range mongoFaultFiles(t) {
		st, _ := en.Args["statement"].(string)
		if !strings.Contains(st, "validator:") {
			continue
		}
		undo, _ := en.Args["undo"].(string)
		if en.Args["capture"] == nil || !strings.Contains(undo, "{{captured}}") {
			t.Errorf("%s: sets a validator but does not capture and restore the prior one", p)
		}
		if strings.Contains(undo, "validator: {}") {
			t.Errorf("%s: undo clears the validator instead of restoring the captured one", p)
		}
	}
}
