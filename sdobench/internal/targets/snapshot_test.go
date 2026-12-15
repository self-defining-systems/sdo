package targets

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const canary = "CANARY-s3cr3t-value-9f2c"

// leaky is a synthetic map in which every kind of value-derived attribute
// carries the canary.
func leaky() *Map {
	return &Map{Namespace: "ns", Notes: []string{"free text " + canary}, Targets: []Target{
		{ID: "config:deploy/web/web/DB_URL", Kind: KindConfig, Evidence: []string{"env DB_URL from secret/db#url"}, Attrs: map[string]any{
			"workload": "deploy/web", "name": "DB_URL", "source": "secret/db#url", "looks_like": "address",
			"wrong_value":  "postgres://u:" + canary + "@nohost/x",
			"value_json":   `"` + canary + `"`,
			"object_data":  map[string]any{"password": canary},
			"db_password":  canary, // an attribute added later, not reviewed
			"derived_hash": canary,
			"container_copy": map[string]any{"name": "web", "image": "img:1", "ports": []any{80.0},
				"env": []any{map[string]any{"name": "P", "value": canary}}, "args": []any{"--token=" + canary}},
		}},
	}}
}

func TestSanitizeDropsEveryValue(t *testing.T) {
	m := leaky()
	out := Sanitize(m)
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), canary) {
		t.Fatalf("a Secret-derived value reached the snapshot: %s", b)
	}
	a := out.Targets[0].Attrs
	if a["workload"] != "deploy/web" || a["source"] != "secret/db#url" || a["looks_like"] != "address" {
		t.Errorf("safe attributes must survive: %v", a)
	}
	for _, k := range []string{"wrong_value", "value_json", "object_data"} {
		if a[k] != ValueOmitted {
			t.Errorf("%s = %v, want the placeholder (templates still bind it)", k, a[k])
		}
	}
	for _, k := range []string{"db_password", "derived_hash"} {
		if _, ok := a[k]; ok {
			t.Errorf("unreviewed attribute %s must be dropped", k)
		}
	}
	cc, _ := a["container_copy"].(map[string]any)
	if cc["image"] != "img:1" || cc["env"] != nil || cc["args"] != nil {
		t.Errorf("container copy keeps name, image, ports, resources only: %v", cc)
	}
	if got := DroppedAttrs(m); !reflect.DeepEqual(got, []string{"db_password", "derived_hash"}) {
		t.Errorf("DroppedAttrs = %v", got)
	}
	if m.Targets[0].Attrs["wrong_value"] == ValueOmitted {
		t.Error("Sanitize must not change its input")
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), SnapshotFile)
	if err := SaveSnapshot(path, leaky()); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), canary) {
		t.Fatalf("the saved file holds a value: %s", raw)
	}
	// a hand-edited file with a value is cleaned again on load
	b, _ := json.Marshal(leaky())
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := json.Marshal(m); strings.Contains(string(out), canary) {
		t.Fatalf("LoadSnapshot returned a value: %s", out)
	}
	if _, err := LoadSnapshot(filepath.Join(t.TempDir(), "none.json")); !os.IsNotExist(err) {
		t.Errorf("a missing snapshot must be os.IsNotExist, got %v", err)
	}
}

var boundAttr = regexp.MustCompile(`target\.([a-z_]+)`)

// Every attribute a template or pack entry binds must have a reviewed
// snapshot treatment: a new binding of a new attribute fails here until
// someone decides whether it may be stored.
func TestEveryBoundAttributeIsClassified(t *testing.T) {
	root := filepath.Join("..", "..")
	var files []string
	for _, g := range []string{"templates/*.yaml", "composites/*.yaml", "examples/*/faults/*.yaml", "examples/*/composites/*.yaml"} {
		fs, _ := filepath.Glob(filepath.Join(root, g))
		files = append(files, fs...)
	}
	if len(files) < 50 {
		t.Fatalf("found only %d entry files; is the test run from the package directory?", len(files))
	}
	for _, f := range files {
		data, _ := os.ReadFile(f)
		for _, m := range boundAttr.FindAllStringSubmatch(string(data), -1) {
			switch m[1] {
			case "id", "ref", "ref_name", "kind", "attrs": // computed from the target, not stored attributes
				continue
			}
			if !IsClassifiedAttr(m[1]) {
				t.Errorf("%s binds target.%s, which snapshot.go neither keeps nor placeholders: review it and add it to safeAttrs or valueAttrs", f, m[1])
			}
		}
	}
}

var credentialLike = []*regexp.Regexp{
	regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`),             // user:password@host
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`), // key material
	regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key)\s*[=:]\s*[^\s"',;]{4,}`),
	regexp.MustCompile(`\b(glpat|ghp|gho|xox[bp]|AKIA)[-_A-Za-z0-9]{10,}`),
}

// The committed snapshots hold only allow-listed attributes and nothing
// credential-like, and saving them again changes nothing.
func TestCommittedSnapshotsAreClean(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "..", "examples", "*", SnapshotFile))
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		var m Map
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if len(m.Targets) == 0 {
			t.Errorf("%s has no targets", f)
		}
		if d := DroppedAttrs(&m); len(d) > 0 {
			t.Errorf("%s holds unreviewed attributes %v: save it again with sdobench targets --save", f, d)
		}
		again, _ := json.Marshal(Sanitize(&m))
		var a, b any
		_ = json.Unmarshal(again, &a)
		_ = json.Unmarshal(raw, &b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s is not what Sanitize writes (a value, or notes, were left in): save it again with sdobench targets --save", f)
		}
		for _, re := range credentialLike {
			if loc := re.FindString(string(raw)); loc != "" {
				t.Errorf("%s holds something credential-like (%s): %q", f, re, loc)
			}
		}
	}
}
