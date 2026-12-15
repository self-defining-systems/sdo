package all

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
)

// TestEveryActionRunsTheConformanceKit: each action directory has a test that
// calls conformance.Run, and every directory is registered here.
func TestEveryActionRunsTheConformanceKit(t *testing.T) {
	dirs, err := os.ReadDir("..")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range dirs {
		if !d.IsDir() || d.Name() == "all" {
			continue
		}
		n++
		tests, _ := filepath.Glob(filepath.Join("..", d.Name(), "*_test.go"))
		found := false
		for _, f := range tests {
			b, _ := os.ReadFile(f)
			found = found || strings.Contains(string(b), "conformance.Run(")
		}
		if !found {
			t.Errorf("internal/actions/%s: no test calls conformance.Run", d.Name())
		}
	}
	if got := len(action.All()); got != n {
		t.Errorf("%d action directories but %d registered actions: add the new one to all.go", n, got)
	}
}

// TestEveryActionDeclaresAFootprint: every action says what a call touches
// (action.Footprinter), so composites can find conflicts between faults.
func TestEveryActionDeclaresAFootprint(t *testing.T) {
	for _, a := range action.All() {
		if _, ok := a.(action.Footprinter); !ok {
			t.Errorf("%s: no Footprint (implement action.Footprinter)", a.Spec().Name)
		}
	}
}

// TestNodeReachingActionsAreNodeLevel: an action whose code execs into a node or drives docker says so
// (Spec.NodeLevel), so a lane without nodes refuses its faults instead of failing half way.
func TestNodeReachingActionsAreNodeLevel(t *testing.T) {
	for _, a := range action.All() {
		dir := filepath.Join("..", filepath.Base(reflect.TypeOf(a).PkgPath()))
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		reaches := false
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, _ := os.ReadFile(f)
			src := string(b)
			reaches = reaches || strings.Contains(src, "NodeExec") || strings.Contains(src, `"docker"`)
		}
		if reaches && !a.Spec().NodeLevel {
			t.Errorf("action %s reaches into nodes (%s) but its Spec has no NodeLevel", a.Spec().Name, dir)
		}
	}
}
