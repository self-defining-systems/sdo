package benchview

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// toy runs the toy plugin's collect into a fresh directory, as the bench does.
func toy(t *testing.T) string {
	t.Helper()
	out := t.TempDir()
	hook, _ := filepath.Abs("testdata/toy-hook")
	cmd := exec.Command(hook, "collect")
	cmd.Env = append(os.Environ(), "BENCH_OUT="+out, "BENCH_RUN=a-x-q1-r1-a1")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("toy collect: %v\n%s", err, b)
	}
	return out
}

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Conformance: the toy plugin's output loads with no problem and every part
// of the contract comes through.
func TestToyPluginConforms(t *testing.T) {
	dir := toy(t)
	v, probs, err := Load(dir)
	if err != nil || len(probs) != 0 || v == nil {
		t.Fatalf("load: %v %v", err, probs)
	}
	if v.Summary["incidents"].Num == nil || *v.Summary["incidents"].Num != 1 || v.Summary["auto_applied"].Bool == nil ||
		v.Summary["cause"].Text != "replicas" || v.Summary["run"].Text != "a-x-q1-r1-a1" {
		t.Fatalf("summary %+v", v.Summary)
	}
	if len(v.Events) != 2 || v.Events[1].End == nil || v.Events[1].Component != "Deployment/api" || v.Events[1].File != "notes.txt" {
		t.Fatalf("events %+v", v.Events)
	}
	if len(v.Panels) != 2 || v.Panels[0].Type != PanelTable || v.Panels[1].Type != PanelTranscript {
		t.Fatalf("panels %+v", v.Panels)
	}
	row := v.Panels[0].Rows[0]
	if row[0].Text != "i1" || row[1].Num == nil || *row[1].Num != 31 || row[2].Text != "true" || row[3].File != "notes.txt" {
		t.Fatalf("row %+v", row)
	}
	if !v.Hidden("raw/session.jsonl") || v.Hidden("notes.txt") || !v.Hidden("raw/a/b.jsonl") {
		t.Fatal("hide globs")
	}
	tr, err := LoadTranscript(dir, v, v.Panels[1].File, 100)
	if err != nil || tr.Title != "Toy session" || len(tr.Entries) != 5 || tr.Entries[0].At == nil || tr.Entries[2].Role != RoleTool || tr.More {
		t.Fatalf("transcript %+v %v", tr, err)
	}
	tr, _ = LoadTranscript(dir, v, v.Panels[1].File, 2)
	if len(tr.Entries) != 2 || !tr.More {
		t.Fatalf("limited transcript %+v", tr)
	}
}

func TestNoViewIsNoProblem(t *testing.T) {
	v, probs, err := Load(t.TempDir())
	if v != nil || probs != nil || err != nil {
		t.Fatalf("%v %v %v", v, probs, err)
	}
}

