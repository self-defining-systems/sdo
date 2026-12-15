package k8sfault

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Captured state: what a fault saw before it changed something, so Undo puts
// back exactly that, even from another sdobench process. The file lives under
// Env.StateDir, outside the app namespace (the app and its operator cannot see it).

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Sanitize makes a string safe for a file name or a cluster object name part.
func Sanitize(s string) string { return unsafeChars.ReplaceAllString(s, "_") }

// StatePath addresses a fault's captured state by context, namespace and key.
func StatePath(e env.Env, group, key string) string {
	e = e.WithDefaults()
	name := Sanitize(e.Namespace+"-"+key) + ".json"
	dir := filepath.Join(e.StateDir, group)
	if !e.LegacyStatePaths {
		// Contexts can contain path separators and can differ only in
		// characters that Sanitize would map to the same filename.
		dir = filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(e.KubeContext))))
	}
	return filepath.Join(dir, name)
}

// WriteState writes v to path, replacing any earlier file (atomic rename).
func WriteState(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// SaveStateOnce writes v unless a state file already exists: a repeated Inject
// keeps the first capture, which holds the true original.
func SaveStateOnce(path string, v any) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return WriteState(path, v)
}

// LoadState reads the captured state into v; ok is false when there is none.
func LoadState(path string, v any) (bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("captured state %s: %w", path, err)
	}
	return true, nil
}

// DropState deletes the state file; a missing file is fine.
func DropState(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
