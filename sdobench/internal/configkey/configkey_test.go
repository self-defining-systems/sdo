package configkey

import (
	"reflect"
	"strings"
	"testing"
)

const jsonDoc = `{
  "$schema": "https://example.test/flags.json",
  "flags": {
    "paymentFailure": {"description": "fail n%", "state": "ENABLED", "variants": {"on": 0.5, "off": 0}, "defaultVariant": "off"},
    "slash/key": {"defaultVariant": "off", "n": [1, {"deep": true}]}
  }
}
`

const yamlDoc = `# service settings
server:
  port: 8080            # listen port
  read_timeout: "30s"
  name: 'api'
  tags: [a, b]
  motd: |
    hello
    world
limits:
  - name: cpu
    value: 500m
  - name: mem
    value: 1Gi
enabled: true
`

const iniDoc = `# comment
top = 1
[server]
port = 8080
read_timeout=30s  
host: not-a-separator-here
[db.pool]
max_conns = 20
; another comment
idle_timeout = 5m
`

func TestEntriesJSON(t *testing.T) {
	es, err := Entries(JSON, jsonDoc)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range es {
		got[e.Path] = e.Kind + ":" + e.Value
	}
	want := map[string]string{
		"/$schema":                             "string:https://example.test/flags.json",
		"/flags/paymentFailure/description":    "string:fail n%",
		"/flags/paymentFailure/state":          "string:ENABLED",
		"/flags/paymentFailure/variants/on":    "number:0.5",
		"/flags/paymentFailure/variants/off":   "number:0",
		"/flags/paymentFailure/defaultVariant": "string:off",
		"/flags/slash~1key/defaultVariant":     "string:off",
		"/flags/slash~1key/n/0":                "number:1",
		"/flags/slash~1key/n/1/deep":           "bool:true",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entries:\n got %v\nwant %v", got, want)
	}
	for _, e := range es {
		if e.Path == "/flags/paymentFailure/defaultVariant" && e.Name != "defaultVariant" {
			t.Errorf("name = %q", e.Name)
		}
	}
}

func TestEntriesYAML(t *testing.T) {
	es, err := Entries(YAML, yamlDoc)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range es {
		got[e.Path] = e.Kind + ":" + e.Value
	}
	want := map[string]string{
		"/server/port":         "number:8080",
		"/server/read_timeout": "string:30s",
		"/server/name":         "string:api",
		"/limits/0/name":       "string:cpu",
		"/limits/0/value":      "string:500m",
		"/limits/1/name":       "string:mem",
		"/limits/1/value":      "string:1Gi",
		"/enabled":             "bool:true",
	}
	if !reflect.DeepEqual(got, want) { // flow lists and block scalars are not leaves
		t.Fatalf("entries:\n got %v\nwant %v", got, want)
	}
}

func TestEntriesINI(t *testing.T) {
	es, err := Entries(INI, iniDoc)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range es {
		got[e.Path] = e.Kind + ":" + e.Value
	}
	want := map[string]string{
		"top":                  "number:1",
		"server.port":          "number:8080",
		"server.read_timeout":  "string:30s",
		"db.pool.max_conns":    "number:20",
		"db.pool.idle_timeout": "string:5m",
	}
	if !reflect.DeepEqual(got, want) { // "host: ..." has no "=": not an entry
		t.Fatalf("entries:\n got %v\nwant %v", got, want)
	}
}

