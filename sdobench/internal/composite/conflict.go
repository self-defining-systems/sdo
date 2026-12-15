package composite

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Rule is one conflict rule (data, composites/conflicts/<name>.yaml): two
// members conflict when one has a footprint mark of kind A and the other one
// of kind B on the same thing (the same object or workload, overlapping
// fields, the same shared resource, or anything when one is "*").
type Rule struct {
	Name string `json:"name"`
	Why  string `json:"why"`
	A    string `json:"a"`
	B    string `json:"b"`
}

func readRules(fsys fs.FS, dir string) ([]Rule, error) {
	files, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var out []Rule
	for _, f := range files {
		ext := filepath.Ext(f.Name())
		if f.IsDir() || (ext != ".yaml" && ext != ".yml" && ext != ".json") {
			continue
		}
		data, err := fs.ReadFile(fsys, filepath.Join(dir, f.Name()))
		if err != nil {
			return nil, err
		}
		var r Rule
		if err := apppack.Decode(data, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name(), err)
		}
		if r.Name != strings.TrimSuffix(f.Name(), ext) || r.Why == "" ||
			!slices.Contains(action.MarkKinds, r.A) || !slices.Contains(action.MarkKinds, r.B) {
			return nil, fmt.Errorf("%s: a rule needs name (the file name), why, and a and b from %v", f.Name(), action.MarkKinds)
		}
		out = append(out, r)
	}
	return out, nil
}

// Hit is a conflict found between two members.
type Hit struct {
	Rule string      `json:"rule"`
	Why  string      `json:"why"`
	A    action.Mark `json:"a"`
	B    action.Mark `json:"b"`
}

func (h Hit) String() string { return fmt.Sprintf("%s (%s / %s): %s", h.Rule, h.A, h.B, h.Why) }

// Conflict checks two instances against the rules in namespace ns: the first
// rule that matches, or nil.
func Conflict(a, b template.Instance, ns string) (*Hit, error) {
	fa, err := a.Footprint(ns)
	if err != nil {
		return nil, err
	}
	fb, err := b.Footprint(ns)
	if err != nil {
		return nil, err
	}
	return conflictOf(fa, fb), nil
}

func conflictOf(fa, fb []action.Mark) *Hit {
	for _, r := range Rules() {
		for _, pair := range [][2][]action.Mark{{fa, fb}, {fb, fa}} {
			for _, x := range pair[0] {
				if x.Kind != r.A {
					continue
				}
				for _, y := range pair[1] {
					if y.Kind == r.B && overlaps(x, y) {
						return &Hit{Rule: r.Name, Why: r.Why, A: x, B: y}
					}
				}
			}
		}
	}
	return nil
}

// overlaps reports whether two marks are on the same thing.
func overlaps(x, y action.Mark) bool {
	if x.On == "*" || y.On == "*" {
		return true
	}
	ox, px := splitField(x)
	oy, py := splitField(y)
	if norm(ox) != norm(oy) {
		return false
	}
	if px == "" || py == "" {
		return true
	}
	return px == py || strings.HasPrefix(px, py+"/") || strings.HasPrefix(py, px+"/")
}

// splitField splits a field mark into object and JSON pointer.
func splitField(m action.Mark) (string, string) {
	if m.Kind == action.Field {
		if o, p, ok := strings.Cut(m.On, " "); ok {
			return o, p
		}
	}
	return m.On, ""
}

// norm makes object references comparable: "deployment/api" and "deploy/api"
// are the same; other kinds are compared lower-cased.
func norm(ref string) string {
	if w := action.WorkloadOf(ref); w != "" {
		return w
	}
	return strings.ToLower(ref)
}

// objects is what an instance touches, for apart_from: the object of every
// footprint mark except shared resources, and its root cause's component.
func objects(in template.Instance, ns string) (map[string]bool, error) {
	fp, err := in.Footprint(ns)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, m := range fp {
		if m.Kind == action.Shared {
			continue
		}
		o, _ := splitField(m)
		out[norm(o)] = true
	}
	r, err := in.Resolve(ns)
	if err != nil {
		return nil, err
	}
	if c := r.RootCause.Component; c != "" {
		out[norm(c)] = true
	}
	return out, nil
}

// apart reports whether two instances touch no common object; when not, it
// names one they share.
func apart(a, b template.Instance, ns string) (bool, string, error) {
	oa, err := objects(a, ns)
	if err != nil {
		return false, "", err
	}
	ob, err := objects(b, ns)
	if err != nil {
		return false, "", err
	}
	for o := range oa {
		if o == "*" || ob[o] || ob["*"] {
			return false, o, nil
		}
	}
	return true, "", nil
}
