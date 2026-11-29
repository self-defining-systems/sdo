package runtime

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// compositionSettingReads are the settings and derived selections that choose a swappable part. Only the
// composition root (composition*.go) may read them; every other runtime file receives the part it builds.
var (
	// compositionSettingsConstants are settings identifiers that name a choice.
	compositionSettingsConstantPrefixes = []string{"Mode", "Playbooks", "Findings", "Incidents", "Detectors"}
	// compositionSelectors are field selectors that carry a choice, whatever their receiver.
	compositionSelectors = map[string]bool{"ExternalClues": true, "ExternalIncidentsOnly": true, "WatchOnly": true, "Selected": true}
	// compositionResponseFields are settings.Response fields that carry a choice (read as X.Response.<field>).
	compositionResponseFields = map[string]bool{"Playbooks": true, "Findings": true, "ExternalClues": true}
)

// compositionReadAllowance is the shrink-only ratchet of reads that still sit outside the composition root, per
// file. The target is an empty map.
var compositionReadAllowance = map[string]int{
	"automatic_recovery.go": 1, "controller.go": 17, "early_closure.go": 3, "external_incident.go": 1,
	"investigators_loop.go": 2, "memory_activation.go": 2, "native_launch.go": 2, "page.go": 2,
	"responder_continuation.go": 1, "responder_loop.go": 1, "responder_reads.go": 1, "run.go": 8,
}

// TestCompositionSettingsAreReadOnlyInTheCompositionRoot keeps the choice of incident sources, detectors, playbooks
// and findings in one place: an `if setting` check elsewhere would make two configurations diverge silently.
func TestCompositionSettingsAreReadOnlyInTheCompositionRoot(t *testing.T) {
	reads := compositionSettingReadsOutsideRoot(t)
	var problems []string
	files := make([]string, 0, len(reads))
	for file := range reads {
		files = append(files, file)
	}
	sort.Strings(files)
	for _, file := range files {
		if allowed := compositionReadAllowance[file]; len(reads[file]) > allowed {
			problems = append(problems, fmt.Sprintf("%s reads composition settings outside composition.go (%d, allowed %d):\n  %s",
				file, len(reads[file]), allowed, strings.Join(reads[file], "\n  ")))
		}
	}
	for file, allowed := range compositionReadAllowance {
		if len(reads[file]) < allowed {
			problems = append(problems, fmt.Sprintf("%s now has %d composition reads; lower its allowance from %d", file, len(reads[file]), allowed))
		}
	}
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
}

func compositionSettingReadsOutsideRoot(t *testing.T) map[string][]string {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	reads := map[string][]string{}
	fset := token.NewFileSet()
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") || strings.HasPrefix(path, "composition") {
			continue
		}
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, path, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		settingsName := ""
		for _, spec := range file.Imports {
			if strings.Trim(spec.Path.Value, `"`) == "sdo.dev/operator/contracts/settings" {
				settingsName = "settings"
				if spec.Name != nil {
					settingsName = spec.Name.Name
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && len(call.Args) == 0 {
				// settings.Config.Components() derives the selection; a map's Components field is not a call.
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Components" {
					position := fset.Position(call.Pos())
					reads[path] = append(reads[path], fmt.Sprintf("%s:%d %s", path, position.Line, string(source[position.Offset:fset.Position(call.End()).Offset])))
				}
				return true
			}
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			name := selector.Sel.Name
			flag := compositionSelectors[name]
			if base, ok := selector.X.(*ast.Ident); ok && settingsName != "" && base.Name == settingsName {
				for _, prefix := range compositionSettingsConstantPrefixes {
					flag = flag || strings.HasPrefix(name, prefix) && name != prefix
				}
			}
			if inner, ok := selector.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "Response" && compositionResponseFields[name] {
				flag = true
			}
			if base, ok := selector.X.(*ast.Ident); ok && name == "Mode" && base.Name == "policy" {
				flag = true
			}
			if flag {
				position := fset.Position(selector.Pos())
				reads[path] = append(reads[path], fmt.Sprintf("%s:%d %s", path, position.Line, string(source[fset.Position(selector.Pos()).Offset:fset.Position(selector.End()).Offset])))
			}
			return true
		})
	}
	return reads
}
