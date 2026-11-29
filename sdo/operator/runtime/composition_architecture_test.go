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
	compositionResponseFields = map[string]bool{"Playbooks": true, "Findings": true, "ExternalClues": true, "PageOnly": true}
)

// compositionReadAllowance is the shrink-only ratchet of reads that still sit outside the composition root, per
// file. The target is an empty map.
var compositionReadAllowance = map[string]int{}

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

// requestShapeSources are the files that may read a request's page text as its incident source: the composition root
// and the incident sources themselves (admitsRequest checks a persisted request against its source).
func requestShapeSource(path string) bool {
	return strings.HasPrefix(filepath.Base(path), "composition") || filepath.Base(path) == "incident_sources.go"
}

// requestShapeDataReads are the comparisons of a request's page text against empty that read data, not a mode: each
// file's count and why. A new one is a mode decision on request shape and belongs to the incident source.
var requestShapeDataReads = map[string]struct {
	count  int
	reason string
}{
	"page.go":                  {1, "pageText picks which field holds the page text the agent reads"},
	"responder_findings.go":    {1, "hidden findings write a stand-in page only when the request carries no page text"},
	"native_broker.go":         {2, "closure integrity: a stored external completion must not claim detector health (validates a persisted record against its own provenance)"},
	"lifecyclecore/closure.go": {1, "the reducer records which acknowledged closure was an external completion (persisted record kind)"},
}

// TestRequestShapeIsNotAMode keeps mode decisions on the incident source: a check of whether a request carries page
// text (`request.ExternalMessage != ""`) outside the source decides behaviour by request shape, which two
// configurations could then disagree on (a paged request under a detected source, or the reverse).
func TestRequestShapeIsNotAMode(t *testing.T) {
	reads := requestShapeModeReads(t, ".", "lifecyclecore")
	var problems []string
	for file, found := range reads {
		if allowed := requestShapeDataReads[file]; len(found) != allowed.count {
			problems = append(problems, fmt.Sprintf("%s compares a request's page text against empty %d times (data reads allowed %d); decide modes through IncidentSource:\n  %s",
				file, len(found), allowed.count, strings.Join(found, "\n  ")))
		}
	}
	for file, allowed := range requestShapeDataReads {
		if _, ok := reads[file]; !ok {
			problems = append(problems, fmt.Sprintf("%s no longer reads a request's page text (allowed %d: %s); remove its allowance", file, allowed.count, allowed.reason))
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
}

// requestShapeModeReads finds `X.ExternalMessage` or `X.GetExternalMessage()` compared with "" in the non-test files
// of dirs, keyed by path relative to this package.
func requestShapeModeReads(t *testing.T, dirs ...string) map[string][]string {
	t.Helper()
	reads := map[string][]string{}
	fset := token.NewFileSet()
	pageText := func(expr ast.Expr) bool {
		if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 0 {
			expr = call.Fun
		}
		selector, ok := expr.(*ast.SelectorExpr)
		return ok && (selector.Sel.Name == "ExternalMessage" || selector.Sel.Name == "GetExternalMessage")
	}
	empty := func(expr ast.Expr) bool {
		literal, ok := expr.(*ast.BasicLit)
		return ok && literal.Kind == token.STRING && (literal.Value == `""` || literal.Value == "``")
	}
	for _, dir := range dirs {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") || requestShapeSource(path) {
				continue
			}
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			file, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(node ast.Node) bool {
				binary, ok := node.(*ast.BinaryExpr)
				if !ok || binary.Op != token.EQL && binary.Op != token.NEQ {
					return true
				}
				if pageText(binary.X) && empty(binary.Y) || pageText(binary.Y) && empty(binary.X) {
					position := fset.Position(binary.Pos())
					reads[filepath.ToSlash(path)] = append(reads[filepath.ToSlash(path)], fmt.Sprintf("%s:%d %s", filepath.ToSlash(path), position.Line,
						string(source[position.Offset:fset.Position(binary.End()).Offset])))
				}
				return true
			})
		}
	}
	return reads
}
