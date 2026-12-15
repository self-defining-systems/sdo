package template

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// A pattern with a "*" anywhere but as its only trailing character is a glob:
// "*" matches any characters except "/", "**" matches anything. The old forms
// stay: "*" alone is "present", "x*" a prefix, a list is any of.
func TestMatchValueGlobs(t *testing.T) {
	for _, c := range []struct {
		pattern, got string
		want         bool
	}{
		{"/flags/*/defaultVariant", "/flags/paymentFailure/defaultVariant", true},
		{"/flags/*/defaultVariant", "/flags/a/b/defaultVariant", false}, // * does not cross /
		{"/flags/*/defaultVariant", "/flags/paymentFailure/state", false},
		{"/flags/**/defaultVariant", "/flags/a/b/defaultVariant", true},
		{"*timeout*", "read_timeout_ms", true},
		{"*timeout*", "timeout", true},
		{"*timeout*", "retries", false},
		{"*_timeout", "read_timeout", true},
		{"*_timeout", "read_timeout_ms", false},
		{"server.*.port", "server.http.port", true},
		{"a*c*e", "abcde", true},
		{"a*c*e", "abde", false},
		// the old forms
		{"*", "anything/at/all", true},
		{"deploy/*", "deploy/api/api", true}, // a trailing star is a prefix and crosses /
		{"/flags/*", "/flags/a/defaultVariant", true},
		{"exact", "exact", true},
		{"exact", "exactly", false},
	} {
		if got := matchValue(c.pattern, c.got); got != c.want {
			t.Errorf("matchValue(%q, %q) = %v, want %v", c.pattern, c.got, got, c.want)
		}
	}
}

func TestEntryMatchesKeyPatterns(t *testing.T) {
	en := &Entry{Match: Match{Kind: "config", Attrs: map[string]any{
		"via": "file-key", "key_path": "/flags/*/defaultVariant", "key_value": "off"}}}
	mk := func(path, value string) targets.Target {
		return targets.Target{ID: "config:x#" + path, Kind: "config", Attrs: map[string]any{"via": "file-key", "key_path": path, "key_value": value}}
	}
	if !en.Matches(mk("/flags/a/defaultVariant", "off")) {
		t.Error("a flag that is off must match")
	}
	if en.Matches(mk("/flags/a/defaultVariant", "on")) {
		t.Error("a flag that is already on must not match key_value off")
	}
	if en.Matches(mk("/flags/a/state", "off")) {
		t.Error("another key must not match")
	}
}

// A pattern with more than four "*" is refused at validation (review F8): the glob
// matcher backtracks, and no real pattern needs more.
func TestValidateCapsStarsInPatterns(t *testing.T) {
	ok := valid()
	ok.Match.Attrs = map[string]any{"client": "*a*b*c*d"} // four
	if err := ok.Validate(); err != nil {
		t.Fatalf("four stars: %v", err)
	}
	for name, mutate := range map[string]func(*Entry){
		"attr":      func(e *Entry) { e.Match.Attrs = map[string]any{"client": "*a*b*c*d*"} },
		"attr list": func(e *Entry) { e.Match.Attrs = map[string]any{"client": []any{"x", "*a*a*a*a*a*b"}} },
		"id":        func(e *Entry) { e.Match.ID = "*a*b*c*d*e" },
		"ref":       func(e *Entry) { e.Match.Ref = "*a*b*c*d*e" },
	} {
		e := valid()
		mutate(e)
		if err := e.Validate(); err == nil || !strings.Contains(err.Error(), "'*'") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
