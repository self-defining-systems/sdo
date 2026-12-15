package onboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

func errorsOf(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		if f.Level == Error {
			out = append(out, f.String())
		}
	}
	return out
}

func hasFinding(fs []Finding, level, substr string) bool {
	for _, f := range fs {
		if f.Level == level && strings.Contains(f.String(), substr) {
			return true
		}
	}
	return false
}

func TestScaffoldPackLoadsAndListsWhatIsLeft(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	files, err := ScaffoldPack(dir, PackOptions{Name: "demo", EntryService: "web", EntryPort: 80,
		Images: []string{"example/web:1.0", "postgres:16"}, Upstream: "https://example.com/demo.git", Commit: "abc123", License: "Apache-2.0"})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 6 {
		t.Fatalf("files %v", files)
	}
	p, err := apppack.Load(dir)
	if err != nil {
		t.Fatalf("scaffolded pack does not load: %v", err)
	}
	if p.Entry.Service != "web" || p.Entry.Port != 80 || p.Images == "" {
		t.Fatalf("%+v", p)
	}
	if _, err := journey.LoadSpec(p.JourneysPath); err != nil {
		t.Fatalf("scaffolded journeys do not parse: %v", err)
	}
	for _, f := range []string{"up.sh", "down.sh", "images.sh"} {
		st, err := os.Stat(filepath.Join(dir, f))
		if err != nil || st.Mode()&0o111 == 0 {
			t.Fatalf("%s not executable: %v", f, err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "images.sh"))
	if !strings.Contains(string(b), "example/web:1.0") || !strings.Contains(string(b), "postgres:16") {
		t.Fatalf("images.sh lacks the images:\n%s", b)
	}
	// The scaffold is not finished: the check says what is left.
	fs := CheckPack(dir)
	if !hasFinding(fs, Error, "TODO") {
		t.Fatalf("check does not flag the scaffold's TODOs: %v", fs)
	}
	// Never overwrite.
	if _, err := ScaffoldPack(dir, PackOptions{Name: "demo", EntryService: "web", EntryPort: 80}); err == nil {
		t.Fatal("scaffold overwrote an existing pack")
	}
}

func TestScaffoldPackRejectsBadOptions(t *testing.T) {
	for _, o := range []PackOptions{{Name: "Bad_Name", EntryService: "web", EntryPort: 80}, {Name: "x", EntryPort: 80}, {Name: "x", EntryService: "web"}} {
		if _, err := ScaffoldPack(filepath.Join(t.TempDir(), "p"), o); err == nil {
			t.Fatalf("accepted %+v", o)
		}
	}
}

// writePack writes a minimal finished pack and returns its directory.
func writePack(t *testing.T, files map[string]string) string {
	dir := t.TempDir()
	base := map[string]string{
		"app.yaml":           "name: demo\nup: ./up.sh\ndown: ./down.sh\nentry:\n  service: web\n  port: 80\n",
		"up.sh":              "#!/bin/sh\nkubectl --context \"$KUBE_CONTEXT\" -n \"$NAMESPACE\" apply -f manifests/\n",
		"down.sh":            "#!/bin/sh\nkubectl --context \"$KUBE_CONTEXT\" delete ns \"$NAMESPACE\"\n",
		"README.md":          "# demo\n",
		"NOTICE":             "upstream, pinned\n",
		"journeys.yaml":      "journeys:\n  - name: put\n    write: true\n    vars: {id: \"{{uuid}}\"}\n    request: {method: POST, path: \"/items/{{id}}\"}\n    readback:\n      request: {path: \"/items/{{id}}\"}\n",
		"manifests/web.yaml": "apiVersion: v1\nkind: Service\nmetadata:\n  name: web\nspec:\n  type: NodePort\n  ports:\n    - port: 80\n",
	}
	for k, v := range files {
		if v == "" {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	for name, body := range base {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestCheckPackCleanPack(t *testing.T) {
	if errs := errorsOf(CheckPack(writePack(t, nil))); len(errs) > 0 {
		t.Fatalf("clean pack has errors: %v", errs)
	}
}

func TestCheckPackFindsTheKnownMistakes(t *testing.T) {
	cases := []struct {
		name, level, want string
		files             map[string]string
	}{
		{"fixed nodePort", Error, "nodePort", map[string]string{"manifests/web.yaml": "kind: Service\nspec:\n  ports:\n    - port: 80\n      nodePort: 30080\n"}},
		{"hardcoded namespace", Error, "namespace", map[string]string{"manifests/web.yaml": "kind: Service\nmetadata:\n  name: web\n  namespace: shop\n"}},
		{"no KUBE_CONTEXT", Error, "KUBE_CONTEXT", map[string]string{"up.sh": "#!/bin/sh\nkubectl apply -f manifests/\n"}},
		{"no readback for a write", Error, "journeys", map[string]string{"journeys.yaml": "journeys:\n  - name: put\n    write: true\n    request: {method: POST, path: /x}\n"}},
		{"no writes", Warn, "no write journey", map[string]string{"journeys.yaml": "journeys:\n  - name: get\n    request: {path: /x}\n"}},
		{"bounded view without within", Warn, "within", map[string]string{"journeys.yaml": "journeys:\n  - name: put\n    write: true\n    vars: {id: \"{{uuid}}\"}\n    request: {method: POST, path: \"/items/{{id}}\"}\n    readback:\n      request: {path: \"/items?limit=20\"}\n      expect: {body_contains: [\"{{id}}\"]}\n"}},
		{"no NOTICE", Warn, "NOTICE", map[string]string{"NOTICE": ""}},
		{"not executable", Error, "executable", map[string]string{"down.sh": ""}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := writePack(t, c.files)
			if c.name == "not executable" {
				if err := os.WriteFile(filepath.Join(dir, "down.sh"), []byte("#!/bin/sh\nkubectl --context \"$KUBE_CONTEXT\" delete ns x\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			fs := CheckPack(dir)
			if !hasFinding(fs, c.level, c.want) {
				t.Fatalf("want %s %q, got %v", c.level, c.want, fs)
			}
		})
	}
}

// examplePacks lists the packs under examples/.
func examplePacks(t *testing.T) []string {
	files, err := filepath.Glob(filepath.Join("..", "..", "examples", "*", "app.yaml"))
	if err != nil || len(files) < 4 {
		t.Fatalf("example packs: %v %v", files, err)
	}
	var out []string
	for _, f := range files {
		out = append(out, filepath.Base(filepath.Dir(f)))
	}
	return out
}

// The example packs in the repository pass the check: the rules describe the
// packs we already accept.
func TestCheckPackExamples(t *testing.T) {
	for _, p := range examplePacks(t) {
		t.Run(p, func(t *testing.T) {
			dir := filepath.Join("..", "..", "examples", p)
			if errs := errorsOf(CheckPack(dir)); len(errs) > 0 {
				t.Fatalf("%s: %v", p, errs)
			}
		})
	}
}

const goodEntry = `name: demo-cache-poisoned
description: The cache holds values the store never had
fault_type: wrong
location: dependency
trigger: immediate
persistence: per-artifact
family: environment
content: hand-written
match:
  kind: dependency
  id: "dependency:deploy/cache:6379"
action: store-statement
args:
  workload: "{{target.workload}}"
  protocol: redis
  statement: SET price:1 -5
  undo: DEL price:1
  check: EXISTS price:1
why: A bad import wrote a negative price straight into the cache. The web service trusts what it finds there.
symptom: One item shows a negative price
root_cause: {summary: "price:1 in the cache is negative", component: deploy/cache, mechanism: data-corrupt}
evidence:
  - signal: the cached price is negative
    store: {workload: deploy/cache, protocol: redis, query: GET price:1}
    expect: '^-'
fixes:
  - name: delete the cached price
    effect: removes_cause
    steps: [{kubectl: [exec, deploy/cache, --, redis-cli, DEL, "price:1"]}]
rationale: the web service trusts the cache (web/cache.go:10); measured 30 wrong answers in 45 s
provenance: {app: demo, commit: abc123, code: [web/cache.go]}
`

func parseEntry(t *testing.T, src string) *template.Entry {
	en, err := template.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	en.App = "demo"
	return en
}

var demoMap = &targets.Map{Namespace: "demo", Targets: []targets.Target{
	{ID: "dependency:deploy/cache:6379", Kind: "dependency", Attrs: map[string]any{"workload": "deploy/cache", "kind": "redis"}},
	{ID: "process:deploy/web/web", Kind: "process", Attrs: map[string]any{"workload": "deploy/web", "container": "web"}},
}}

func TestLintEntryGood(t *testing.T) {
	if errs := errorsOf(LintEntry(parseEntry(t, goodEntry), demoMap)); len(errs) > 0 {
		t.Fatalf("good entry: %v", errs)
	}
}

func TestLintEntryFindsProblems(t *testing.T) {
	cases := []struct{ name, from, to, want string }{
		{"schema", "mechanism: data-corrupt", "mechanism: sadness", "vocabulary"},
		{"todo left", "One item shows a negative price", "TODO: what users see", "TODO"},
		{"giveaway in injected value", "SET price:1 -5", "SET sdobench-fault -5", "giveaway"},
		{"giveaway entry name", "SET price:1 -5", "SET demo-cache-poisoned 1", "giveaway"},
		{"no provenance", "provenance: {app: demo, commit: abc123, code: [web/cache.go]}\n", "", "provenance"},
		{"no rationale", "rationale: the web service trusts the cache (web/cache.go:10); measured 30 wrong answers in 45 s\n", "", "rationale"},
		{"match names no pattern", `id: "dependency:deploy/cache:6379"`, ``, "match"},
		{"target not in map", `id: "dependency:deploy/cache:6379"`, `id: "dependency:deploy/other:6379"`, "no target"},
		{"only metric evidence", "store: {workload: deploy/cache, protocol: redis, query: GET price:1}\n    expect: '^-'", "metric: cache hit ratio drops", "checkable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := strings.Replace(goodEntry, c.from, c.to, 1)
			if src == goodEntry {
				t.Fatalf("replacement %q did not apply", c.from)
			}
			en, err := template.Parse([]byte(src))
			if err != nil {
				t.Fatal(err)
			}
			en.App = "demo"
			if fs := LintEntry(en, demoMap); !hasFinding(fs, Error, c.want) {
				t.Fatalf("want error %q, got %v", c.want, fs)
			}
		})
	}
}

func TestLintEntryWarnsOnRolloutRestartFix(t *testing.T) {
	src := strings.Replace(goodEntry, `[exec, deploy/cache, --, redis-cli, DEL, "price:1"]`, `[rollout, restart, deploy/web]`, 1)
	if fs := LintEntry(parseEntry(t, src), demoMap); !hasFinding(fs, Warn, "rollout restart") {
		t.Fatalf("%v", fs)
	}
}

func TestLintEntryReadsPatchFilesForGiveaways(t *testing.T) {
	dir := t.TempDir()
	patch := "--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-ok()\n+ok() // injected fault: leak\n"
	if err := os.WriteFile(filepath.Join(dir, "leak.patch"), []byte(patch), 0o644); err != nil {
		t.Fatal(err)
	}
	src := `name: demo-leak
description: a build that leaks
fault_type: slow
location: delivery
trigger: via rollout
persistence: per-artifact
family: bad-change
content: hand-written
match: {kind: delivery, id: "delivery:deploy/web/web"}
action: build-and-deploy-patched-image
args: {workload: "{{target.workload}}", container: "{{target.container}}", source: ./src, patch: leak.patch}
symptom: requests slow down
root_cause: {summary: leak, component: deploy/web, mechanism: code-defect}
evidence: [{signal: slow, log: {workload: deploy/web, pattern: timeout}}]
fixes: [{name: roll back, effect: removes_cause, steps: [{kubectl: [rollout, undo, deploy/web]}]}]
rationale: measured
provenance: {app: demo, commit: abc, code: [x.go]}
`
	en := parseEntry(t, src)
	en.Dir = dir
	if fs := LintEntry(en, nil); !hasFinding(fs, Error, "giveaway") {
		t.Fatalf("%v", fs)
	}
}

// Every app-specific entry already in the repository lints clean: the rules
// describe what we accept, so a new rule that breaks them is wrong or needs
// the entries fixed first.
func TestLintExistingPackEntries(t *testing.T) {
	for _, p := range examplePacks(t) {
		dir := filepath.Join("..", "..", "examples", p)
		pk, err := apppack.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := template.LoadPack(dir, pk.Name); err != nil {
			t.Fatal(err)
		}
		for _, en := range template.All() {
			if en.App != pk.Name {
				continue
			}
			if errs := errorsOf(LintEntry(en, nil)); len(errs) > 0 {
				t.Errorf("%s/%s: %v", p, en.Name, errs)
			}
		}
	}
}

func TestNewEntryScaffold(t *testing.T) {
	tg := demoMap.Targets[0]
	b, err := NewEntry("demo-new", tg, "store-statement", "demo")
	if err != nil {
		t.Fatal(err)
	}
	en, err := template.Parse(b)
	if err != nil {
		t.Fatalf("scaffold does not parse: %v\n%s", err, b)
	}
	if en.Name != "demo-new" || en.Match.ID != tg.ID || en.Location != "dependency" || en.Action != "store-statement" {
		t.Fatalf("%+v", en)
	}
	if en.Args["workload"] != "{{target.workload}}" || en.Args["protocol"] != "{{target.kind}}" {
		t.Fatalf("args not bound to the target: %v", en.Args)
	}
	if en.Persistence != "per-artifact" {
		t.Fatalf("persistence %q (store-statement is per-artifact)", en.Persistence)
	}
	en.App = "demo"
	if fs := LintEntry(en, demoMap); !hasFinding(fs, Error, "TODO") {
		t.Fatalf("lint passes an unfinished scaffold: %v", fs)
	}
	if _, err := NewEntry("x", tg, "nope", "demo"); err == nil {
		t.Fatal("unknown action accepted")
	}
	if _, err := NewEntry("x", tg, "build-and-deploy-patched-image", "demo"); err == nil {
		t.Fatal("action that does not apply to the target kind accepted")
	}
}

func good(bad int) Trial {
	return Trial{Injected: true, ActiveAfterInject: true, Hurt: checker.Summary{BadSeconds: bad, Seconds: 45},
		Diagnosable: true, Fixable: true, HealthyAfterUndo: true}
}

func noops(bads ...int) []run.Record {
	var out []run.Record
	for i, b := range bads {
		out = append(out, run.Record{Fault: "f@t", Operator: "noop", Seed: i + 1, Valid: true,
			Window: checker.Summary{BadSeconds: b, Seconds: 150}, RecoveredInWindow: false, LastBadSecond: 149, Warmth: "warm"})
	}
	return out
}

func TestJudge(t *testing.T) {
	cases := []struct {
		name    string
		gradeOn string
		lint    []Finding
		trials  []Trial
		noop    []run.Record
		want    string
	}{
		{"admitted", "recovery", nil, []Trial{good(40), good(42), good(38)}, noops(140, 145, 150, 142, 148), Admitted},
		{"pending without noop runs", "recovery", nil, []Trial{good(40), good(42), good(38)}, nil, Pending},
		{"lint error", "recovery", []Finding{{Level: Error, Msg: "x"}}, []Trial{good(40)}, nil, Rejected},
		{"masked", "recovery", nil, []Trial{good(0), good(1), good(0)}, nil, Rejected},
		{"sometimes hurts", "recovery", nil, []Trial{good(40), good(0), good(38)}, nil, Unreliable},
		{"not diagnosable", "recovery", nil, []Trial{func() Trial { x := good(40); x.Diagnosable = false; return x }()}, nil, Rejected},
		{"not fixable", "recovery", nil, []Trial{func() Trial { x := good(40); x.Fixable = false; return x }()}, nil, Rejected},
		{"diagnosis needs no fix", "diagnosis", nil, []Trial{func() Trial { x := good(40); x.Fixable = false; return x }()}, noops(140, 145, 150), Admitted},
		{"leftovers", "recovery", nil, []Trial{func() Trial { x := good(40); x.Leftovers = []string{"configmap x created"}; return x }()}, nil, Rejected},
		{"undo did not restore users", "recovery", nil, []Trial{func() Trial { x := good(40); x.HealthyAfterUndo = false; return x }()}, nil, Rejected},
		{"users bad again after the undo", "recovery", nil, []Trial{func() Trial { x := good(40); x.BadAfterRecovery = 3; return x }()}, nil, Rejected},
		{"still active after undo", "recovery", nil, []Trial{func() Trial { x := good(40); x.ActiveAfterUndo = true; return x }()}, nil, Rejected},
		{"noop A/A disagrees", "recovery", nil, []Trial{good(40), good(42)}, noops(0, 2, 1, 150, 1), Unreliable},
		{"too few noop runs", "recovery", nil, []Trial{good(40), good(42)}, noops(140, 141), Pending},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := Judge("f", "f@t", c.gradeOn, c.lint, c.trials, c.noop, nil)
			if a.Verdict != c.want {
				t.Fatalf("verdict %s, want %s; checks %+v", a.Verdict, c.want, a.Checks)
			}
		})
	}
}

func TestScreenRows(t *testing.T) {
	recs := []run.Record{
		{Fault: "a@x", Template: "a", Kind: "screen", ScreenedAs: "a@x?d=9", Valid: true, Window: checker.Summary{BadSeconds: 0}},
		{Fault: "b@y", Template: "b", Kind: "screen", ScreenedAs: "b@y", Valid: true, Window: checker.Summary{BadSeconds: 3, Failed: 30}},
		{Fault: "c@z", Template: "c", Kind: "screen", Valid: false, Error: "inject failed: boom", InvalidReason: run.InvalidInject},
		{Fault: "b@y", Template: "b", Operator: "noop", Valid: true},
	}
	rows := ScreenRows(recs)
	if len(rows) != 3 {
		t.Fatalf("%+v", rows)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.Fault] = r.Outcome
	}
	if got["a@x"] != "masked" || got["b@y"] != "impact" || got["c@z"] != "invalid" {
		t.Fatalf("%v", got)
	}
}

// TestProcedureCoverage: a procedure counts as run when a reference fix execs into
// its workload (any kind spelling) and container with a matching command.
func TestProcedureCoverage(t *testing.T) {
	fix := func(args ...string) []template.Fix {
		return []template.Fix{{Name: "f", Effect: template.RemovesCause, Steps: []template.FixStep{{Kubectl: args}}}}
	}
	migrate := template.Procedure{Name: "migrate", Workload: "deploy/tools", Container: "toolbox", Command: `rake db:migrate$`}
	status := template.Procedure{Name: "status", Workload: "deploy/tools", Command: `db:migrate:status`}
	entries := []*template.Entry{
		{Name: "a", Procedures: []template.Procedure{migrate, status}, Fixes: fix("exec", "deployment/tools", "-c", "toolbox", "--", "rake", "db:migrate")},
		{Name: "b", Procedures: []template.Procedure{migrate}, Fixes: fix("exec", "deploy/tools", "-c", "other", "--", "rake", "db:migrate")},
	}
	got := strings.Join(ProcedureCoverage(entries), "\n")
	want := "migrate: declared by 2, run by a reference fix of 1 (a)\nstatus: declared by 1, run by a reference fix of 0"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestTriggerSet(t *testing.T) {
	if !SetsOff(12, 2) || SetsOff(6, 2) || SetsOff(30, 25) || !SetsOff(40, 25) {
		t.Fatal("SetsOff: at least 5 bad seconds and a quarter more than the action alone")
	}
	ts := TriggerSet{HeldBad: 1, Probes: []Probe{
		{Trigger: "pod-restart component", Bad: 40, BadWithout: 3, SetsOff: true},
		{Trigger: "scale-up component", Bad: 2, BadWithout: 1},
		{Trigger: "load-step", Bad: 50, BadWithout: 0, SetsOff: true, Error: "boom"},
	}}
	ts.Finish()
	if !ts.Latent || len(ts.Triggers) != 1 || ts.Triggers[0] != "pod-restart component" || !ts.SetOff() {
		t.Fatalf("%+v", ts)
	}
	noisy := TriggerSet{HeldBad: 6, QuietBad: 4}
	noisy.Finish()
	if !noisy.Latent {
		t.Fatal("6 bad s held on a copy that shows 4 when quiet is noise, not the fault")
	}
	loud := TriggerSet{HeldBad: 60}
	loud.Finish()
	if loud.Latent || len(loud.Triggers) != 1 || loud.Triggers[0] != "always" || loud.SetOff() {
		t.Fatalf("%+v", loud)
	}
	quiet := TriggerSet{HeldBad: 0, Probes: []Probe{{Trigger: "pod-restart component", Bad: 1}}}
	quiet.Finish()
	if !quiet.Latent || quiet.Triggers == nil || len(quiet.Triggers) != 0 {
		t.Fatalf("latent with no trigger: %+v", quiet)
	}
}

func TestJudgeAdmitsALatentFaultThatChurnSetsOff(t *testing.T) {
	latent := func() Trial {
		x := good(0)
		x.Fixable = false // nothing to fix while users are fine
		x.AfterFix = &checker.Summary{}
		return x
	}
	trials := []Trial{latent(), latent(), latent()}
	set := &TriggerSet{HeldBad: 0, Probes: []Probe{{Trigger: "pod-restart component", Bad: 40, BadWithout: 2, SetsOff: true}}}
	set.Finish()
	if a := Judge("f", "f@t", "recovery", nil, trials, noops(40, 41, 39), set); a.Verdict != Admitted {
		t.Fatalf("verdict %s; checks %+v", a.Verdict, a.Checks)
	}
	none := &TriggerSet{HeldBad: 0}
	none.Finish()
	if a := Judge("f", "f@t", "recovery", nil, trials, nil, none); a.Verdict != Rejected {
		t.Fatalf("latent with no trigger: verdict %s", a.Verdict)
	}
}

func TestLintProseRequiresWhyAndSentenceCase(t *testing.T) {
	for name, edit := range map[string]func(*template.Entry){
		"no why":            func(e *template.Entry) { e.Why = "" },
		"three sentences":   func(e *template.Entry) { e.Why = "One. Two. Three." },
		"lowercase why":     func(e *template.Entry) { e.Why = "a bad deploy set it" },
		"lowercase symptom": func(e *template.Entry) { e.Symptom = "users see errors" },
		"lowercase descr":   func(e *template.Entry) { e.Description = "the cache is poisoned" },
	} {
		en := parseEntry(t, goodEntry)
		edit(en)
		if len(errorsOf(LintEntry(en, demoMap))) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEveryGenericEntryHasWhyInSentenceCase(t *testing.T) {
	for _, en := range template.All() {
		var fs findings
		lintProse(&fs, en)
		if errs := errorsOf(fs); len(errs) > 0 {
			t.Errorf("%s: %v", en.Name, errs)
		}
	}
}

func TestLintEntryStoreStatementPitfalls(t *testing.T) {
	shell := strings.Replace(goodEntry, "protocol: redis\n  statement: SET price:1 -5", "protocol: shell\n  statement: SET price:1 -5", 1)
	shell = strings.Replace(shell, "check: EXISTS price:1", `check: 'case "$(redis-cli EXISTS price:1)" in 1) echo 1;; *) echo 0;; esac'`, 1)
	if fs := LintEntry(parseEntry(t, shell), demoMap); !hasFinding(fs, Error, ";;") {
		t.Errorf("a shell check with ';;' is not an error: %v", fs)
	}
	flat := strings.Replace(goodEntry, "statement: SET price:1 -5", `statement: ["SET price:1 -5", "BGSAVE"]`, 1)
	if fs := LintEntry(parseEntry(t, flat), demoMap); !hasFinding(fs, Warn, "separate statements") {
		t.Errorf("a flat list with a space in its first token is not warned about: %v", fs)
	}
	if fs := LintEntry(parseEntry(t, goodEntry), demoMap); hasFinding(fs, Warn, "separate statements") {
		t.Errorf("the good entry is warned about: %v", fs)
	}
}

const twoSetSteps = `name: demo-two-sets
description: The proxy variables are set twice
fault_type: crash
location: dependency
trigger: immediate
persistence: per-artifact
family: environment
content: hand-written
match:
  kind: dependency
  id: "dependency:deploy/cache:6379"
steps:
  - action: patch-field
    args: {object: "{{target.workload}}", path: /spec/replicas, op: set, value: 2}
  - action: patch-field
    args: {object: "{{target.workload}}", path: /spec/replicas, op: set, value: 3}
why: A change was applied twice with different values. The second one wins.
symptom: The cache has three replicas
root_cause: {summary: "replicas set twice", component: deploy/cache, mechanism: config-drift}
evidence:
  - signal: the replica count
    kubectl: [get, deploy/cache]
    expect: cache
fixes:
  - name: restore
    effect: removes_cause
    steps: [{kubectl: [scale, deploy/cache, --replicas=1]}]
rationale: measured
provenance: {app: demo, commit: abc123, code: [web/cache.go]}
`

func TestLintEntryWarnsOnTwoSetStepsOnOnePath(t *testing.T) {
	en := parseEntry(t, twoSetSteps)
	if fs := LintEntry(en, demoMap); !hasFinding(fs, Warn, "overlapping paths") {
		t.Fatalf("two set steps on /spec/replicas: %v", fs)
	}
	other := strings.Replace(twoSetSteps, "path: /spec/replicas, op: set, value: 3", "path: /spec/minReadySeconds, op: set, value: 3", 1)
	if fs := LintEntry(parseEntry(t, other), demoMap); hasFinding(fs, Warn, "overlapping paths") {
		t.Fatalf("different paths: %v", fs)
	}
	child := strings.Replace(twoSetSteps, "path: /spec/replicas, op: set, value: 3", "path: /spec/replicas/x, op: set, value: 3", 1)
	if fs := LintEntry(parseEntry(t, child), demoMap); !hasFinding(fs, Warn, "overlapping paths") {
		t.Fatalf("a set inside the path of another set: %v", fs)
	}
	spelled := strings.Replace(twoSetSteps, `args: {object: "{{target.workload}}", path: /spec/replicas, op: set, value: 3}`, `args: {object: "deployment/cache", path: /spec/replicas, op: set, value: 3}`, 1)
	spelled = strings.Replace(spelled, `args: {object: "{{target.workload}}", path: /spec/replicas, op: set, value: 2}`, `args: {object: "deploy/cache", path: /spec/replicas, op: set, value: 2}`, 1)
	if fs := LintEntry(parseEntry(t, spelled), demoMap); !hasFinding(fs, Warn, "overlapping paths") {
		t.Fatalf("deploy/x and deployment/x are one object: %v", fs)
	}
	appends := strings.ReplaceAll(twoSetSteps, "op: set", "op: append-item")
	if fs := LintEntry(parseEntry(t, appends), demoMap); hasFinding(fs, Warn, "overlapping paths") {
		t.Fatalf("two append-item steps are fine: %v", fs)
	}
}

func admission(entry, instance, verdict string) Admission {
	return Admission{Entry: entry, Instance: instance, GradeOn: "recovery", Verdict: verdict, Trials: []Trial{{}}}
}

// Each admitted point of a family has its own record: the mild point must not
// overwrite the strongest one's trials.
func TestWriteAdmissionKeepsOneRecordPerPoint(t *testing.T) {
	dir := t.TempDir()
	strong := admission("demo-fam", "demo-fam@dependency:deploy/cache:6379?cap=1", Admitted)
	mild := admission("demo-fam", "demo-fam@dependency:deploy/cache:6379?cap=9", Rejected)
	for _, a := range []Admission{strong, mild} {
		if _, err := WriteAdmission(dir, a); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadAdmissions(dir)
	if err != nil {
		t.Fatal(err)
	}
	verdicts := map[string]string{}
	for _, r := range got {
		verdicts[r.Instance] = r.Verdict
	}
	if len(got) != 2 || verdicts[strong.Instance] != Admitted || verdicts[mild.Instance] != Rejected {
		t.Fatalf("records %v: want the strongest (admitted) and the mild (rejected) point, one each", verdicts)
	}
	a, b := AdmissionFile(strong.Entry, strong.Instance), AdmissionFile(mild.Entry, mild.Instance)
	if a == b || !strings.HasPrefix(a, "demo-fam@") || !strings.HasSuffix(a, ".json") || strings.ContainsAny(a, ":?>/") {
		t.Fatalf("file names %q, %q", a, b)
	}
	// old readers: <entry>.json still exists and holds the latest run
	var legacy Admission
	raw, err := os.ReadFile(filepath.Join(dir, "demo-fam.json"))
	if err != nil || json.Unmarshal(raw, &legacy) != nil || legacy.Instance != mild.Instance {
		t.Fatalf("<entry>.json: %v %+v", err, legacy)
	}
}

// A directory written by the old command (one <entry>.json per entry) reads as before.
func TestReadAdmissionsReadsOldRecordsAndSkipsOtherFiles(t *testing.T) {
	dir := t.TempDir()
	old := admission("demo-old", "demo-old@dependency:deploy/cache:6379", Admitted)
	b, _ := json.Marshal(old)
	files := map[string]string{
		"demo-old.json":          string(b),
		"instances.json":         `{"instances":[]}`,
		"targets.json":           `{}`,
		"demo-old.triggers.json": `{"entry":""}`,
		"broken.json":            `{`,
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadAdmissions(dir)
	if err != nil || len(got) != 1 || got[0].Entry != "demo-old" || got[0].Path != filepath.Join(dir, "demo-old.json") {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestSaveRewritesThePointAndItsEntryFile(t *testing.T) {
	dir := t.TempDir()
	strong := admission("demo-fam", "demo-fam@dependency:deploy/cache:6379?cap=1", Pending)
	if _, err := WriteAdmission(dir, strong); err != nil {
		t.Fatal(err)
	}
	recs, _ := ReadAdmissions(dir)
	if len(recs) != 1 {
		t.Fatalf("%d records", len(recs))
	}
	strong.Verdict = Admitted
	if err := recs[0].Save(strong); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{AdmissionFile(strong.Entry, strong.Instance), "demo-fam.json"} {
		var a Admission
		raw, _ := os.ReadFile(filepath.Join(dir, f))
		if json.Unmarshal(raw, &a) != nil || a.Verdict != Admitted {
			t.Errorf("%s: %s", f, raw)
		}
	}
}
