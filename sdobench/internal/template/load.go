package template

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/templates"

	_ "github.com/self-defining-systems/sdo/sdobench/internal/actions/all" // register every action
)

var (
	mu       sync.Mutex
	registry = map[string]*Entry{}
	packs    = map[string]bool{}
)

func init() {
	entries, err := readFS(templates.FS, ".", "", "")
	if err == nil {
		err = register(entries)
	}
	if err != nil {
		panic("templates: " + err.Error())
	}
}

// Reset drops every registered entry, including every loaded pack, and loads
// the generic entries again: from fsys (a directory of entries read from disk,
// so edits show), or the embedded ones when fsys is nil. A long-running
// process that serves several packs calls it before each LoadPack; callers
// must not use the registry concurrently.
func Reset(fsys fs.FS) error {
	if fsys == nil {
		fsys = templates.FS
	}
	entries, err := readFS(fsys, ".", "", "")
	if err != nil {
		return err
	}
	mu.Lock()
	registry = map[string]*Entry{}
	packs = map[string]bool{}
	mu.Unlock()
	return register(entries)
}

// Parse reads one entry from YAML (the app-pack subset) or JSON. Unknown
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
			return fmt.Errorf("duplicate template %s", en.Name)
		}
	}
	for _, en := range entries {
		registry[en.Name] = en
	}
	return nil
}

// LoadPack loads the app-specific entries of a pack (<dir>/faults/*.yaml).
// Loading the same pack twice is a no-op; a pack without faults is fine.
func LoadPack(dir, app string) error {
	fdir, err := filepath.Abs(filepath.Join(dir, "faults"))
	if err != nil {
		return err
	}
	mu.Lock()
	done := packs[fdir]
	mu.Unlock()
	if done {
		return nil
	}
	if _, err := os.Stat(fdir); err != nil {
		return nil
	}
	entries, err := readFS(os.DirFS(fdir), ".", fdir, app)
	if err != nil {
		return fmt.Errorf("pack %s: %w", dir, err)
	}
	if err := register(entries); err != nil {
		return fmt.Errorf("pack %s: %w", dir, err)
	}
	mu.Lock()
	packs[fdir] = true
	mu.Unlock()
	return nil
}

// All returns every registered entry sorted by name.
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

// Get looks an entry up by name.
func Get(name string) (*Entry, bool) {
	mu.Lock()
	defer mu.Unlock()
	en, ok := registry[name]
	return en, ok
}
