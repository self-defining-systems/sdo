package storestatement

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// keyWorld fakes a small redis key store in s.Extra: "key:<name>" holds the
// value ("" = missing), "ttlms:<name>" the PTTL in ms ("" = no expiry).
func keyWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/cache", map[string]string{"app": "cache"})
	s.AddPod(conformance.Pod{Name: "cache-1", Labels: map[string]string{"app": "cache"}, PID: 7})
	repr := func(v string) string {
		v = strings.ReplaceAll(v, `\`, `\\`)
		v = strings.ReplaceAll(v, `"`, `\"`)
		return `"` + v + `"`
	}
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, stdin []byte, name string, args []string) ([]byte, error, bool) {
		if name != "kubectl" {
			return nil, nil, false
		}
		i := -1
		for j, a := range args {
			if a == "redis-cli" {
				i = j
				break
			}
		}
		if i < 0 {
			return nil, nil, false
		}
		tokens := args[i+1:]
		// Drop a leading "--no-raw" or "-x" flag (both used by the captures path).
		raw := false
		for len(tokens) > 0 && strings.HasPrefix(tokens[0], "-") {
			if tokens[0] == "-x" {
				raw = true
			}
			tokens = tokens[1:]
		}
		if len(tokens) == 0 {
			return nil, nil, false
		}
		switch tokens[0] {
		case "PTTL":
			key := tokens[1]
			v, ok := s.Extra["key:"+key]
			if !ok {
				return []byte("(integer) -2"), nil, true
			}
			_ = v
			ttl := s.Extra["ttlms:"+key]
			if ttl == "" {
				ttl = "-1"
			}
			return []byte("(integer) " + ttl), nil, true
		case "DUMP":
			key := tokens[1]
			v, ok := s.Extra["key:"+key]
			if !ok {
				return []byte("(nil)"), nil, true
			}
			return []byte(repr(v)), nil, true
		case "DEL":
			key := tokens[1]
			delete(s.Extra, "key:"+key)
			delete(s.Extra, "ttlms:"+key)
			return []byte("(integer) 1"), nil, true
		case "RESTORE":
			key := tokens[1]
			if raw {
				s.Extra["key:"+key] = string(stdin)
				if tokens[2] != "0" {
					s.Extra["ttlms:"+key] = tokens[2]
				}
			}
			return []byte("OK"), nil, true
		case "SET":
			key, val := tokens[1], tokens[2]
			s.Extra["key:"+key] = val
			return []byte("OK"), nil, true
		case "GET":
			key := tokens[1]
			return []byte(s.Extra["key:"+key]), nil, true
		}
		return nil, nil, false
	})
	return s
}

func TestCaptureAndRestoreKeysRoundTrip(t *testing.T) {
	s := keyWorld()
	s.Extra["key:present"] = `a "quoted" value with \backslash`
	s.Extra["ttlms:present"] = "5000"
	// "missing" is left absent on purpose.

	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	a := action.Args{"workload": "deploy/cache", "protocol": "redis", "captures": []any{"present", "missing"}}
	statePath := t.TempDir() + "/state.json"

	var st captured
	if err := captureKeys(t.Context(), e, a, &st, statePath); err != nil {
		t.Fatal(err)
	}
	if !st.Keys["present"].Exists || st.Keys["present"].TTLMS != 5000 {
		t.Fatalf("present: %+v", st.Keys["present"])
	}
	if st.Keys["missing"].Exists {
		t.Fatalf("missing: %+v", st.Keys["missing"])
	}

	// The fault damages both keys.
	s.Extra["key:present"] = "corrupted"
	s.Extra["key:missing"] = "should not exist"
	delete(s.Extra, "ttlms:present")

	if err := restoreKeys(t.Context(), e, a, st); err != nil {
		t.Fatal(err)
	}
	if got := s.Extra["key:present"]; got != `a "quoted" value with \backslash` {
		t.Errorf("present restored to %q", got)
	}
	if got := s.Extra["ttlms:present"]; got != "5000" {
		t.Errorf("present ttl restored to %q, want 5000", got)
	}
	if _, ok := s.Extra["key:missing"]; ok {
		t.Errorf("missing key must be absent after restore, got %q", s.Extra["key:missing"])
	}

	// A second restore is harmless (idempotent).
	if err := restoreKeys(t.Context(), e, a, st); err != nil {
		t.Fatal(err)
	}
	if got := s.Extra["key:present"]; got != `a "quoted" value with \backslash` {
		t.Errorf("present after second restore: %q", got)
	}
}

func TestCaptureKeysOnlyForRedis(t *testing.T) {
	s := keyWorld()
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	a := action.Args{"workload": "deploy/cache", "protocol": "postgres", "captures": []any{"x"}}
	var st captured
	if err := captureKeys(t.Context(), e, a, &st, t.TempDir()+"/state.json"); err == nil {
		t.Error("captures on a non-redis protocol must be an error")
	}
}

func TestDecodeReprStringRoundTrip(t *testing.T) {
	cases := []string{"", "plain", `has "quotes" and \backslash`, "line\nbreak\ttab"}
	for _, v := range cases {
		repr := `"` + strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), `"`, `\"`) + `"`
		got, err := decodeReprString(repr)
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if string(got) != v {
			t.Errorf("decodeReprString(%q) = %q, want %q", repr, got, v)
		}
	}
	if _, err := decodeReprString(`\xC0\x01`); err == nil {
		t.Error("a hex escape outside quotes must be rejected")
	}
	got, err := decodeReprString(`"\x41\x00\x42"`)
	if err != nil || string(got) != "A\x00B" {
		t.Errorf("hex escape round trip: %q, %v", got, err)
	}
}

// TestConformanceWithCaptures runs the store-statement action through the
// conformance kit with a captures-only fault (statement/undo are no-ops; the
// damage and its repair both touch the key directly, like captureKeys and
// restoreKeys do).
func TestConformanceWithCaptures(t *testing.T) {
	world := func() *conformance.Sim {
		s := keyWorld()
		s.Extra["key:k"] = "original"
		return s
	}
	conformance.Run(t, conformance.Case{Action: storeStatement{}, World: world, Args: action.Args{
		"workload": "deploy/cache", "protocol": "redis", "captures": []any{"k"},
		"statement": []any{"SET", "k", "damaged"},
		"undo":      []any{"GET", "k"},
		"check":     []any{"GET", "k"}, "check_match": "^damaged$",
	}})
}
