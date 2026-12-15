// Package composite composes faults: a composite is several template
// instances injected in one run (together, at offsets, or one after another
// is in effect), some of them decoys (harmless recent changes that look like
// a cause). It follows the three layers of internal/template:
//
//   - core (this package): the composite entry schema, Instance, the Runner
//     that adapts an instance to fault.Fault (and fault.Composite), the
//     footprint conflict check, and the Composer contract;
//   - mechanisms: composers (named, random; RegisterComposer adds more) and
//     the actions' footprints (action.Footprinter);
//   - data: composite entries (composites/*.yaml, <pack>/composites/*.yaml)
//     and conflict rules (composites/conflicts/*.yaml).
//
// See docs/composites.md.
package composite

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/composites"
	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Entry is one composite entry: members chosen from template instances, how
// they are timed, and which composer expands it.
type Entry struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Composer expands the entry into instances (default "named").
	Composer string         `json:"composer,omitempty"`
	Args     map[string]any `json:"args,omitempty"` // composer arguments (named: limit; random: count)
	Members  []MemberSpec   `json:"members"`
	// Rationale: what the composite tests and what validation taught.
	Rationale string `json:"rationale,omitempty"`

	Dir string `json:"-"` // the directory of the file
	App string `json:"-"` // the pack, for an app-specific entry
}

// MemberSpec picks one member from the template instances.
type MemberSpec struct {
	Name string `json:"name"`
	// Template is a template name or a list of names (any of them). All of
	// them have the same role: a member is a fault or a decoy. "*" (AnyFault)
	// is any fault template the pool has an instance of.
	Template any `json:"template"`
	// Target, optional, matches the instance's target ID: text matches equal
	// text, "*" anything, a trailing "*" a prefix; a list any of its items.
	Target any `json:"target,omitempty"`
	// Params override the template's defaults.
	Params map[string]float64 `json:"params,omitempty"`
	// After delays the member from the composite's first inject (a Go
	// duration); AfterActive starts it once that earlier member is in effect.
	After       string `json:"after,omitempty"`
	AfterActive string `json:"after_active,omitempty"`
	// ApartFrom names members whose objects (footprints and root-cause
	// component) this one must not share: a decoy on another component.
	ApartFrom []string `json:"apart_from,omitempty"`
}

// Templates lists the member's template names.
func (m MemberSpec) Templates() []string {
	switch t := m.Template.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return t
	}
	return nil
}

// AnyFault, as a member's template, matches every fault (not decoy) instance
// in the pool: a member drawn from all of a pack's faults.
const AnyFault = "*"

// anyFault reports whether the member's template is AnyFault.
func (m MemberSpec) anyFault() bool {
	ts := m.Templates()
	return len(ts) == 1 && ts[0] == AnyFault
}

// matchTemplate reports whether the member may be an instance of template t.
func (m MemberSpec) matchTemplate(t string) bool {
	if m.anyFault() {
		en, ok := template.Get(t)
		return ok && en.RoleOf() == fault.RoleFault
	}
	return contains(m.Templates(), t)
}

// Role is the role its templates share ("" when they differ or are unknown).
func (m MemberSpec) Role() string {
	if m.anyFault() {
		return fault.RoleFault
	}
	role := ""
	for _, n := range m.Templates() {
		en, ok := template.Get(n)
		if !ok {
			return ""
		}
		if role != "" && en.RoleOf() != role {
			return ""
		}
		role = en.RoleOf()
	}
	return role
}

// matchTarget applies the Target predicate to a target ID.
func (m MemberSpec) matchTarget(id string) bool {
	return matchText(m.Target, id)
}

