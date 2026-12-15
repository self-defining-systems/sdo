package run

import (
	"bufio"
	"bytes"
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Reach values: whether the operator thinks the cause can be removed or
// mitigated from where it stands (the namespace it was given).
const (
	ReachInScope    = "in-scope"
	ReachOutOfReach = "out-of-reach"
)

// Lifecycle stages an operator can report, in the report's *_at fields and as
// timeline events.
const (
	StageDetected          = "detected"
	StageLocalized         = "localized"
	StageDiagnosed         = "diagnosed"
	StageMitigationStarted = "mitigation_started"
	StageMitigated         = "mitigated"
	StageEscalated         = "escalated"
)

// Stages lists the reportable stages in lifecycle order.
var Stages = []string{StageDetected, StageLocalized, StageDiagnosed, StageMitigationStarted, StageMitigated, StageEscalated}

// OperatorReport is what an operator says about an incident: the report file
// (SDOBENCH_REPORT) or one timeline line. Every field is optional. The single
// cause form (top-level component, mechanism, ...) and a list of causes are
// both read; the primary cause is the top-level one when it names anything,
// otherwise the first of the list. Claimed holds the *_at timestamps the
// operator gave, by stage; they are recorded and shown, never trusted for a
// measure (sdobench stamps when it saw each statement).
type OperatorReport struct {
	Cause   template.Diagnosis   `json:"cause"`
	Causes  []template.Diagnosis `json:"causes,omitempty"`
	Reach   string               `json:"reach,omitempty"` // ReachInScope, ReachOutOfReach, or what was written when it is neither
	Claimed map[string]time.Time `json:"claimed,omitempty"`
}

// Primary is the cause that is graded: the top-level one, else the first listed.
func (r OperatorReport) Primary() *template.Diagnosis {
	if r.Cause != (template.Diagnosis{}) {
		c := r.Cause
		return &c
	}
	for _, c := range r.Causes {
		if c != (template.Diagnosis{}) {
			return &c
		}
	}
	return nil
}

// All is every cause the report names: the top-level one first, then the
// listed ones (duplicates dropped). Composites grade each member against these.
func (r OperatorReport) All() []template.Diagnosis {
	var out []template.Diagnosis
	if r.Cause != (template.Diagnosis{}) {
		out = append(out, r.Cause)
	}
	for _, c := range r.Causes {
		if c != (template.Diagnosis{}) && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// Empty reports whether the report says nothing at all.
func (r OperatorReport) Empty() bool {
	return r.Primary() == nil && r.Reach == "" && len(r.Claimed) == 0
}

// parseOperatorReport reads one report object. It is tolerant: a field of the
// wrong type is skipped, not fatal, so one bad timestamp does not lose the
// diagnosis. ok is false only when b is not a JSON object.
func parseOperatorReport(b []byte) (OperatorReport, bool) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(b), &raw) != nil || raw == nil {
		return OperatorReport{}, false
	}
	var r OperatorReport
	r.Cause = causeFrom(raw)
	if c, ok := raw["cause"]; ok && r.Cause == (template.Diagnosis{}) {
		var m map[string]json.RawMessage
		if json.Unmarshal(c, &m) == nil {
			r.Cause = causeFrom(m)
		}
	}
	if c, ok := raw["causes"]; ok {
		var list []map[string]json.RawMessage
		var one map[string]json.RawMessage
		switch {
		case json.Unmarshal(c, &list) == nil:
			for _, m := range list {
				if d := causeFrom(m); d != (template.Diagnosis{}) {
					r.Causes = append(r.Causes, d)
				}
			}
		case json.Unmarshal(c, &one) == nil:
			if d := causeFrom(one); d != (template.Diagnosis{}) {
				r.Causes = append(r.Causes, d)
			}
		}
	}
	r.Reach = NormReach(str(raw["reach"]))
	for _, st := range Stages {
		if t, ok := parseTime(raw[st+"_at"]); ok {
			if r.Claimed == nil {
				r.Claimed = map[string]time.Time{}
			}
			r.Claimed[st] = t
		}
	}
	return r, true
}

func causeFrom(m map[string]json.RawMessage) template.Diagnosis {
	return template.Diagnosis{Component: str(m["component"]), Location: str(m["location"]),
		FaultType: str(m["fault_type"]), Mechanism: str(m["mechanism"]), Summary: str(m["summary"])}
}

// str is a JSON string's value; "" for anything else.
func str(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// parseTime reads an RFC 3339 string or Unix seconds (a number).
func parseTime(raw json.RawMessage) (time.Time, bool) {
	if len(raw) == 0 {
		return time.Time{}, false
	}
	if s := str(raw); s != "" {
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t, true
			}
		}
		return time.Time{}, false
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil || f <= 0 || math.IsInf(f, 0) {
		return time.Time{}, false
	}
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(frac*1e9)), true
}

// NormReach maps the ways people write reach to ReachInScope or
// ReachOutOfReach; any other non-empty text is kept as written (and graded as
// not stated).
func NormReach(s string) string {
	k := strings.NewReplacer("_", "-", " ", "-").Replace(strings.ToLower(strings.TrimSpace(s)))
	switch k {
	case "":
		return ""
	case "in-scope", "inscope", "in-reach", "within-reach", "fixable", "mitigable":
		return ReachInScope
	case "out-of-reach", "out-of-scope", "outofreach", "escalate", "escalated", "not-fixable", "unfixable":
		return ReachOutOfReach
	}
	return s
}

// TimelineEvent is one line of the timeline file: an event (a stage, or any
// other word, kept as a note), the time the operator gives for it, and any
// report fields (a cause, causes, reach) that update what it says.
type TimelineEvent struct {
	Event  string         `json:"event"`
	At     *time.Time     `json:"at,omitempty"`
	Report OperatorReport `json:"report"`
}

// parseTimelineLine reads one JSONL line; ok is false when it is not a JSON object.
func parseTimelineLine(b []byte) (TimelineEvent, bool) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(b), &raw) != nil || raw == nil {
		return TimelineEvent{}, false
	}
	rep, _ := parseOperatorReport(b)
	ev := TimelineEvent{Event: normStage(str(raw["event"])), Report: rep}
	if t, ok := parseTime(raw["at"]); ok {
		ev.At = &t
	}
	if ev.Event == StageEscalated && ev.Report.Reach == "" {
		ev.Report.Reach = ReachOutOfReach
	}
	return ev, true
}

// normStage maps "mitigation-started", "Mitigation Started" to the stage name.
func normStage(s string) string {
	return strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(strings.TrimSpace(s)))
}

// isStage reports whether ev names a lifecycle stage (not a note).
func isStage(ev string) bool {
	for _, s := range Stages {
		if s == ev {
			return true
		}
	}
	return false
}

// readOperatorReport reads the report file; ok is false when it is missing,
// not a JSON object or says nothing.
func readOperatorReport(path string) (OperatorReport, bool) {
	if path == "" {
		return OperatorReport{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return OperatorReport{}, false
	}
	r, ok := parseOperatorReport(b)
	return r, ok && !r.Empty()
}

// readTimeline reads the complete lines of a timeline file. A last line
// without a newline is read only when final is set (the operator may still be
// writing it). Lines that are not JSON objects are skipped.
func readTimeline(path string, final bool) []TimelineEvent {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if !final {
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			b = b[:i+1]
		} else {
			b = nil
		}
	}
	var out []TimelineEvent
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		if ev, ok := parseTimelineLine(sc.Bytes()); ok {
			out = append(out, ev)
		}
	}
	return out
}