// A broken part is replaced or dropped with a problem; the rest stands.
func TestBrokenPartsAreReportedNotFatal(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "ok.txt", "x")
	write(t, dir, "../outside.txt", "x")
	if err := os.Symlink(filepath.Join(dir, "..", "outside.txt"), filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("y", 600)
	write(t, dir, "view.json", `{
	  "schema": "sdobench.view/v1",
	  "summary": {"ok": 1, "Bad Key": 2, "obj": {"a": 1}},
	  "hide": ["[bad"],
	  "events": [
	    {"at": "2026-11-11T07:31:59Z", "lane": "a", "text": "fine"},
	    {"at": "not a time", "lane": "a", "text": "dropped"},
	    {"at": "2026-11-11T07:31:59Z", "lane": "b", "text": "`+long+`", "file": "../outside.txt"}
	  ],
	  "panels": [
	    {"type": "table", "title": "ragged", "columns": ["a", "b"], "rows": [["1"]]},
	    {"type": "table", "title": "escape", "columns": ["f"], "rows": [[{"text": "x", "file": "../outside.txt"}]]},
	    {"type": "table", "title": "symlink", "columns": ["f"], "rows": [[{"text": "x", "file": "link.txt"}]]},
	    {"type": "markdown", "title": "unknown"},
	    {"type": "transcript", "title": "missing", "file": "nope.jsonl"},
	    {"type": "table", "title": "good", "columns": ["f"], "rows": [[{"text": "x", "file": "ok.txt"}]]}
	  ]
	}`)
	v, probs, err := Load(dir)
	if err != nil || v == nil {
		t.Fatal(err)
	}
	if len(v.Summary) != 1 || len(v.Events) != 2 || len(v.Panels) != 6 {
		t.Fatalf("summary %v events %d panels %d", v.Summary, len(v.Events), len(v.Panels))
	}
	if len(v.Events[1].Text) > MaxText || v.Events[1].File != "" {
		t.Fatalf("event not cut: %+v", v.Events[1])
	}
	for i, want := range []string{PanelError, PanelError, PanelError, PanelError, PanelError, PanelTable} {
		if v.Panels[i].Type != want {
			t.Errorf("panel %d (%s): %s, want %s (%s)", i, v.Panels[i].Title, v.Panels[i].Type, want, v.Panels[i].Error)
		}
	}
	text := ""
	for _, p := range probs {
		text += p.String() + "\n"
	}
	for _, want := range []string{"Bad Key", "summary.obj", "hide", "events[1]", "events[2]", "ragged", "outside", "link.txt", "markdown", "nope.jsonl"} {
		if !strings.Contains(text, want) {
			t.Errorf("no problem names %q:\n%s", want, text)
		}
	}
	// A wrong schema or a file over the limit is refused as a whole.
	write(t, dir, "view.json", `{"schema": "other/v9"}`)
	if v, probs, _ := Load(dir); v != nil || len(probs) != 1 {
		t.Fatalf("wrong schema: %v %v", v, probs)
	}
	write(t, dir, "view.json", `{"schema": "sdobench.view/v1", "summary": {"x": "`+strings.Repeat("z", MaxViewBytes)+`"}}`)
	if v, probs, _ := Load(dir); v != nil || len(probs) != 1 || !strings.Contains(probs[0].Why, "MiB") {
		t.Fatalf("too big: %v %v", v, probs)
	}
}

func TestLimitsAreEnforced(t *testing.T) {
	dir := t.TempDir()
	var ev, lanes []string
	for i := 0; i < MaxEvents+5; i++ {
		ev = append(ev, `{"at": "2026-11-11T07:31:59Z", "lane": "l`+string(rune('a'+i%8))+`", "text": "e"}`)
	}
	_ = lanes
	write(t, dir, "view.json", `{"schema": "sdobench.view/v1", "events": [`+strings.Join(ev, ",")+`]}`)
	v, probs, _ := Load(dir)
	seen := map[string]bool{}
	for _, e := range v.Events {
		seen[e.Lane] = true
	}
	if len(v.Events) > MaxEvents || len(seen) > MaxLanes || len(probs) == 0 {
		t.Fatalf("%d events in %d lanes, %d problems", len(v.Events), len(seen), len(probs))
	}
}

func TestGlobs(t *testing.T) {
	for _, tc := range []struct {
		glob, path string
		want       bool
	}{
		{"evidence/**/rollout-*.jsonl", "evidence/incidents/ab/codex/sessions/2026/rollout-1.jsonl", true},
		{"evidence/**/rollout-*.jsonl", "evidence/rollout-1.jsonl", true},
		{"evidence/**/rollout-*.jsonl", "view/rollout-1.jsonl", false},
		{"controller.log", "controller.log", true},
		{"controller.log", "x/controller.log", false},
		{"*.log", "a/b.log", false},
		{"**/*.log", "a/b.log", true},
	} {
		re, err := globRE(tc.glob)
		if err != nil || re.MatchString(tc.path) != tc.want {
			t.Errorf("%s ~ %s: want %v (%v)", tc.glob, tc.path, tc.want, err)
		}
	}
}
