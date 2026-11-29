package planfile

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// parseCallers are the production files outside this package that decode a
// plan with Parse, each with the reason its bytes are never an unmigrated
// repository's raw override. Shrink-only: a new reader uses Read, which reads
// an older repository as its Upkeep migration will write it.
var parseCallers = map[string]string{
	"broker/deployment_evidence.go":       "a tree object of a commit the broker published, after Upkeep migrated the repository",
	"memory/validate/deployment_rules.go": "bytes from layout.ReadDeploymentPlan",
	"operatorcli/deployment_render.go":    "bytes from layout.ReadDeploymentPlan, or the explicit --plan file",
}

// No entry point strictly parses an operational-memory deployment plan of a
// repository Upkeep has not migrated: the stored override is read from a
// checkout only by layout.ReadDeploymentPlan (through Read), and every other
// Parse caller is listed above with its reason.
//
//ci:whole-tree
func TestNoStrictPlanParseOfAnUnmigratedTree(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	var callers, rawReads []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "memory/layout/") || strings.Contains(rel, "/planfiletest/") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil // not our concern here; the build reports it
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch name := callName(call.Fun); name {
			case "planfile.Parse":
				callers = append(callers, rel)
			case "os.ReadFile", "os.Open":
				if namesThePlan(call) {
					rawReads = append(rawReads, rel)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(callers)
	for _, rel := range callers {
		if _, ok := parseCallers[rel]; !ok {
			t.Errorf("%s calls planfile.Parse: read a checkout's override with planfile.Read (migration-aware), or list the file with why its bytes are never an unmigrated tree's", rel)
		}
	}
	for rel := range parseCallers {
		if !contains(callers, rel) {
			t.Errorf("%s no longer calls planfile.Parse: remove it from parseCallers", rel)
		}
	}
	for _, rel := range rawReads {
		t.Errorf("%s reads the deployment plan file directly: use layout.ReadDeploymentPlan or planfile.Read", rel)
	}
}

func callName(fun ast.Expr) string {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return pkg.Name + "." + sel.Sel.Name
}

func namesThePlan(call *ast.CallExpr) bool {
	found := false
	for _, arg := range call.Args {
		ast.Inspect(arg, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.Ident:
				found = found || v.Name == "DeploymentPlanFile"
			case *ast.BasicLit:
				found = found || strings.Contains(v.Value, "plan.yaml")
			}
			return !found
		})
	}
	return found
}

func contains(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}
