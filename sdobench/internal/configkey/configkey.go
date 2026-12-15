// Package configkey reads and edits ONE scalar inside the text of a
// structured config file (JSON, YAML or key=value / INI text), the way the
// text is held in a ConfigMap key. It never re-serialises the file: Set splices
// only the bytes of the value, so formatting, comments, key order and every
// other key stay exactly as they were, which lets an action restore the
// original bytes later.
//
// A key is addressed by a path that Entries reports and Lookup and Set accept:
//
//	JSON, YAML  a JSON pointer: /flags/paymentFailure/defaultVariant, /limits/0/value
//	            (a "/" in a key is written ~1 and "~" ~0)
//	INI         section.key (a key before any section is just key); a dotted
//	            section name reads naturally: [db.pool] max_conns is db.pool.max_conns
//
// Supported YAML is the block subset the config of an app normally uses: maps,
// lists, plain / 'single' / "double" quoted scalars, trailing comments, flow
// collections and block scalars (|, >) as opaque values that are not leaves.
// Anchors, tags, multi-line plain scalars and multiple documents are refused.
package configkey

import (
	"encoding/json"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Format is the syntax of a config file.
type Format string

const (
	JSON Format = "json"
	YAML Format = "yaml"
	INI  Format = "ini"
)

// Scalar kinds of an Entry.
const (
	KindString = "string"
	KindNumber = "number"
	KindBool   = "bool"
	KindNull   = "null"
)

// Entry is one leaf scalar of a file.
type Entry struct {
	Path    string // see the package comment
	Name    string // the last segment of the path (the key itself, or the list index)
	Kind    string // string, number, bool or null
	Value   string // decoded: a quoted string without its quotes
	Literal string // the value's bytes in the file, quotes included
}

// node is a located value: its span in the text and what it is.
type node struct {
	Entry
	start, end int
	leaf       bool   // a scalar that Set can replace
	why        string // when not a leaf: block scalar, flow collection, object, array
	quote      byte   // '"' or '\'' when the file quotes the value
}

// Detect names the format of file name with the given content: by extension,
// else JSON when the content parses as JSON. A name it cannot place, or content
// that does not parse in the format, is an error (nothing is guessed: an nginx
// or toml file is not key=value text).
func Detect(name, text string) (Format, error) {
	var f Format
	switch strings.ToLower(path.Ext(name)) {
	case ".json":
		f = JSON
	case ".yaml", ".yml":
		f = YAML
	case ".ini", ".conf", ".cfg", ".properties", ".env":
		f = INI
	case "":
		if json.Valid([]byte(text)) && strings.HasPrefix(strings.TrimSpace(text), "{") {
			return JSON, nil
		}
		return "", fmt.Errorf("%s: no file extension and not JSON: the format is not known", name)
	default:
		return "", fmt.Errorf("%s: extension %q is not a supported config format (json, yaml, ini)", name, path.Ext(name))
	}
	if strings.ToLower(path.Ext(name)) == ".conf" && !looksKeyValue(text) {
		return "", fmt.Errorf("%s: not key=value text", name)
	}
	if _, err := locate(f, text); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return f, nil
}

// looksKeyValue: most non-comment lines are section headers or key=value (a
// brace-style .conf such as nginx's is not).
func looksKeyValue(text string) bool {
	n, kv := 0, 0
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || l[0] == '#' || l[0] == ';' {
			continue
		}
		n++
		if strings.Contains(l, "{") || strings.HasSuffix(l, ";") {
			return false
		}
		if strings.Contains(l, "=") || (l[0] == '[' && strings.HasSuffix(l, "]")) {
			kv++
		}
	}
	return n > 0 && kv*2 >= n
}

func locate(f Format, text string) ([]node, error) {
	switch f {
	case JSON:
		return locateJSON(text)
	case YAML:
		return locateYAML(text)
	case INI:
		return locateINI(text)
	}
	return nil, fmt.Errorf("unknown format %q", f)
}

