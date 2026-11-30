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
	// GapUserContent: the journey's probes write generated values but never
	// text the size and shape users write, so a length cap, a constraint or a
	// rewrite of identifiers or non-ASCII text is invisible.
	GapUserContent = appmap.ItemUserContent
	// GapDelayedRead: the journey's probes write but never read the write
	// again later, so a record rewritten or lost seconds after the write
	// answered is invisible.
	GapDelayedRead = appmap.ItemDelayedRead
)

// gapRule says what a journey's probes lack ("" when nothing): ops are the
// journey's operations, covered their probed scenarios' coverage.
type gapRule struct {
	item  string
	judge func(m appmap.Map, ops []appmap.Operation, covered []traffic.ScenarioCoverage) string
}

var gapRules = []gapRule{{GapRealData, realDataGap}, {GapUserContent, userContentGap}, {GapDelayedRead, delayedReadGap}}

// generatedWrites lists the write steps of the covered scenarios that send
// generated values.
func generatedWrites(covered []traffic.ScenarioCoverage) []string {
	var out []string
	for _, c := range covered {
		for _, step := range c.GeneratedWrites {
			out = append(out, c.Scenario+"/"+step)
		}
	}
	return out
}

// userContentGap requires, of a journey whose probes write generated values,
// one write that sends a traffic.Text value.
func userContentGap(_ appmap.Map, _ []appmap.Operation, covered []traffic.ScenarioCoverage) string {
	writes := generatedWrites(covered)
	if len(writes) == 0 {
		return ""
	}
	for _, c := range covered {
		if len(c.TextWrites) > 0 {
			return ""
		}
	}
	return fmt.Sprintf("its writes (%s) send no text the size and shape users write: draw a free-text field (a title, description, comment) with traffic.Text(prefix, max), max the field's limit in the application's source or schema, and check the read back against the sent {param}, not the write's answer", strings.Join(writes, ", "))
}

// delayedReadGap requires, of a journey whose probes write generated values,
// one read of the write again after a delay.
func delayedReadGap(_ appmap.Map, _ []appmap.Operation, covered []traffic.ScenarioCoverage) string {
	if len(generatedWrites(covered)) == 0 {
		return ""
	}
	for _, c := range covered {
		if len(c.LaterReads) > 0 {
			return ""
		}
	}
	return "its probes read their writes back only at once: before cleanup, read one again with traffic.Later(read, a few seconds) and the same checks, so a record rewritten or lost after the write answered fails"
}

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
