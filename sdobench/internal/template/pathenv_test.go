package template

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	t.Setenv("FZ_SET", "/opt/src")
	t.Setenv("FZ_EMPTY", "")
	for _, c := range []struct{ in, want string }{
		{"rel/dir", "rel/dir"},
		{"${FZ_SET}/app", "/opt/src/app"},
		{"${FZ_UNSET_X:-~/.cache/x}/app", filepath.Join(home, ".cache/x/app")},
		{"${FZ_EMPTY:-/d}/app", "/d/app"},
		{"${FZ_SET:-/d}/app", "/opt/src/app"},
		{"~/src", filepath.Join(home, "src")},
		{"a~/b", "a~/b"},
	} {
		if got := expandPath(c.in); got != c.want {
			t.Errorf("expandPath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