func matchText(p any, s string) bool {
	switch x := p.(type) {
	case nil:
		return true
	case string:
		switch {
		case x == "*":
			return s != ""
		case strings.HasSuffix(x, "*"):
			return strings.HasPrefix(s, strings.TrimSuffix(x, "*"))
		}
		return x == s
	case []any:
		for _, e := range x {
			if matchText(e, s) {
				return true
			}
		}
	case []string:
		for _, e := range x {
			if matchText(e, s) {
				return true
			}
		}
	}
	return false
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]*[a-z0-9]$`)

// Validate checks an entry: a known composer, at least two members with
// unique names, known templates of one role per member, at least one fault
// member, parameters the templates have, timing that names earlier members.
func (en *Entry) Validate() error {
	var errs []string
	bad := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }
	if !nameRE.MatchString(en.Name) {
		bad("name %q: lowercase letters, digits and '-'", en.Name)
	}
	if en.Description == "" {
		bad("description is required")
	}
	if _, ok := GetComposer(en.ComposerName()); !ok {
		bad("composer %q is not registered (%s)", en.ComposerName(), strings.Join(ComposerNames(), ", "))
	}
	if len(en.Members) < 2 {
		bad("at least two members are required")
	}
	seen := map[string]int{}
	faults := 0
	for i, m := range en.Members {
		where := fmt.Sprintf("member %d (%s)", i+1, m.Name)
		if !nameRE.MatchString(m.Name) && len(m.Name) != 1 {
			bad("%s: name: lowercase letters, digits and '-'", where)
		}
		if _, dup := seen[m.Name]; dup {
			bad("%s: duplicate name", where)
		}
		seen[m.Name] = i
		ts := m.Templates()
		if len(ts) == 0 {
			bad("%s: template is required (a name or a list)", where)
		}
		if m.anyFault() {
			ts = nil
			if len(m.Params) > 0 {
				bad("%s: params need named templates (not %q)", where, AnyFault)
			}
		}
		for _, n := range ts {
			en, ok := template.Get(n)
			if !ok {
				bad("%s: unknown template %q", where, n)
				continue
			}
			for k, v := range m.Params {
				p, ok := en.Param(k)
				if !ok {
					bad("%s: template %s has no parameter %q", where, n, k)
				} else if v < p.Min || v > p.Max {
					bad("%s: %s=%v outside %v..%v", where, k, v, p.Min, p.Max)
				}
			}
		}
		role := m.Role()
		switch {
		case len(ts) > 0 && role == "":
			bad("%s: its templates must all be faults or all be decoys", where)
		case role == fault.RoleFault:
			faults++
		}
		if m.After != "" {
			if d, err := time.ParseDuration(m.After); err != nil || d < 0 {
				bad("%s: after %q", where, m.After)
			}
		}
		if m.AfterActive != "" {
			if j, ok := seen[m.AfterActive]; !ok || j >= i {
				bad("%s: after_active must name an earlier member", where)
			}
		}
	}
	for i, m := range en.Members {
		for _, a := range m.ApartFrom {
			if _, ok := seen[a]; !ok || a == m.Name {
				bad("member %d (%s): apart_from names no other member %q", i+1, m.Name, a)
			}
		}
	}
	if en.ComposerName() == "draw" {
		if mn, mx := en.Arg("stagger_min", 0), en.Arg("stagger_max", 0); mn > mx {
			bad("stagger_min %d is above stagger_max %d", mn, mx)
		}
		if _, ok := seen[DecoyMember]; ok && en.Arg("decoy", 0) == 1 {
			bad("decoy=1 adds a member %q; no member may have that name", DecoyMember)
		}
	}
	if len(en.Members) >= 2 && faults == 0 {
		bad("at least one member must be a fault (not a decoy)")
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s: %s", en.Name, strings.Join(errs, "; "))
	}
	return nil
}

// WithArgs is a copy of the entry with its composer args overridden by
// args (a command line's --arg), validated.
func (en *Entry) WithArgs(args map[string]float64) (*Entry, error) {
	if len(args) == 0 {
		return en, nil
	}
	c := *en
	c.Args = map[string]any{}
	for k, v := range en.Args {
		c.Args[k] = v
	}
	for k, v := range args {
		c.Args[k] = v
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// ComposerName is the entry's composer ("named" when not set).
func (en *Entry) ComposerName() string {
	if en.Composer == "" {
		return "named"
	}
	return en.Composer
}

// Arg returns a numeric composer argument, or def.
func (en *Entry) Arg(name string, def int) int {
	if v, ok := en.Args[name].(float64); ok && v >= 1 {
		return int(v)
	}
	return def
}

var (
	mu       sync.Mutex
	registry = map[string]*Entry{}
	rules    []Rule
	packs    = map[string]bool{}
)

func init() {
	entries, err := readFS(composites.FS, ".", "", "")
	if err == nil {
		err = register(entries)
	}
	if err == nil {
		rules, err = readRules(composites.FS, "conflicts")
	}
	if err != nil {
		panic("composites: " + err.Error())
	}
}

// Reset drops every registered composite, including every loaded pack's, and
// loads the generic entries and conflict rules again from fsys (a directory
// read from disk, so edits show), or the embedded ones when fsys is nil.
// Callers must not use the registry concurrently.
func Reset(fsys fs.FS) error {
	if fsys == nil {
		fsys = composites.FS
	}
	entries, err := readFS(fsys, ".", "", "")
	if err != nil {
		return err
	}
	rs, err := readRules(fsys, "conflicts")
	if err != nil {
		return err
	}
	mu.Lock()
	registry = map[string]*Entry{}
	packs = map[string]bool{}
	rules = rs
	mu.Unlock()
	return register(entries)
}

// Parse reads one entry from YAML (the app-pack subset) or JSON; unknown
// fields are errors.
func Parse(data []byte) (*Entry, error) {
	var v any
	if err := apppack.Decode(data, &v); err != nil {
		return nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var en Entry
	if err := dec.Decode(&en); err != nil {
		return nil, err
	}
	return &en, nil
}

func readFS(fsys fs.FS, dir, abs, app string) ([]*Entry, error) {
	files, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var out []*Entry
	for _, f := range files {
		ext := filepath.Ext(f.Name())
		if f.IsDir() || (ext != ".yaml" && ext != ".yml" && ext != ".json") {
			continue
		}
		data, err := fs.ReadFile(fsys, filepath.Join(dir, f.Name()))
		if err != nil {
			return nil, err
		}
		en, err := Parse(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name(), err)
		}
		if want := strings.TrimSuffix(f.Name(), ext); en.Name != want {
			return nil, fmt.Errorf("%s: name %q must match the file name", f.Name(), en.Name)
		}
		en.Dir, en.App = abs, app
		out = append(out, en)
	}
	return out, nil
}

func register(entries []*Entry) error {
	mu.Lock()
	defer mu.Unlock()
	for _, en := range entries {
		if err := en.Validate(); err != nil {
			return err
		}
		if _, ok := registry[en.Name]; ok {
			return fmt.Errorf("duplicate composite %s", en.Name)
		}
	}
	for _, en := range entries {
		registry[en.Name] = en
	}
	return nil
}

// LoadPack loads a pack's composites (<dir>/composites/*.yaml). Load the
// pack's templates first (template.LoadPack). A pack without composites is fine.
func LoadPack(dir, app string) error {
	cdir, err := filepath.Abs(filepath.Join(dir, "composites"))
	if err != nil {
		return err
	}
	mu.Lock()
	done := packs[cdir]
	mu.Unlock()
	if done {
		return nil
	}
	if _, err := os.Stat(cdir); err != nil {
		return nil
	}
	entries, err := readFS(os.DirFS(cdir), ".", cdir, app)
	if err == nil {
		err = register(entries)
	}
	if err != nil {
		return fmt.Errorf("pack %s: %w", dir, err)
	}
	mu.Lock()
	packs[cdir] = true
	mu.Unlock()
	return nil
}

// All returns every registered composite entry sorted by name.
func All() []*Entry {
	mu.Lock()
	defer mu.Unlock()
	out := make([]*Entry, 0, len(registry))
	for _, en := range registry {
		out = append(out, en)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get looks a composite entry up by name.
func Get(name string) (*Entry, bool) {
	mu.Lock()
	defer mu.Unlock()
	en, ok := registry[name]
	return en, ok
}

// Rules returns the conflict rules.
func Rules() []Rule {
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(rules)
}
