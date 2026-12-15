package action

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
)

// Argument types.
const (
	Number = "number" // float64; Min..Max is the safe range
	String = "string"
	Bool   = "bool"
	Path   = "path"   // a file path; relative paths are resolved against the entry's directory
	List   = "list"   // a list of strings (or values)
	Object = "object" // any JSON value (a map, a list, a scalar)
)

// Arg declares one argument.
type Arg struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Unit     string   `json:"unit,omitempty"`
	Help     string   `json:"help"`
	Required bool     `json:"required,omitempty"`
	Default  any      `json:"default,omitempty"`
	Min      *float64 `json:"min,omitempty"` // safe range for numbers, inclusive
	Max      *float64 `json:"max,omitempty"`
	Integer  bool     `json:"integer,omitempty"`
	// Strength is "higher" or "lower" for the argument that makes the fault
	// stronger (at most one per action), "" otherwise.
	Strength string   `json:"strength,omitempty"`
	Enum     []string `json:"enum,omitempty"` // allowed string values
}

// Range is a helper for Arg.Min and Arg.Max.
func Range(min, max float64) (*float64, *float64) { return &min, &max }

func (a Arg) check() error {
	if a.Name == "" || a.Help == "" {
		return fmt.Errorf("arg %q: name and help are required", a.Name)
	}
	switch a.Type {
	case Number, String, Bool, Path, List, Object:
	default:
		return fmt.Errorf("arg %s: type %q", a.Name, a.Type)
	}
	if a.Strength != "" && a.Strength != "higher" && a.Strength != "lower" {
		return fmt.Errorf("arg %s: strength %q", a.Name, a.Strength)
	}
	if (a.Min != nil || a.Max != nil || a.Integer || a.Strength != "") && a.Type != Number {
		return fmt.Errorf("arg %s: range, integer and strength are for numbers", a.Name)
	}
	if a.Default != nil {
		if err := a.CheckValue(a.Default); err != nil {
			return fmt.Errorf("default: %w", err)
		}
	}
	return nil
}

// CheckValue checks one value against the argument's type, range and enum.
func (a Arg) CheckValue(v any) error {
	switch a.Type {
	case Number:
		f, ok := toFloat(v)
		if !ok {
			return fmt.Errorf("%s: %v is not a number", a.Name, v)
		}
		if math.IsNaN(f) || (a.Min != nil && f < *a.Min) || (a.Max != nil && f > *a.Max) {
			return fmt.Errorf("%s=%v outside the safe range %s", a.Name, f, a.RangeString())
		}
		if a.Integer && f != math.Trunc(f) {
			return fmt.Errorf("%s=%v must be a whole number", a.Name, f)
		}
	case String, Path:
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: %v is not a string", a.Name, v)
		}
		if len(a.Enum) > 0 {
			for _, e := range a.Enum {
				if e == s {
					return nil
				}
			}
			return fmt.Errorf("%s=%q is not one of %v", a.Name, s, a.Enum)
		}
	case Bool:
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s: %v is not true or false", a.Name, v)
		}
	case List:
		if _, ok := v.([]any); !ok {
			if _, ok := v.([]string); !ok {
				return fmt.Errorf("%s: %v is not a list", a.Name, v)
			}
		}
	}
	return nil
}

// RangeString renders the safe range, e.g. "1..5000".
func (a Arg) RangeString() string {
	lo, hi := "-inf", "inf"
	if a.Min != nil {
		lo = strconv.FormatFloat(*a.Min, 'g', -1, 64)
	}
	if a.Max != nil {
		hi = strconv.FormatFloat(*a.Max, 'g', -1, 64)
	}
	return lo + ".." + hi
}

// Arg returns the declared argument by name.
func (s Spec) Arg(name string) (Arg, bool) {
	for _, a := range s.Args {
		if a.Name == name {
			return a, true
		}
	}
	return Arg{}, false
}

// CheckArgs checks a full set of resolved arguments: no unknown names, every
// required argument present, every value of the right type and in range.
func (s Spec) CheckArgs(args Args) error {
	names := make([]string, 0, len(args))
	for k := range args {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		a, ok := s.Arg(k)
		if !ok {
			return fmt.Errorf("%s: unknown argument %q", s.Name, k)
		}
		if err := a.CheckValue(args[k]); err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
	}
	for _, a := range s.Args {
		if _, ok := args[a.Name]; a.Required && !ok {
			return fmt.Errorf("%s: argument %s is required", s.Name, a.Name)
		}
	}
	return nil
}

// WithDefaults returns args with declared defaults filled in.
func (s Spec) WithDefaults(args Args) Args {
	out := Args{}
	for _, a := range s.Args {
		if a.Default != nil {
			out[a.Name] = a.Default
		}
	}
	for k, v := range args {
		out[k] = v
	}
	return out
}

// Args are resolved argument values.
type Args map[string]any

// Str returns a string argument ("" when absent).
func (a Args) Str(name string) string {
	switch v := a[name].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// Num returns a number argument (0 when absent).
func (a Args) Num(name string) float64 {
	f, _ := toFloat(a[name])
	return f
}

// Int returns a number argument as an int.
func (a Args) Int(name string) int { return int(a.Num(name)) }

// Bool returns a bool argument (false when absent).
func (a Args) Bool(name string) bool {
	b, _ := a[name].(bool)
	return b
}

// Strings returns a list argument as strings.
func (a Args) Strings(name string) []string {
	switch v := a[name].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			out = append(out, fmt.Sprint(x))
		}
		return out
	}
	return nil
}

// Decode converts an object argument into v through JSON.
func (a Args) Decode(name string, v any) error {
	b, err := json.Marshal(a[name])
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	}
	return 0, false
}

// Ptr returns a pointer to v (for Arg.Min and Arg.Max).
func Ptr(v float64) *float64 { return &v }
