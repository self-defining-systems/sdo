package targets

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// A ConfigMap key mounted as a JSON, YAML or key=value file gets one config
// target per leaf scalar of the file, addressed by file and key path.
func TestDiscoverEmitsOneTargetPerKeyOfAStructuredFile(t *testing.T) {
	e := env.Env{Namespace: "ns"}.WithRunner(fakeRunner())
	m, err := Discover(context.Background(), e, Options{})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Target{}
	for _, tg := range m.Targets {
		byID[tg.ID] = tg
	}
	const base = "config:deploy/web/c/key:/etc/app/app.json#"
	dv, ok := byID[base+"/flags/pay/defaultVariant"]
	if !ok {
		t.Fatalf("no key target; config ids: %v", ids(m, "config:deploy/web/c/key:"))
	}
	for k, want := range map[string]any{
		"workload": "deploy/web", "container": "c", "via": "file-key", "object": "configmap/app", "key": "app.json",
		"file_path": "/etc/app/app.json", "key_path": "/flags/pay/defaultVariant", "key_name": "defaultVariant",
		"key_kind": "string", "file_format": "json", "key_value": "off",
	} {
		if dv.Attrs[k] != want {
			t.Errorf("attr %s = %v, want %v", k, dv.Attrs[k], want)
		}
	}
	for _, p := range []string{"/flags/pay/timeout", "/flags/pay/limit", "/flags/pay/dsn"} {
		if _, ok := byID[base+p]; !ok {
			t.Errorf("missing key target %s", p)
		}
	}
	if byID[base+"/flags/pay/limit"].Attrs["key_kind"] != "number" {
		t.Errorf("limit: %+v", byID[base+"/flags/pay/limit"].Attrs)
	}
	// text that is not a structured file, and files the app reads whole, get no key targets
	if got := ids(m, "config:deploy/web/c/key:/etc/app/notes.txt"); len(got) != 0 {
		t.Errorf("a .txt key got key targets: %v", got)
	}
	// the existing whole-file target stays, with no key attributes and no key-target via
	if f := byID["config:deploy/web/c/file:/etc/app/app.json"]; f.Attrs["via"] != "file" || f.Attrs["key_path"] != nil {
		t.Errorf("file target changed: %+v", f)
	}
	// a Secret mounted as a file never yields key targets (its content is not read)
	if got := ids(m, "config:deploy/web/c/key:/etc/tok"); len(got) != 0 {
		t.Errorf("secret key targets: %v", got)
	}
}

func ids(m *Map, prefix string) []string {
	var out []string
	for _, t := range m.Targets {
		if strings.HasPrefix(t.ID, prefix) {
			out = append(out, t.ID)
		}
	}
	return out
}