// Entries lists the leaf scalars of the file in document order. A path that
// occurs twice (a repeated INI key) is left out: it cannot be addressed.
func Entries(f Format, text string) ([]Entry, error) {
	ns, err := locate(f, text)
	if err != nil {
		return nil, err
	}
	count := map[string]int{}
	for _, n := range ns {
		count[n.Path]++
	}
	var out []Entry
	for _, n := range ns {
		if n.leaf && count[n.Path] == 1 {
			out = append(out, n.Entry)
		}
	}
	return out, nil
}

// Lookup finds the value at path. ok is false when the path names no key.
func Lookup(f Format, text, path string) (Entry, bool, error) {
	ns, err := locate(f, text)
	if err != nil {
		return Entry{}, false, err
	}
	for _, n := range ns {
		if n.Path == path {
			return n.Entry, true, nil
		}
	}
	return Entry{}, false, nil
}

// Set returns text with the scalar at path replaced by value (a string, a
// number, a bool or nil) and nothing else changed. The key must exist and hold
// a scalar. A quoted YAML or INI value stays quoted in the same style, and a
// trailing comment on the line stays.
func Set(f Format, text, path string, value any) (string, error) {
	n, err := leafAt(f, text, path)
	if err != nil {
		return "", err
	}
	lit, err := render(f, n, value)
	if err != nil {
		return "", fmt.Errorf("key %q: %w", path, err)
	}
	return splice(f, text, n, path, lit)
}

// SetLiteral is Set with the value's bytes given as they are written in the
// file (an Entry's Literal): how an undo puts back exactly what was there.
func SetLiteral(f Format, text, path, literal string) (string, error) {
	n, err := leafAt(f, text, path)
	if err != nil {
		return "", err
	}
	return splice(f, text, n, path, literal)
}

func leafAt(f Format, text, path string) (node, error) {
	ns, err := locate(f, text)
	if err != nil {
		return node{}, fmt.Errorf("parse %s: %w", f, err)
	}
	var hit []node
	for _, n := range ns {
		if n.Path == path {
			hit = append(hit, n)
		}
	}
	switch {
	case len(hit) == 0:
		return node{}, fmt.Errorf("no key %q in the %s text", path, f)
	case len(hit) > 1:
		return node{}, fmt.Errorf("key %q occurs more than once in the %s text", path, f)
	case !hit[0].leaf:
		return node{}, fmt.Errorf("key %q holds %s, not a scalar", path, hit[0].why)
	}
	return hit[0], nil
}

func splice(f Format, text string, n node, path, lit string) (string, error) {
	out := text[:n.start] + lit + text[n.end:]
	back, ok, err := Lookup(f, out, path)
	if err != nil || !ok || back.Literal != lit {
		return "", fmt.Errorf("key %q: the edited text does not read back (%v)", path, err)
	}
	return out, nil
}

// Text renders value the way a scalar is written in a file of the given
// format and the plain (unquoted) style: what Value of its entry would read.
func Text(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "", fmt.Errorf("%v is not a value a config file can hold", x)
		}
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case int:
		return strconv.Itoa(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case bool:
		return strconv.FormatBool(x), nil
	case nil:
		return "null", nil
	}
	return "", fmt.Errorf("want a scalar (string, number, bool or null), got %T", v)
}

func render(f Format, old node, v any) (string, error) {
	if _, err := Text(v); err != nil {
		return "", err
	}
	if s, ok := v.(string); ok && !utf8.ValidString(s) {
		return "", fmt.Errorf("the value is not valid UTF-8")
	}
	switch f {
	case JSON:
		b, err := json.Marshal(v)
		return string(b), err
	case YAML:
		return renderYAML(old, v)
	default:
		return renderINI(old, v)
	}
}

func classify(plain string) string {
	switch plain {
	case "true", "false", "True", "False", "TRUE", "FALSE":
		return KindBool
	case "null", "Null", "NULL", "~":
		return KindNull
	}
	if numberRE.MatchString(plain) {
		return KindNumber
	}
	return KindString
}
