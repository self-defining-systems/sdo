package template

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// Bindings: a string argument may name values with {{...}}:
//
//	{{target.id}} {{target.ref}} {{target.kind}}  the target; ref is the ID without "<kind>:"
//	{{target.ref_name}}                            the object name in ref ("api" in deploy/api/api)
//	                                               (an attribute of the same name wins over these four)
//	{{target.<attr>}}, {{target.<attr>.<key or index>}}  a target attribute
//	{{param.<name>}}                               a parameter value
//	{{content.<key>}}                              a content field
//	{{namespace}}                                  the app namespace
//	{{instance.hash}}                              10 hex digits naming the instance neutrally (Instance.Hash)
//
// A string that is exactly one binding takes the value's type (a number stays
// a number) unless it ends in |text ({{param.retries|text}}: the number written as
// a string, for a ConfigMap value); otherwise values are written into the text (maps and lists as
// JSON). Other {{...}} text is left alone (an action may use it, like
// {{captured}}). There are no expressions.
var bindingRE = regexp.MustCompile(`\{\{\s*((?:target|param|content)(?:\.[A-Za-z0-9_-]+)+|namespace|instance\.hash)(\|text)?\s*\}\}`)

// scope holds what bindings can name.
type scope struct {
	target    targets.Target
	params    map[string]float64
	content   map[string]any
	namespace string
	hash      string
}

func (s scope) lookup(name string) (any, error) {
	parts := strings.Split(name, ".")
	var cur any
	switch parts[0] {
	case "namespace":
		return s.namespace, nil
	case "instance":
		return s.hash, nil
	case "param":
		v, ok := s.params[parts[1]]
		if !ok {
			return nil, fmt.Errorf("{{%s}}: no such parameter", name)
		}
		return v, nil
	case "content":
		cur = s.content
	case "target":
		if _, isAttr := s.target.Attrs[parts[1]]; isAttr {
			cur = s.target.Attrs
			break
		}
		switch parts[1] {
		case "id":
			return s.target.ID, nil
		case "kind":
			return s.target.Kind, nil
		case "ref":
			return strings.TrimPrefix(s.target.ID, s.target.Kind+":"), nil
		case "ref_name":
			ref := strings.Split(strings.TrimPrefix(s.target.ID, s.target.Kind+":"), "/")
			if len(ref) < 2 {
				return ref[0], nil
			}
			return ref[1], nil
		}
		cur = s.target.Attrs
	}
	for _, p := range parts[1:] {
		switch c := plain(cur).(type) {
		case map[string]any:
			v, ok := c[p]
			if !ok {
				return nil, fmt.Errorf("{{%s}}: %q not found", name, p)
			}
			cur = v
		case map[string]string:
			v, ok := c[p]
			if !ok {
				return nil, fmt.Errorf("{{%s}}: %q not found", name, p)
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(c) {
				return nil, fmt.Errorf("{{%s}}: no element %q", name, p)
			}
			cur = c[i]
		case []string:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(c) {
				return nil, fmt.Errorf("{{%s}}: no element %q", name, p)
			}
			cur = c[i]
		default:
			return nil, fmt.Errorf("{{%s}}: %q not found", name, p)
		}
	}
	if n, ok := cur.(int); ok {
		return float64(n), nil
	}
	return cur, nil
}

func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// bind resolves the bindings in v (strings, lists and maps, recursively).
func (s scope) bind(v any) (any, error) {
	switch x := v.(type) {
	case string:
		if m := bindingRE.FindStringSubmatchIndex(x); m != nil && m[0] == 0 && m[1] == len(x) {
			v, err := s.lookup(x[m[2]:m[3]])
			if err == nil && m[4] >= 0 {
				return text(v), nil
			}
			return v, err
		}
		var err error
		out := bindingRE.ReplaceAllStringFunc(x, func(b string) string {
			v, e := s.lookup(bindingRE.FindStringSubmatch(b)[1])
			if e != nil {
				err = e
				return b
			}
			return text(v)
		})
		return out, err
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			b, err := s.bind(e)
			if err != nil {
				return nil, err
			}
			out[i] = b
		}
		return out, nil
	case []string:
		out := make([]any, len(x))
		for i, e := range x {
			b, err := s.bind(e)
			if err != nil {
				return nil, err
			}
			out[i] = b
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			b, err := s.bind(e)
			if err != nil {
				return nil, err
			}
			out[k] = b
		}
		return out, nil
	}
	return v, nil
}

// bindString resolves a string and renders the result as text.
func (s scope) bindString(v string) (string, error) {
	b, err := s.bind(v)
	return text(b), err
}

// bindStrings resolves a list of strings.
func (s scope) bindStrings(l []string) ([]string, error) {
	out := make([]string, len(l))
	for i, v := range l {
		b, err := s.bindString(v)
		if err != nil {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

// names lists the bindings used in v.
func names(v any) []string {
	var out []string
	switch x := v.(type) {
	case string:
		for _, m := range bindingRE.FindAllStringSubmatch(x, -1) {
			out = append(out, m[1])
		}
	case []any:
		for _, e := range x {
			out = append(out, names(e)...)
		}
	case []string:
		for _, e := range x {
			out = append(out, names(e)...)
		}
	case map[string]any:
		for _, e := range x {
			out = append(out, names(e)...)
		}
	}
	return out
}

// wholeBinding returns the name when s is exactly one binding.
func wholeBinding(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	m := bindingRE.FindStringSubmatchIndex(s)
	if m == nil || m[0] != 0 || m[1] != len(s) {
		return "", false
	}
	return s[m[2]:m[3]], true
}

// plain returns v as the JSON-shaped value (map[string]any, []any, string, float64, bool) a
// target read back from a saved map has. Discovery builds attributes with typed slices and
// maps ([]map[string]any, map[string]string...), so lookups and predicates normalize them.
func plain(v any) any {
	switch v.(type) {
	case nil, string, bool, float64, int, map[string]any, []any, map[string]string, []string:
		return v
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.Struct, reflect.Pointer:
		b, err := json.Marshal(v)
		if err != nil {
			return v
		}
		var out any
		if json.Unmarshal(b, &out) != nil {
			return v
		}
		return out
	}
	return v
}
