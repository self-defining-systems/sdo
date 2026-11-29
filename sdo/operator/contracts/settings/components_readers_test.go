package settings

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// operatorModuleRoot is the operator's main module, from this package's directory.
const operatorModuleRoot = "../.."

// selectingConstants are the settings constants that name a choice of SDO's swappable parts.
var selectingConstants = map[string]bool{
	"ModeOperate": true, "ModeFrozen": true, "ModeWatchOnly": true, "ModeExternal": true,
	"PlaybooksLearned": true, "PlaybooksNone": true, "FindingsShown": true, "FindingsHidden": true,
}

// selectingResponseFields are the Response fields that choose a part (read as X.Response.<field>).
var selectingResponseFields = map[string]bool{"ExternalClues": true, "Playbooks": true, "Findings": true, "PageOnly": true}

// TestPartChoicesAreReadThroughComponents keeps every reader in the operator's main module on Config.Components: a
// package that compares the mode or reads a part-selecting response field reinterprets the choice in a second place,
// where two configurations can silently diverge. The runtime module has its own ratchet (its composition root,
// runtime/composition_architecture_test.go); this package defines the settings and derives Components.
//
//ci:whole-tree
func TestPartChoicesAreReadThroughComponents(t *testing.T) {
	var problems []string
	err := filepath.WalkDir(operatorModuleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "contracts", "runtime", "testdata", "gen", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(source, []byte(`"sdo.dev/operator/contracts/settings"`)) {
			return err
		}
		problems = append(problems, partChoiceReads(t, path, source)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("read these choices through Config.Components (the typed selection), not the settings that make them:\n  %s", strings.Join(problems, "\n  "))
	}
}

func partChoiceReads(t *testing.T, path string, source []byte) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	settingsName := "settings"
	for _, spec := range file.Imports {
		if strings.Trim(spec.Path.Value, `"`) == "sdo.dev/operator/contracts/settings" && spec.Name != nil {
			settingsName = spec.Name.Name
		}
	}
	var reads []string
	ast.Inspect(file, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		base, isIdent := selector.X.(*ast.Ident)
		inner, isSelector := selector.X.(*ast.SelectorExpr)
		if isIdent && base.Name == settingsName && selectingConstants[selector.Sel.Name] ||
			isSelector && inner.Sel.Name == "Response" && selectingResponseFields[selector.Sel.Name] {
			position := fset.Position(selector.Pos())
			reads = append(reads, fmt.Sprintf("%s:%d %s", filepath.ToSlash(path), position.Line, source[position.Offset:fset.Position(selector.End()).Offset]))
		}
		return true
	})
	return reads
}
