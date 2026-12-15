package template

import (
	"fmt"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// Matches reports whether the entry fits the target.
func (en *Entry) Matches(t targets.Target) bool {
	m := en.Match
	if t.Kind != m.Kind {
		return false
	}
	if m.ID != nil && !matchValue(m.ID, t.ID) {
		return false
	}
	if m.Ref != nil && !matchValue(m.Ref, strings.TrimPrefix(t.ID, t.Kind+":")) {
		return false
	}
	for k, want := range m.Attrs {
		if !matchValue(want, t.Attrs[k]) {
			return false
		}
	}
	return true
}

// matchValue applies one predicate: "*" = present and not empty, "x*" = prefix,
// a list = any of, otherwise equality. A pattern with a "*" anywhere else
// ("/flags/*/defaultVariant", "*timeout*") is a glob: "*" matches any
// characters except "/", "**" matches anything.
func matchValue(want, got any) bool {
	got = plain(got)
	switch w := want.(type) {
	case []any:
		for _, x := range w {
			if matchValue(x, got) {
				return true
			}
		}
		return false
	case string:
		if w == "*" {
			return !empty(got)
		}
		g, ok := got.(string)
		if !ok {
			if got == nil {
				return false
			}
			g = fmt.Sprint(got)
		}
		if strings.Contains(w, "*") {
			if p, ok := strings.CutSuffix(w, "*"); ok && !strings.Contains(p, "*") {
				return strings.HasPrefix(g, p)
			}
			return glob(w, g)
		}
		return g == w
	case float64:
		switch g := got.(type) {
		case float64:
			return g == w
		case int:
			return float64(g) == w
		}
		return false
	case bool:
		g, ok := got.(bool)
		return ok && g == w
	}
	return false
}

func empty(v any) bool {
	switch x := plain(v).(type) {
	case nil:
		return true
	case string:
		return x == ""
	case float64:
		return x == 0
	case int:
		return x == 0
	case bool:
		return !x
	case []any:
		return len(x) == 0
	case []string:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	case map[string]string:
		return len(x) == 0
	}
	return false
}

// glob matches s against a pattern in which "*" stands for any run of
// characters except "/" and "**" for any run at all.
func glob(pattern, s string) bool {
	switch {
	case pattern == "":
		return s == ""
	case strings.HasPrefix(pattern, "**"):
		rest := strings.TrimLeft(pattern, "*")
		for i := 0; i <= len(s); i++ {
			if glob(rest, s[i:]) {
				return true
			}
		}
		return false
	case pattern[0] == '*':
		rest := pattern[1:]
		for i := 0; ; i++ {
			if glob(rest, s[i:]) {
				return true
			}
			if i >= len(s) || s[i] == '/' {
				return false
			}
		}
	}
	return s != "" && s[0] == pattern[0] && glob(pattern[1:], s[1:])
}