func TestKeyTargetsSkipUnaddressableAndCapTheCount(t *testing.T) {
	text := `{"a?b": 1, "ok": 2}`
	got := keyTargets(Target{ID: "x", Attrs: map[string]any{"file_path": "/f/a.json", "key": "a.json"}}, "a.json", text)
	if len(got) != 1 || got[0].Attrs["key_path"] != "/ok" {
		t.Fatalf("a path with ? cannot be part of an instance ID and is skipped: %+v", got)
	}
	var b strings.Builder
	b.WriteString("{")
	for i := 0; i < maxKeyTargets+50; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"k` + strings.Repeat("x", 1) + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + string(rune('a'+i/676)) + `": 1`)
	}
	b.WriteString("}")
	if n := len(keyTargets(Target{ID: "x", Attrs: map[string]any{"file_path": "/f/a.json", "key": "a.json"}}, "a.json", b.String())); n != maxKeyTargets {
		t.Errorf("%d key targets, want the cap %d", n, maxKeyTargets)
	}
	if n := len(keyTargets(Target{ID: "x", Attrs: map[string]any{}}, "a.json", "{broken")); n != 0 {
		t.Errorf("unparsable content gave %d targets", n)
	}
}

// The saved snapshot keeps the key's address and kind, and the value only when
// it is a bool, a duration, a mode word, or a number under a key whose name is a
// tuning knob (timeout, rate, limit ...); never under a credential-looking path,
// and every other value is the placeholder (review F2).
func TestSnapshotKeepsBenignKeyValuesOnly(t *testing.T) {
	mk := func(path, kind, value string) Target {
		name := path[strings.LastIndex(path, "/")+1:]
		return Target{ID: "config:w/c/key:/f#" + path, Kind: KindConfig, Attrs: map[string]any{
			"key_path": path, "key_name": name, "key_kind": kind, "key_value": value, "file_format": "json", "via": "file-key"}}
	}
	keep := map[string]string{ // path -> value kept
		"/defaultVariant": "off", "/state": "ENABLED", "/rate": "0.5", "/enabled": "true", "/read_timeout": "30s",
		"/pool/maxConns": "20", "/retryLimit": "5", "/replicas": "3", "/ttl_seconds": "60", "/server/port": "8080",
	}
	omit := map[string]string{ // path -> value that must not reach the snapshot
		"/name": canary, "/dsn": "postgres://u:pw@h/x", "/password": "123456", "/token": "none",
		"/pin": "482913", "/card_number": "4111111111111111", "/licenseKey": "12345678", "/pwd": "654321", "/otp": "135790",
		"/session/ttl": "99887766", "/apiKey": "1234", "/secretTimeout": "30", "/accountId": "5551234", "/signing/limit": "424242",
		"/jwtTimeout": "3600", "/userHash": "1234567", "/ssn": "123456789", "/cookie/maxAge": "600", "/bearerTimeout": "61", "/accountLimit": "9",
		"/widgets_total_x": "7123456", // no tuning stem: a bare number is omitted
		"/foo":             "31337", "/id": "9981",
	}
	var all []Target
	for p, v := range keep {
		kind := "number"
		switch v {
		case "off", "ENABLED", "30s":
			kind = "string"
		case "true":
			kind = "bool"
		}
		all = append(all, mk(p, kind, v))
	}
	for p, v := range omit {
		kind := "number"
		if strings.ContainsAny(v, ":/") || v == canary || v == "none" {
			kind = "string"
		}
		all = append(all, mk(p, kind, v))
	}
	m := &Map{Targets: all}
	out := Sanitize(m)
	b, _ := json.Marshal(out)
	for p, v := range omit {
		if strings.Contains(string(b), `"`+v+`"`) {
			t.Errorf("%s: the value %s reached the snapshot", p, v)
		}
	}
	for _, tg := range out.Targets {
		p := tg.Attrs["key_path"].(string)
		want := ValueOmitted
		if v, ok := keep[p]; ok {
			want = v
		}
		if tg.Attrs["key_value"] != want {
			t.Errorf("%s key_value = %v, want %v", p, tg.Attrs["key_value"], want)
		}
		for _, k := range []string{"key_path", "key_kind", "file_format"} {
			if tg.Attrs[k] == nil {
				t.Errorf("%s: %s dropped", p, k)
			}
		}
	}
	var kept, omitted int
	for _, tg := range out.Targets {
		if HasOmittedValue(tg) {
			omitted++
		} else {
			kept++
		}
	}
	if kept != len(keep) || omitted != len(omit) {
		t.Errorf("kept %d omitted %d, want %d and %d", kept, omitted, len(keep), len(omit))
	}
}

// A file whose map keys are data (emails, ids, tokens) puts that data in the path of every
// leaf; such leaves get no target at all (review F2, Entries path-segment safety).
func TestKeyTargetsDropLeavesWhosePathHoldsData(t *testing.T) {
	text := `{
 "users": {"alice@corp.com": {"role": "admin"}, "bob": {"role": "dev"}},
 "tokens": {"3f2a9c1d8e7b6a5f4e3d2c1b0a9f8e7d": {"owner": "x"}, "QWxhZGRpbjpvcGVuU2VzYW1l12345": {"owner": "y"}},
 "flags": {"loadGeneratorFloodHomepage": {"defaultVariant": "off"}, "recommendationCacheFailure": {"state": "ENABLED"}},
 "ok": 1
}`
	var paths []string
	for _, tg := range keyTargets(Target{ID: "x", Attrs: map[string]any{"file_path": "/f/a.json", "key": "a.json"}}, "a.json", text) {
		paths = append(paths, tg.Attrs["key_path"].(string))
	}
	want := "/users/bob/role /flags/loadGeneratorFloodHomepage/defaultVariant /flags/recommendationCacheFailure/state /ok"
	if got := strings.Join(paths, " "); got != want {
		t.Errorf("paths %q, want %q", got, want)
	}
}

func TestKeyTargetsDoNotCarryTheWholeFile(t *testing.T) {
	base := Target{ID: "config:w/c/file:/f/a.json", Attrs: map[string]any{"workload": "deploy/w", "file_path": "/f/a.json", "key": "a.json",
		"value_json": `"{\"a\": 1}"`, "wrong_value": "x", "looks_like": "number"}}
	got := keyTargets(base, "a.json", `{"a": 1}`)
	if len(got) != 1 {
		t.Fatal(got)
	}
	for _, k := range []string{"value_json", "wrong_value", "looks_like"} {
		if _, ok := got[0].Attrs[k]; ok {
			t.Errorf("key target carries %s", k)
		}
	}
	if got[0].ID != "config:w/c/key:/f/a.json#/a" {
		t.Errorf("id %s", got[0].ID)
	}
}

// ExpandKeys derives key targets from a map that has the files' text but no
// key targets (an older raw map, or a snapshot plus the file from the pack's
// data): idempotent, and a placeholder or a missing file adds nothing.
func TestExpandKeys(t *testing.T) {
	file := func(id, value string) Target {
		key := id[strings.LastIndex(id, "/")+1:]
		return Target{ID: id, Kind: KindConfig, Attrs: map[string]any{"workload": "deploy/w", "container": "c", "via": "file", "object": "configmap/cm",
			"key": key, "file_path": strings.TrimPrefix(id, "config:deploy/w/c/file:"), "value_json": value}}
	}
	m := &Map{Targets: []Target{
		file("config:deploy/w/c/file:/etc/f/flags.json", `"{\"flags\": {\"a\": {\"defaultVariant\": \"off\"}}}"`),
		file("config:deploy/w/c/file:/etc/g/gone.json", ValueOmitted),
		{ID: "config:deploy/w/c/file:/etc/h/s.json", Kind: KindConfig, Attrs: map[string]any{"via": "file", "object": "secret/s", "key": "s.json", "file_path": "/etc/h/s.json"}},
	}}
	n, err := ExpandKeys(m, nil)
	if err != nil || n != 1 {
		t.Fatalf("added %d, %v", n, err)
	}
	var found *Target
	for i := range m.Targets {
		if m.Targets[i].ID == "config:deploy/w/c/key:/etc/f/flags.json#/flags/a/defaultVariant" {
			found = &m.Targets[i]
		}
	}
	if found == nil || found.Attrs["key_value"] != "off" || found.Attrs["via"] != ViaFileKey {
		t.Fatalf("key target: %+v", found)
	}
	if n, _ := ExpandKeys(m, nil); n != 0 {
		t.Errorf("a second run added %d", n)
	}
	// the text of a file the map has no value for: given from outside, for a snapshot
	n, err = ExpandKeys(m, map[string]string{"config:deploy/w/c/file:/etc/g/gone.json": "a = 1\n[s]\nb = on\n"})
	if err == nil || !strings.Contains(err.Error(), "gone.json") {
		// gone.json is not JSON: the error says which file
		t.Fatalf("added %d, err %v", n, err)
	}
	if _, err := ExpandKeys(m, map[string]string{"config:nope": "{}"}); err == nil {
		t.Error("a text for an unknown target must be an error")
	}
}
