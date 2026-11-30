package journeycheck

import (
	"fmt"
	"strings"

	"sdo.dev/operator/memory/appmap"
	"sdo.dev/operator/sdk/traffic"
)

// Coverage gaps: what real users exercise on a journey that none of its
// probes exercises. Each is read from the declared steps and the map (no
// request is sent), so it shows in a --plan run. A gap is red until the probes
// cover it or the map records why under `reasons:` with the gap as the item
// and the journey ID as the subject; then it is a note in the journey's line.
const (
	// GapRealData: the journey's path holds users' data, but its probes read
	// only their own fixtures, so a fault confined to users' records (one
	// lost, read-only, renamed or rewritten) is invisible.
	GapRealData = appmap.ItemRealData
)

// gapRule says what a journey's probes lack ("" when nothing): ops are the
// journey's operations, covered their probed scenarios' coverage.
type gapRule struct {
	item  string
	judge func(m appmap.Map, ops []appmap.Operation, covered []traffic.ScenarioCoverage) string
}

var gapRules = []gapRule{{GapRealData, realDataGap}}

// realDataGap requires, of a journey whose path lists a component that holds
// data, one probe step that reads a record users made.
func realDataGap(m appmap.Map, ops []appmap.Operation, covered []traffic.ScenarioCoverage) string {
	if strings.TrimSpace(m.NoUserRecords) != "" {
		return ""
	}
	stores := map[string]bool{}
	for _, c := range m.Components {
		stores[c.Name] = c.HoldsData
	}
	var held []string
	for _, op := range ops {
		for _, name := range op.Path {
			if stores[name] && !contains(held, name) {
				held = append(held, name)
			}
		}
	}
	if len(held) == 0 {
		return ""
	}
	for _, c := range covered {
		if len(c.UsersRecordReads) > 0 {
			return ""
		}
	}
	return fmt.Sprintf("its path holds users' data (%s) but its probes read only their own fixtures: add a read-only step that SampleSaved one record of a ReadsExistingRecords list (SaveJSON the list) and reads it as users do (detail, children, refs or tree); one such scenario can serve several journeys", strings.Join(held, ", "))
}

// journeyGaps applies every gap rule to one journey: red gaps, and the notes
// of gaps the map gives a reason for.
func journeyGaps(id string, m appmap.Map, ops []appmap.Operation, covered []traffic.ScenarioCoverage) (gaps, notes []string) {
	reasons := map[string]string{}
	for _, reason := range m.Reasons {
		if reason.Subject == id {
			reasons[reason.Item] = reason.Reason
		}
	}
	for _, rule := range gapRules {
		why := rule.judge(m, ops, covered)
		switch {
		case why == "":
		case strings.TrimSpace(reasons[rule.item]) != "":
			notes = append(notes, fmt.Sprintf("%s not covered (reason: %s)", rule.item, reasons[rule.item]))
		default:
			gaps = append(gaps, fmt.Sprintf("%s: %s, or record why under reasons: {item: %s, subject: %s, reason: ...}", rule.item, why, rule.item, id))
		}
	}
	return gaps, notes
}
