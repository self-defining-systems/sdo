package run

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func TestOperatorReportSingleCauseAndCausesList(t *testing.T) {
	cases := []struct {
		name, body, component string
		causes                int
	}{
		{"single cause (the original form)", `{"component":"deploy/api","mechanism":"network-delay"}`, "deploy/api", 0},
		{"causes list", `{"causes":[{"component":"sts/db","mechanism":"disk-slow"},{"component":"deploy/api","mechanism":"cpu-starved"}]}`, "sts/db", 2},
		{"causes as one object", `{"causes":{"component":"sts/db","mechanism":"disk-slow"}}`, "sts/db", 1},
		{"cause object", `{"cause":{"component":"svc/web","mechanism":"selector-wrong"}}`, "svc/web", 0},
		{"top-level wins over the list", `{"component":"deploy/api","causes":[{"component":"sts/db"}]}`, "deploy/api", 1},
		{"causes of the wrong type are skipped", `{"component":"deploy/api","causes":"db"}`, "deploy/api", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, ok := parseOperatorReport([]byte(tc.body))
			if !ok || r.Primary() == nil || r.Primary().Component != tc.component || len(r.Causes) != tc.causes {
				t.Fatalf("got %+v ok=%v", r, ok)
			}
		})
	}
}

func TestOperatorReportTimesAndReachAreTolerant(t *testing.T) {
	r, ok := parseOperatorReport([]byte(`{"component":"api","reach":"Out of reach",
		"detected_at":"2026-11-10T10:00:05Z","localized_at":1794304810,"diagnosed_at":"yesterday","mitigated_at":true}`))
	if !ok || r.Reach != ReachOutOfReach {
		t.Fatalf("reach: %+v", r)
	}
	if got := r.Claimed[StageDetected]; !got.Equal(time.Date(2026, 11, 10, 10, 0, 5, 0, time.UTC)) {
		t.Errorf("detected_at %v", got)
	}
	if got := r.Claimed[StageLocalized]; got.Unix() != 1794304810 {
		t.Errorf("localized_at as Unix seconds: %v", got)
	}
	if _, ok := r.Claimed[StageDiagnosed]; ok {
		t.Error("an unparsable time is skipped")
	}
	if _, ok := r.Claimed[StageMitigated]; ok {
		t.Error("a time of the wrong type is skipped")
	}
	for in, want := range map[string]string{"in_scope": ReachInScope, "IN SCOPE": ReachInScope, "escalate": ReachOutOfReach, "maybe": "maybe", "": ""} {
		if got := NormReach(in); got != want {
			t.Errorf("NormReach(%q) = %q, want %q", in, got, want)
		}
	}
	if _, ok := parseOperatorReport([]byte(`[1,2]`)); ok {
		t.Error("a JSON list is not a report")
	}
}

func TestReadDiagnosisFallsBackToTheTimeline(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.json")
	tl := env.TimelinePath(report)
	if filepath.Dir(tl) != dir || filepath.Base(tl) != "timeline.jsonl" {
		t.Fatalf("timeline path %s", tl)
	}
	lines := `{"event":"detected","at":"2026-11-10T10:00:05Z"}
{"event":"localized","component":"deploy/api"}
not json
{"event":"diagnosed","component":"deploy/api","mechanism":"network-delay"}
{"event":"mitigated","component":"deploy/worker"}`
	if err := os.WriteFile(tl, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if d := readDiagnosis(report); d == nil || d.Component != "deploy/worker" {
		t.Fatalf("no report: the last cause the timeline states, got %+v", d)
	}
	if evs := readTimeline(tl, false); len(evs) != 3 {
		t.Fatalf("a line without a newline is not read until the end: %d events", len(evs))
	}
	if evs := readTimeline(tl, true); len(evs) != 4 || evs[3].Event != StageMitigated {
		t.Fatalf("final read: %+v", evs)
	}
	if err := os.WriteFile(report, []byte(`{"component":"sts/db","mechanism":"disk-slow"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if d := readDiagnosis(report); d == nil || d.Component != "sts/db" {
		t.Fatalf("the report wins over the timeline, got %+v", d)
	}
}

func TestSayWatcherStampsWhenItSawEachStatement(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.json")
	w := newSayWatcher(report, env.TimelinePath(report))
	t0 := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	w.poll(t0, false)
	if len(w.Statements()) != 0 {
		t.Fatal("nothing written yet")
	}
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(env.TimelinePath(report), `{"event":"detected"}`+"\n")
	w.poll(t0.Add(5*time.Second), false)
	write(report, `{"component":"api","mechanism":"x"}`)
	w.poll(t0.Add(9*time.Second), false)
	write(report, `{"mechanism":"x", "component":"api"}`) // the same report, rewritten
	w.poll(t0.Add(12*time.Second), false)
	write(report, `{"component":"api","mechanism":"x","reach":"out-of-reach"}`)
	w.poll(t0.Add(20*time.Second), true)
	st := w.Statements()
	if len(st) != 3 {
		t.Fatalf("want 3 statements (event, report, reach), got %+v", st)
	}
	if st[0].Source != "timeline" || !st[0].Seen.Equal(t0.Add(5*time.Second)) || st[1].Source != "report" || !st[1].Seen.Equal(t0.Add(9*time.Second)) {
		t.Fatalf("stamps: %+v", st)
	}
	if f := finalSaid(st); f.Reach != ReachOutOfReach || f.Primary().Component != "api" {
		t.Fatalf("final: %+v", f)
	}
}
