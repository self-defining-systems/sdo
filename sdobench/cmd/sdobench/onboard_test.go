package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

func TestParseInterspersed(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	v := fs.String("pack", "", "")
	pos, err := parseInterspersed(fs, []string{"a", "--pack", "p", "b"})
	if err != nil || *v != "p" || strings.Join(pos, ",") != "a,b" {
		t.Fatalf("%v %q %v", err, *v, pos)
	}
}

// The onboarding flow without a cluster: scaffold a pack, scaffold a fault
// from a target map, lint it (TODOs), and the commands' exit codes.
func TestPackInitFaultNewLint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	if c := packInit([]string{dir, "--entry-service", "web", "--entry-port", "80", "--images", "example/web:1"}); c != 0 {
		t.Fatalf("pack init: %d", c)
	}
	if c := packInit([]string{dir, "--entry-service", "web", "--entry-port", "80"}); c == 0 {
		t.Fatal("pack init overwrote a pack")
	}
	if c := packCheck([]string{"--pack", dir}); c != 1 {
		t.Fatalf("pack check of a scaffold: %d, want 1 (TODOs)", c)
	}
	m := targets.Map{Namespace: "demo1", Targets: []targets.Target{{ID: "dependency:deploy/db:27017", Kind: "dependency",
		Attrs: map[string]any{"workload": "deploy/db", "kind": "mongo"}}}}
	tpath := filepath.Join(t.TempDir(), "t.json")
	b, _ := json.Marshal(m)
	if err := os.WriteFile(tpath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if c := faultNew([]string{"--pack", dir, "--name", "orders-index-dropped", "--targets", tpath, "--target", "dependency:deploy/db:27017", "--action", "store-statement"}); c != 0 {
		t.Fatalf("fault new: %d", c)
	}
	if c := faultNew([]string{"--pack", dir, "--name", "x", "--targets", tpath, "--target", "dependency:deploy/nope:1", "--action", "store-statement"}); c == 0 {
		t.Fatal("unknown target accepted")
	}
	var out bytes.Buffer
	if c := faultLint([]string{"--pack", dir, "--targets", tpath}, &out); c != 1 || !strings.Contains(out.String(), "TODO") {
		t.Fatalf("lint of a scaffolded fault: %d\n%s", c, out.String())
	}
	out.Reset()
	if c := faultLint([]string{"--pack", dir, "nope"}, &out); c != 1 || !strings.Contains(out.String(), "no such entry") {
		t.Fatalf("%d %s", c, out.String())
	}
}

func TestFaultLintExamplePacks(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "..", "examples", "*", "app.yaml"))
	for _, f := range files {
		p := filepath.Dir(f)
		var out bytes.Buffer
		if c := faultLint([]string{"--pack", p}, &out); c != 0 {
			t.Errorf("%s: %d\n%s", p, c, out.String())
		}
	}
}

func TestSaveInstanceReplacesByTemplate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "instances.json")
	a := template.Instance{Template: "a", Target: targets.Target{ID: "dependency:deploy/x:1", Kind: "dependency"}}
	b := template.Instance{Template: "b", Target: targets.Target{ID: "dependency:deploy/x:1", Kind: "dependency"}}
	for _, in := range []template.Instance{a, b, a} {
		if err := saveInstance(path, "ns", in); err != nil {
			t.Fatal(err)
		}
	}
	var f instanceFile
	if err := readJSON(path, &f); err != nil || len(f.Instances) != 2 || f.Namespace != "ns" {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestScreensOnly(t *testing.T) {
	jobs := []run.Job{{Fault: "a", Screen: true}, {Fault: "a", Operator: "noop"}, {Fault: "b", Screen: true}}
	if got := screensOnly(jobs); len(got) != 2 || !got[0].Screen || !got[1].Screen {
		t.Fatalf("%+v", got)
	}
}

func TestPerTemplateSample(t *testing.T) {
	var ins []template.Instance
	for i := 0; i < 10; i++ {
		ins = append(ins, template.Instance{Template: "a", Target: targets.Target{ID: fmt.Sprint(i)}})
	}
	ins = append(ins, template.Instance{Template: "b"})
	for i := 0; i < 10; i++ {
		ins = append(ins, template.Instance{Template: "c", Target: targets.Target{ID: fmt.Sprint(i)}})
	}
	got := perTemplateSample(ins, 2)
	if len(got) != 5 || got[0].Target.ID != "0" || got[1].Target.ID != "5" || got[2].Template != "b" {
		t.Fatalf("%+v", got)
	}
	// The next template starts one target further, so samples cover different components.
	if got[3].Target.ID != "2" || got[4].Target.ID != "7" {
		t.Fatalf("not shifted: %+v", got[3:])
	}
	if len(perTemplateSample(ins, 0)) != 21 {
		t.Fatal("0 must keep all")
	}
}

func TestNoopRecordsFromSeveralSuites(t *testing.T) {
	var dirs []string
	for i, line := range []string{
		`{"fault":"f@t","operator":"noop","seed":1,"valid":true}` + "\n" + `{"fault":"f@t","operator":"noop","seed":1,"kind":"screen","valid":true}`,
		`{"fault":"f@t","operator":"noop","seed":2,"valid":true}` + "\n" + `{"fault":"g@t","operator":"noop","seed":1,"valid":true}`,
	} {
		d := filepath.Join(t.TempDir(), fmt.Sprint(i))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "runs.jsonl"), []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, d)
	}
	recs, err := noopRecords(strings.Join(dirs, ","), "f@t")
	if err != nil || len(recs) != 2 {
		t.Fatalf("%v %+v", err, recs)
	}
}