// Set changes only the value's bytes: formatting, comments, order and every
// other key stay as they were.
func TestSetKeepsEverythingElse(t *testing.T) {
	cases := []struct {
		name   string
		f      Format
		text   string
		path   string
		value  any
		expect string
	}{
		{"json string", JSON, jsonDoc, "/flags/paymentFailure/defaultVariant", "on",
			strings.Replace(jsonDoc, `"defaultVariant": "off"},
    "slash`, `"defaultVariant": "on"},
    "slash`, 1)},
		{"json number", JSON, jsonDoc, "/flags/paymentFailure/variants/on", 1.0,
			strings.Replace(jsonDoc, `"on": 0.5`, `"on": 1`, 1)},
		{"json escaped pointer", JSON, jsonDoc, "/flags/slash~1key/n/1/deep", false,
			strings.Replace(jsonDoc, `"deep": true`, `"deep": false`, 1)},
		{"yaml number keeps comment", YAML, yamlDoc, "/server/port", 9090.0,
			strings.Replace(yamlDoc, "8080            # listen", "9090            # listen", 1)},
		{"yaml double quoted stays quoted", YAML, yamlDoc, "/server/read_timeout", "1ms",
			strings.Replace(yamlDoc, `"30s"`, `"1ms"`, 1)},
		{"yaml single quoted stays quoted", YAML, yamlDoc, "/server/name", "it's",
			strings.Replace(yamlDoc, `'api'`, `'it''s'`, 1)},
		{"yaml list item map", YAML, yamlDoc, "/limits/1/value", "1Mi",
			strings.Replace(yamlDoc, "value: 1Gi", `value: "1Mi"`, 1)},
		{"yaml bool", YAML, yamlDoc, "/enabled", false, strings.Replace(yamlDoc, "enabled: true", "enabled: false", 1)},
		{"ini keeps trailing blanks out", INI, iniDoc, "server.read_timeout", "1ms",
			strings.Replace(iniDoc, "read_timeout=30s  ", "read_timeout=1ms  ", 1)},
		{"ini dotted section", INI, iniDoc, "db.pool.max_conns", 1.0, strings.Replace(iniDoc, "max_conns = 20", "max_conns = 1", 1)},
		{"ini top level", INI, iniDoc, "top", "x", strings.Replace(iniDoc, "top = 1", "top = x", 1)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Set(c.f, c.text, c.path, c.value)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.expect {
				t.Fatalf("got:\n%s\nwant:\n%s", got, c.expect)
			}
			// every other entry is unchanged
			before, _ := Entries(c.f, c.text)
			after, err := Entries(c.f, got)
			if err != nil {
				t.Fatal(err)
			}
			if len(before) != len(after) {
				t.Fatalf("%d entries before, %d after", len(before), len(after))
			}
			for i := range before {
				if before[i].Path != c.path && before[i] != after[i] {
					t.Errorf("entry %s changed: %+v -> %+v", before[i].Path, before[i], after[i])
				}
			}
		})
	}
}

func TestSetErrors(t *testing.T) {
	for _, c := range []struct {
		f          Format
		text, path string
		value      any
		want       string
	}{
		{JSON, jsonDoc, "/flags/nope/defaultVariant", "on", "no key"},
		{JSON, "{not json", "/a", 1.0, "parse"},
		{YAML, yamlDoc, "/server/motd", "x", "block scalar"},
		{YAML, yamlDoc, "/server/tags", "x", "flow"},
		{YAML, yamlDoc, "/nope", "x", "no key"},
		{INI, iniDoc, "server.nope", "x", "no key"},
		{INI, "a=1\na=2\n", "a", "3", "more than once"},
		{INI, iniDoc, "top", "two\nlines", "newline"},
		{JSON, jsonDoc, "/flags/paymentFailure/state", []any{}, "scalar"},
	} {
		_, err := Set(c.f, c.text, c.path, c.value)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: err = %v, want %q", c.f, c.path, err, c.want)
		}
	}
}

func TestDetect(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       Format
		ok         bool
	}{
		{"demo.flagd.json", "{}", JSON, true},
		{"app.yaml", "a: 1\n", YAML, true},
		{"app.yml", "a: 1\n", YAML, true},
		{"app.ini", "a=1\n", INI, true},
		{"app.conf", "a=1\n", INI, true},
		{"app.properties", "a=1\n", INI, true},
		{"settings", `{"a": 1}`, JSON, true}, // no extension: JSON by content
		{"settings", "a=1\n", INI, false},    // no extension, not JSON: not guessed
		{"nginx.conf", "server {\n  listen 80;\n}\n", INI, false},
		{"bad.json", "not json", JSON, false},
	} {
		f, err := Detect(c.name, c.text)
		if (err == nil) != c.ok || (c.ok && f != c.want) {
			t.Errorf("Detect(%q) = %q, %v; want %q ok=%v", c.name, f, err, c.want, c.ok)
		}
	}
}

func TestGetValueAndLiteral(t *testing.T) {
	e, ok, err := Lookup(JSON, jsonDoc, "/flags/paymentFailure/variants/on")
	if err != nil || !ok || e.Literal != "0.5" || e.Value != "0.5" || e.Kind != "number" {
		t.Fatalf("%+v %v %v", e, ok, err)
	}
	if _, ok, _ := Lookup(JSON, jsonDoc, "/nope"); ok {
		t.Error("absent key found")
	}
}
