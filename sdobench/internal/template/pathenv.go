package template

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

// expandPath expands a path argument before it is resolved against the
// entry's directory: ${VAR}, ${VAR:-default} (default when VAR is unset or
// empty) and a leading ~/ (the home directory, also inside a default). It
// lets an entry name source kept outside the repository, such as an app
// pack's cache of upstream source.
func expandPath(p string) string {
	p = envRef.ReplaceAllStringFunc(p, func(m string) string {
		g := envRef.FindStringSubmatch(m)
		if v := os.Getenv(g[1]); v != "" {
			return v
		}
		return g[3]
	})
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}
