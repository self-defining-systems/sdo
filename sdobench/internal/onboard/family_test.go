package onboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// familyEntry hurts every journey that writes an item; it matches every postgres dependency.
const familyEntry = `name: demo-row-flag-cleared
description: The flag that marks items as listable is cleared on a share of the rows
why: A bulk edit with a wrong filter clears the listing flag on many items, so lists and reads of them come back empty.
fault_type: wrong
location: dependency
trigger: immediate
persistence: per-artifact
family: bad-change
content: hand-written
match:
  kind: dependency
  attrs: {kind: postgres}
params:
  - {name: rows_pct, unit: "%", help: share of the rows whose flag is cleared, default: 50, min: 10, max: 100, integer: true, strength: higher}
impact:
  target: "dependency:sts/db-b:5432"
  journeys: [put]
  share: 0.5
  basis: "put is 1 of 2 journey weights (rate-weighted 50% of requests); at 100% of rows every put readback fails"
action: store-statement
args:
  workload: "{{target.workload}}"
  protocol: postgres
  database: app
  capture: "SELECT count(*) FROM items WHERE flag = 0"
  statement: "UPDATE items SET flag = 0 WHERE id % 100 < {{param.rows_pct}}"
  undo: "UPDATE items SET flag = 1 WHERE flag = 0 AND {{captured}} = 0"
  check: "SELECT count(*) FROM items WHERE flag = 0"
symptom: Items are written but do not come back
root_cause: {summary: "the listing flag is cleared on {{param.rows_pct}}% of the items", component: "{{target.workload}}", mechanism: data-corrupt}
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

var familyMap = &targets.Map{Namespace: "demo", Targets: []targets.Target{
	{ID: "dependency:sts/db-b:5432", Kind: "dependency", Attrs: map[string]any{"workload": "sts/db-b", "kind": "postgres"}},
	{ID: "dependency:sts/db-a:5432", Kind: "dependency", Attrs: map[string]any{"workload": "sts/db-a", "kind": "postgres"}},
	{ID: "dependency:deploy/cache:6379", Kind: "dependency", Attrs: map[string]any{"workload": "deploy/cache", "kind": "redis"}},
}}

const twoJourneys = "journeys:\n  - name: put\n    weight: 1\n    write: true\n    vars: {id: \"{{uuid}}\"}\n    request: {method: POST, path: \"/items/{{id}}\"}\n    readback:\n      request: {path: \"/items/{{id}}\"}\n  - name: get\n    weight: 1\n    request: {path: \"/items\"}\n"

// familyWorld loads the entry into a pack on disk (the registry the instances
// are built from) and returns it with its journeys.
func familyWorld(t *testing.T, entry, journeys string) (*template.Entry, *journey.Spec) {
	t.Helper()
	files := map[string]string{"journeys.yaml": journeys}
	dir := writePack(t, files)
	en, err := template.Parse([]byte(entry))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "faults"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "faults", en.Name+".yaml"), []byte(entry), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := template.Reset(nil); err != nil { // the registry is process-wide
		t.Fatal(err)
	}
	if err := template.LoadPack(dir, "demo"); err != nil {
		t.Fatal(err)
	}
	en, _ = template.Get(en.Name)
	p, err := apppack.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := journey.LoadSpec(p.JourneysPath)
	if err != nil {
		t.Fatal(err)
	}
	return en, spec
}

func TestFamilyBindsToEveryMatchingTarget(t *testing.T) {
	en, spec := familyWorld(t, familyEntry, twoJourneys)
	f := CheckFamily(en, familyMap, spec)
	if errs := errorsOf(f.Findings); len(errs) > 0 {
		t.Fatalf("a good family: %v", errs)
	}
	if len(f.Instances) != 2 {
		t.Fatalf("two postgres targets, got %d instances", len(f.Instances))
	}
	// target order is by ID, so the first target is db-a
	if got := f.Instances[0].Target.ID; got != "dependency:sts/db-a:5432" {
		t.Errorf("instances are in target order: first is %s", got)
	}
	// the instances are at the strongest point: that is what the share claims and what a suite runs
	for _, in := range f.Instances {
		if in.Params["rows_pct"] != 100 {
			t.Errorf("%s runs at rows_pct=%v, want the strongest end", in.ID(), in.Params["rows_pct"])
		}
	}
}

// The admission points are on the target the impact claim is about, not the
// first one in ID order: a weak target would be measured against a claim made
// for another.
func TestAdmissionPointsAreOnTheClaimedTarget(t *testing.T) {
	en, spec := familyWorld(t, familyEntry, twoJourneys)
	f := CheckFamily(en, familyMap, spec)
	if f.Strongest != "demo-row-flag-cleared@dependency:sts/db-b:5432?rows_pct=100" || f.Mild != "demo-row-flag-cleared@dependency:sts/db-b:5432?rows_pct=10" {
		t.Errorf("admission points: strongest %q, mild %q", f.Strongest, f.Mild)
	}
	// no target named: the first one, with a warning that says so
	src := strings.Replace(familyEntry, "  target: \"dependency:sts/db-b:5432\"\n", "", 1)
	src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-notarget", 1)
	en, spec = familyWorld(t, src, twoJourneys)
	f = CheckFamily(en, familyMap, spec)
	if !strings.Contains(f.Strongest, "sts/db-a") || !hasFinding(f.Findings, Warn, "names no target") {
		t.Errorf("fallback to the first target with a warning: %q %v", f.Strongest, f.Findings)
	}
	// a claimed target the family does not bind is an error
	src = strings.Replace(familyEntry, `target: "dependency:sts/db-b:5432"`, `target: "dependency:sts/db-z:5432"`, 1)
	src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-nobound", 1)
	en, spec = familyWorld(t, src, twoJourneys)
	if f = CheckFamily(en, familyMap, spec); !hasFinding(f.Findings, Error, "db-z") {
		t.Errorf("a claim about a target that is not bound: %v", f.Findings)
	}
	// a pattern names the first bound target it covers
	src = strings.Replace(familyEntry, `target: "dependency:sts/db-b:5432"`, `target: "dependency:sts/db-*"`, 1)
	src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-pattern", 1)
	en, spec = familyWorld(t, src, twoJourneys)
	if f = CheckFamily(en, familyMap, spec); !strings.Contains(f.Strongest, "sts/db-a") || len(errorsOf(f.Findings)) > 0 {
		t.Errorf("a pattern: %q %v", f.Strongest, f.Findings)
	}
}

// A parameter without a direction is exercised at both ends beside the diagonal.
func TestParametersWithoutADirectionAreExercisedAtBothEnds(t *testing.T) {
	src := strings.Replace(familyEntry, `params:
`, `params:
  - {name: batch, help: rows per statement, default: 10, min: 1, max: 50, integer: true}
`, 1)
	src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-extra", 1)
	src = strings.Replace(src, `"UPDATE items SET flag = 0 WHERE id % 100 < {{param.rows_pct}}"`, `"UPDATE items SET flag = 0 WHERE id % 100 < {{param.rows_pct}} AND {{param.batch}} > 0"`, 1)
	en, spec := familyWorld(t, src, twoJourneys)
	f := CheckFamily(en, familyMap, spec)
	if errs := errorsOf(f.Findings); len(errs) > 0 {
		t.Fatalf("%v", errs)
	}
	var ids []string
	for _, p := range f.Extra {
		ids = append(ids, p.ID)
	}
	want := []string{"demo-row-flag-cleared-extra@dependency:sts/db-b:5432?batch=1,rows_pct=100", "demo-row-flag-cleared-extra@dependency:sts/db-b:5432?batch=50,rows_pct=100"}
	if strings.Join(ids, " ") != strings.Join(want, " ") {
		t.Errorf("extra points %v, want %v", ids, want)
	}
}

// The share is in the unit the admission bar is in: failed user requests,
// readbacks included. A readback-only failure counts only the readbacks, and
// the bound counts the journeys' requests plus their readbacks.
func TestShareBoundCountsReadbacks(t *testing.T) {
	// put (write, weight 1) and get (weight 3): readback_share defaults to 0.3.
	// Failing put and its readbacks: 0.7*(1/4) + 0.3*(1/1) = 0.475
	journeys := strings.Replace(twoJourneys, "weight: 1\n    request: {path: \"/items\"}", "weight: 3\n    request: {path: \"/items\"}", 1)
	src := strings.Replace(familyEntry, "share: 0.5", "share: 0.5", 1)
	src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-rb", 1)
	en, spec := familyWorld(t, src, journeys)
	if f := CheckFamily(en, familyMap, spec); !hasFinding(f.Findings, Error, "carry") {
		t.Errorf("0.5 is above 0.475, what put and its readbacks carry: %v", f.Findings)
	}
	src = strings.Replace(src, "share: 0.5", "share: 0.45", 1)
	src = strings.Replace(src, "name: demo-row-flag-cleared-rb", "name: demo-row-flag-cleared-rb2", 1)
	en, spec = familyWorld(t, src, journeys)
	if f := CheckFamily(en, familyMap, spec); hasFinding(f.Findings, Error, "carry") {
		t.Errorf("0.45 is within what put and its readbacks carry: %v", f.Findings)
	}
}

func TestFamilyHarmClaim(t *testing.T) {
	cases := []struct{ name, from, to, journeys, want string }{
		{"no impact", "impact:\n  target: \"dependency:sts/db-b:5432\"\n  journeys: [put]\n  share: 0.5\n  basis: \"put is 1 of 2 journey weights (rate-weighted 50% of requests); at 100% of rows every put readback fails\"\n", "", twoJourneys, "impact"},
		{"below the floor", "share: 0.5", "share: 0.05", twoJourneys, "harm floor"},
		{"above what the journeys carry", "share: 0.5", "share: 0.8", twoJourneys, "carry"},
		{"journey missing from the pack", "journeys: [put]", "journeys: [put, ghost]", twoJourneys, "ghost"},
		{"no basis", `basis: "put is 1 of 2 journey weights (rate-weighted 50% of requests); at 100% of rows every put readback fails"`, `basis: ""`, twoJourneys, "basis"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := strings.Replace(familyEntry, c.from, c.to, 1)
			if src == familyEntry {
				t.Fatalf("replacement did not apply")
			}
			// a distinct name per case: the registry is global
			src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-"+strings.ReplaceAll(c.name, " ", "-"), 1)
			en, spec := familyWorld(t, src, c.journeys)
			if f := CheckFamily(en, familyMap, spec); !hasFinding(f.Findings, Error, c.want) {
				t.Fatalf("want error %q, got %v", c.want, f.Findings)
			}
		})
	}
}

// below_floor turns the harm-floor error into a warning for an entry with a
// measured admission, and an empty reason is refused.
func TestBelowFloorNeedsAMeasuredReason(t *testing.T) {
	cases := []struct {
		name, reason string
		wantLevel    string
		want         string
	}{
		{"cited", `below_floor: "admitted live: 21-24 bad s of 46 in 3 trials"`, Warn, "admitted live"},
		{"empty", `below_floor: ""`, Error, "below_floor needs a reason"},
		{"blank", `below_floor: "   "`, Error, "below_floor needs a reason"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := strings.Replace(familyEntry, "share: 0.5", "share: 0.05\n  "+c.reason, 1)
			src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-bf-"+c.name, 1)
			en, spec := familyWorld(t, src, twoJourneys)
			f := CheckFamily(en, familyMap, spec)
			if !hasFinding(f.Findings, c.wantLevel, c.want) {
				t.Fatalf("want %s %q, got %v", c.wantLevel, c.want, f.Findings)
			}
			if c.wantLevel == Warn && (hasFinding(f.Findings, Error, "harm floor") || len(errorsOf(f.Findings)) > 0) {
				t.Fatalf("a cited below_floor leaves no error: %v", f.Findings)
			}
		})
	}
}

func TestFamilyUndoAndEvidenceAreChecked(t *testing.T) {
	cases := []struct{ name, from, to, want string }{
		{"undo repeats the statement", `undo: "UPDATE items SET flag = 1 WHERE flag = 0 AND {{captured}} = 0"`, `undo: "UPDATE items SET flag = 0 WHERE id % 100 < {{param.rows_pct}}"`, "undo"},
		{"captured value without capture", `  capture: "SELECT count(*) FROM items WHERE flag = 0"` + "\n", "", "captured"},
		{"evidence names a workload the app lacks", `evidence:
  - signal: items with a cleared flag exist
    store: {workload: "{{target.workload}}"`, `evidence:
  - signal: items with a cleared flag exist
    store: {workload: "sts/ghost"`, "ghost"},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := strings.Replace(familyEntry, c.from, c.to, 1)
			if src == familyEntry {
				t.Fatalf("replacement did not apply")
			}
			src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-u"+string(rune('a'+i)), 1)
			en, spec := familyWorld(t, src, twoJourneys)
			if f := CheckFamily(en, familyMap, spec); !hasFinding(f.Findings, Error, c.want) {
				t.Fatalf("want error %q, got %v", c.want, f.Findings)
			}
		})
	}
}

func TestFamilyThatMatchesNothingIsAnError(t *testing.T) {
	src := strings.Replace(familyEntry, "attrs: {kind: postgres}", "attrs: {kind: mongo}", 1)
	src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-none", 1)
	en, spec := familyWorld(t, src, twoJourneys)
	f := CheckFamily(en, familyMap, spec)
	if !hasFinding(f.Findings, Error, "no target") || len(f.Instances) != 0 {
		t.Fatalf("%v %d", f.Findings, len(f.Instances))
	}
}

func TestPatternMatchIsAllowedForAppSpecificEntries(t *testing.T) {
	en, _ := familyWorld(t, strings.Replace(familyEntry, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-lint", 1), twoJourneys)
	if errs := errorsOf(LintEntry(en, familyMap)); len(errs) > 0 {
		t.Fatalf("a family matched by attributes lints clean: %v", errs)
	}
}

// A flow that sends a request first fails when that request does: the bound says which unnamed flows send what.
func TestShareBoundNamesFlowsWithPrerequisites(t *testing.T) {
	journeys := twoJourneys + "  - name: order\n    weight: 2\n    before:\n      - {name: fill, request: {method: POST, path: /cart}}\n    request: {method: POST, path: /orders}\n"
	src := strings.Replace(familyEntry, "share: 0.5", "share: 0.9", 1)
	src = strings.Replace(src, "name: demo-row-flag-cleared", "name: demo-row-flag-cleared-flows", 1)
	en, spec := familyWorld(t, src, journeys)
	f := CheckFamily(en, familyMap, spec)
	if !hasFinding(f.Findings, Error, "order (first sends POST /cart)") {
		t.Errorf("the unnamed flow with a prerequisite is listed: %v", f.Findings)
	}
}