const checkFamilyYAML = `name: demo-row-flag-cleared
description: The flag that marks items as listable is cleared on a share of the rows
why: A bulk edit with a wrong filter clears the listing flag on many items, so reads of them come back empty.
fault_type: wrong
location: dependency
trigger: immediate
persistence: per-artifact
family: bad-change
content: hand-written
match: {kind: dependency, attrs: {kind: postgres}}
params:
  - {name: rows_pct, unit: "%", help: share of the rows whose flag is cleared, default: 50, min: 10, max: 100, integer: true, strength: higher}
impact: {target: "dependency:sts/db-b:5432", journeys: [put], share: 0.5, basis: "put is half of the journey weights and every put readback fails at 100% of rows"}
action: store-statement
args:
  workload: "{{target.workload}}"
  protocol: postgres
  database: app
  statement: "UPDATE items SET flag = 0 WHERE id % 100 < {{param.rows_pct}}"
  undo: "UPDATE items SET flag = 1 WHERE flag = 0"
  check: "SELECT count(*) FROM items WHERE flag = 0"
symptom: Items are written but do not come back
root_cause: {summary: "the listing flag is cleared", component: "{{target.workload}}", mechanism: data-corrupt}
evidence:
  - signal: items with a cleared flag exist
    store: {workload: "{{target.workload}}", protocol: postgres, database: app, query: "SELECT count(*) FROM items WHERE flag = 0"}
    expect: '^[1-9]'
fixes:
  - name: set the flag again
    effect: removes_cause
    steps: [{kubectl: [exec, "{{target.workload}}", --, psql, -d, app, -c, "UPDATE items SET flag = 1"]}]
rationale: the web service lists only items whose flag is 1 (web/items.go:40)
provenance: {app: demo, commit: abc123, code: [web/items.go]}
`

