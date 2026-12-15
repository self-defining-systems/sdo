package run

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"sync"
	"time"
)

// Statement is one thing the operator said, stamped with when sdobench first
// saw it: a new version of the report file, or one timeline line. Seen is
// sdobench's clock, read about once a second during the window; it is what
// the lifecycle measures use. At and Report.Claimed are the operator's own
// times, shown next to it and never trusted.
type Statement struct {
	Seen   time.Time      `json:"seen"`
	Source string         `json:"source"` // "report" or "timeline"
	Event  string         `json:"event,omitempty"`
	At     *time.Time     `json:"at,omitempty"`
	Report OperatorReport `json:"report"`
}

// maxStatements caps what one run records (an operator that rewrites its
// report every second for an hour).
const maxStatements = 400

// sayWatcher polls the report and timeline files and keeps every new
// statement with the time it was first seen.
type sayWatcher struct {
	report, timeline string

	mu       sync.Mutex
	lastBody []byte
	lastRep  string // the last report version, as JSON, to skip rewrites that change nothing
	nEvents  int
	list     []Statement
}

func newSayWatcher(report, timeline string) *sayWatcher {
	return &sayWatcher{report: report, timeline: timeline}
}

// poll reads both files once. final also reads a last timeline line that has
// no newline yet (the operator has stopped).
func (w *sayWatcher) poll(now time.Time, final bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.report != "" {
		if b, err := os.ReadFile(w.report); err == nil && !bytes.Equal(b, w.lastBody) {
			w.lastBody = b
			if r, ok := parseOperatorReport(b); ok && !r.Empty() {
				key, _ := json.Marshal(r)
				if string(key) != w.lastRep {
					w.lastRep = string(key)
					w.add(Statement{Seen: now, Source: "report", Report: r})
				}
			}
		}
	}
	evs := readTimeline(w.timeline, final)
	for _, ev := range evs[min(w.nEvents, len(evs)):] {
		w.add(Statement{Seen: now, Source: "timeline", Event: ev.Event, At: ev.At, Report: ev.Report})
	}
	w.nEvents = max(w.nEvents, len(evs))
}

func (w *sayWatcher) add(s Statement) {
	if len(w.list) < maxStatements {
		w.list = append(w.list, s)
	}
}

// watch polls every second until ctx is done.
func (w *sayWatcher) watch(ctx context.Context) {
	w.poll(time.Now(), false)
	for sleep(ctx, time.Second) {
		w.poll(time.Now(), false)
	}
}

// Statements returns a copy of what was seen so far.
func (w *sayWatcher) Statements() []Statement {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Statement(nil), w.list...)
}

// finalSaid is what the operator says at the end: the primary cause of the
// last report version that names one (else of the last timeline line that
// does), and the last reach stated anywhere.
func finalSaid(st []Statement) OperatorReport {
	var out OperatorReport
	var fromReport bool
	for _, s := range st {
		if s.Report.Primary() != nil && (s.Source == "report" || !fromReport) {
			out.Cause, out.Causes = s.Report.Cause, s.Report.Causes
			fromReport = s.Source == "report"
		}
		if s.Report.Reach != "" {
			out.Reach = s.Report.Reach
		}
	}
	return out
}