// checkPack writes a small pack with one family and a static inventory of two postgres dependencies.
func checkPack(t *testing.T, entry string) string {
	t.Helper()
	if err := template.Reset(nil); err != nil { // the registry is process-wide: start from the generic entries
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := map[string]string{
		"app.yaml":                          "name: demo\nup: ./up.sh\ndown: ./down.sh\nentry:\n  service: web\n  port: 80\n",
		"up.sh":                             "#!/bin/sh\n",
		"down.sh":                           "#!/bin/sh\n",
		"journeys.yaml":                     "journeys:\n  - name: put\n    write: true\n    request: {method: POST, path: /items}\n    readback:\n      request: {path: /items}\n  - name: get\n    request: {path: /items}\n",
		"faults/demo-row-flag-cleared.yaml": entry,
		"targets.json": `{"namespace":"demo","targets":[
 {"id":"dependency:sts/db-b:5432","kind":"dependency","attrs":{"workload":"sts/db-b","kind":"postgres"}},
 {"id":"dependency:sts/db-a:5432","kind":"dependency","attrs":{"workload":"sts/db-a","kind":"postgres"}},
 {"id":"dependency:deploy/cache:6379","kind":"dependency","attrs":{"workload":"deploy/cache","kind":"redis"}}]}`,
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestFaultCheckBindsAFamilyOffline(t *testing.T) {
	dir := checkPack(t, checkFamilyYAML)
	out := filepath.Join(t.TempDir(), "instances.json")
	var w bytes.Buffer
	if c := faultCheck([]string{"--pack", dir, "--out", out}, &w); c != 0 {
		t.Fatalf("exit %d\n%s", c, w.String())
	}
	for _, want := range []string{
		"demo-row-flag-cleared: 2 instances",
		"demo-row-flag-cleared@dependency:sts/db-a:5432?rows_pct=100",
		"demo-row-flag-cleared@dependency:sts/db-b:5432?rows_pct=100",
		// the admission points are on the target the impact claim names, not the first one
		"admit --id demo-row-flag-cleared@dependency:sts/db-b:5432?rows_pct=100",
		"admit --id demo-row-flag-cleared@dependency:sts/db-b:5432?rows_pct=10",
	} {
		if !strings.Contains(w.String(), want) {
			t.Errorf("missing %q in\n%s", want, w.String())
		}
	}
	ins, err := readInstances(out)
	if err != nil || len(ins) != 2 {
		t.Fatalf("the instance list is the output: %v %d", err, len(ins))
	}
}

func TestFaultCheckFailsAFamilyBelowTheHarmFloor(t *testing.T) {
	dir := checkPack(t, strings.Replace(checkFamilyYAML, "share: 0.5", "share: 0.03", 1))
	var w bytes.Buffer
	if c := faultCheck([]string{"--pack", dir}, &w); c != 1 || !strings.Contains(w.String(), "harm floor") {
		t.Fatalf("exit %d\n%s", c, w.String())
	}
}

func TestFaultCheckNeedsTheInventory(t *testing.T) {
	dir := checkPack(t, checkFamilyYAML)
	if err := os.Remove(filepath.Join(dir, "targets.json")); err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	if c := faultCheck([]string{"--pack", dir}, &w); c == 0 {
		t.Fatalf("no inventory, no check\n%s", w.String())
	}
}

func TestAdmitIDCarriesParameters(t *testing.T) {
	dir := checkPack(t, checkFamilyYAML)
	p, _ := loadPack(dir)
	if err := loadEntries(p); err != nil {
		t.Fatal(err)
	}
	en, _ := template.Get("demo-row-flag-cleared")
	m := &targets.Map{}
	b, _ := os.ReadFile(filepath.Join(dir, "targets.json"))
	if err := json.Unmarshal(b, m); err != nil {
		t.Fatal(err)
	}
	in, err := pickAdmitInstance(m, en, "demo-row-flag-cleared@dependency:sts/db-b:5432?rows_pct=100")
	if err != nil || in.Target.ID != "dependency:sts/db-b:5432" || in.Params["rows_pct"] != 100 {
		t.Fatalf("%+v %v", in, err)
	}
	if in, err = pickAdmitInstance(m, en, ""); err != nil || in.Target.ID != "dependency:sts/db-b:5432" || in.Params["rows_pct"] != 100 {
		t.Fatalf("no id picks the claimed target at the strongest point: %+v %v", in, err)
	}
	if _, err = pickAdmitInstance(m, en, "demo-row-flag-cleared@dependency:sts/db-a:5432?rows_pct=10abc"); err == nil {
		t.Fatal("trailing junk in a parameter is refused")
	}
	if _, err = pickAdmitInstance(m, en, "demo-row-flag-cleared@dependency:sts/nope:1"); err == nil {
		t.Fatal("an unknown target is refused")
	}
	if _, err = pickAdmitInstance(m, en, "demo-row-flag-cleared@dependency:sts/db-a:5432?rows_pct=5"); err == nil {
		t.Fatal("a parameter outside its range is refused")
	}
}

func TestAdmitNamesAPackFaultOrAGenericTemplate(t *testing.T) {
	dir := checkPack(t, checkFamilyYAML)
	p, _ := loadPack(dir)
	if err := loadEntries(p); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, pack string
		ok         bool
	}{
		{"demo-row-flag-cleared", p.Name, true}, // a fault of the pack
		{"scale-to-zero", p.Name, true},         // a generic template
		{"demo-row-flag-cleared", "other-app", false},
		{"no-such-entry", p.Name, false},
	} {
		en, err := admitEntry(c.name, c.pack)
		if (err == nil) != c.ok || (c.ok && en.Name != c.name) {
			t.Errorf("%s in %s: %v %v", c.name, c.pack, en, err)
		}
		if err != nil && !strings.Contains(err.Error(), c.name) {
			t.Errorf("the error names the entry: %v", err)
		}
	}
}

func TestFaultCheckNamesSelectOnlyThoseFamilies(t *testing.T) {
	dir := checkPack(t, checkFamilyYAML)
	other := strings.ReplaceAll(checkFamilyYAML, "demo-row-flag-cleared", "demo-row-flag-other")
	if err := os.WriteFile(filepath.Join(dir, "faults", "demo-row-flag-other.yaml"), []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	if c := faultCheck([]string{"--pack", dir, "demo-row-flag-cleared"}, &w); c != 0 {
		t.Fatalf("exit %d\n%s", c, w.String())
	}
	if strings.Contains(w.String(), "demo-row-flag-other") || !strings.Contains(w.String(), "1 families") {
		t.Fatalf("only the named family is checked:\n%s", w.String())
	}
}

func TestFaultLintNamesSelectOnlyThoseEntries(t *testing.T) {
	dir := checkPack(t, checkFamilyYAML)
	other := strings.ReplaceAll(checkFamilyYAML, "demo-row-flag-cleared", "demo-row-flag-other")
	if err := os.WriteFile(filepath.Join(dir, "faults", "demo-row-flag-other.yaml"), []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	if c := faultLint([]string{"--pack", dir, "demo-row-flag-cleared"}, &w); c != 0 || !strings.Contains(w.String(), "1 entries ok") {
		t.Fatalf("exit %d, only the named entry is linted:\n%s", c, w.String())
	}
}
