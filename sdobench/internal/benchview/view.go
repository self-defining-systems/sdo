// Package benchview is the operator view contract of sdobench-bench
// (docs/bench.md, "Operator views"): an operator's collect hook may write
// view.json (schema sdobench.view/v1) into BENCH_OUT, and the dashboard shows
// its summary values as columns, its events on the run timeline and its
// panels (tables and transcripts) on the run page. Everything is data: no
// markup, no code and no URL; files are paths inside the collected directory.
// Load validates a view and keeps what is valid, with a problem for the rest.
package benchview

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Schemas.
const (
	Schema           = "sdobench.view/v1"
	TranscriptSchema = "sdobench.transcript/v1"
	// File is the view's name in the collected directory.
	File = "view.json"
)

// Limits.
const (
	MaxViewBytes   = 4 << 20
	MaxSummary     = 20
	MaxSummaryText = 200
	MaxHide        = 50
	MaxEvents      = 2000
	MaxLanes       = 6
	MaxLane        = 24
	MaxText        = 500
	MaxComponent   = 120
	MaxPanels      = 50
	MaxColumns     = 20
	MaxRows        = 5000
	MaxCellText    = 2000
	MaxEntryText   = 20000
	maxLineBytes   = 1 << 20
)

// Panel types. PanelError stands in for a panel that broke a rule.
const (
	PanelTable      = "table"
	PanelTranscript = "transcript"
	PanelError      = "error"
)

// Transcript roles.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleReasoning = "reasoning"
	RoleTool      = "tool"
	RoleOutput    = "output"
	RoleNote      = "note"
)

// View is a validated view.json.
type View struct {
	Schema  string          `json:"schema"`
	Summary map[string]Cell `json:"summary"`
	Hide    []string        `json:"hide"`
	Events  []Event         `json:"events"`
	Panels  []Panel         `json:"panels"`

	hide []*regexp.Regexp
}

// Cell is a value: a string, number or boolean (Text always holds it as
// text; Num or Bool the typed value), or a link to a collected file.
type Cell struct {
	Text string   `json:"text"`
	Num  *float64 `json:"num,omitempty"`
	Bool *bool    `json:"bool,omitempty"`
	File string   `json:"file,omitempty"`
}

// Event is one mark (or span, with End) on the run timeline, in its own lane.
// Component is a Kubernetes object as Kind/name; sdobench maps it to a graph node.
type Event struct {
	At        time.Time  `json:"at"`
	End       *time.Time `json:"end,omitempty"`
	Lane      string     `json:"lane"`
	Text      string     `json:"text"`
	Component string     `json:"component,omitempty"`
	File      string     `json:"file,omitempty"`
}

// Panel is a table or a transcript (or an error in place of a broken panel).
type Panel struct {
	Type    string   `json:"type"`
	Title   string   `json:"title"`
	Columns []string `json:"columns,omitempty"`
	Rows    [][]Cell `json:"rows,omitempty"`
	File    string   `json:"file,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// Problem is one part of a view that was dropped, cut or replaced.
type Problem struct {
	Where string `json:"where"`
	Why   string `json:"why"`
}

func (p Problem) String() string { return p.Where + ": " + p.Why }

// Transcript is one sdobench.transcript/v1 file.
type Transcript struct {
	Title   string  `json:"title"`
	Source  string  `json:"source,omitempty"`
	Entries []Entry `json:"entries"`
	More    bool    `json:"more"` // entries beyond the limit were left out
}

// Entry is one turn of a transcript.
type Entry struct {
	At    *time.Time `json:"at,omitempty"`
	Role  string     `json:"role"`
	Title string     `json:"title,omitempty"`
	Text  string     `json:"text"`
}

var keyRE = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)

type rawView struct {
	Schema  string                     `json:"schema"`
	Summary map[string]json.RawMessage `json:"summary"`
	Hide    []string                   `json:"hide"`
	Events  []json.RawMessage          `json:"events"`
	Panels  []json.RawMessage          `json:"panels"`
}

// Load reads dir/view.json. No file: nil, nil, nil. A view that cannot be
// used at all (unreadable, too big, another schema): nil and one problem.
// Otherwise the valid parts, and a problem for each part dropped or cut.
func Load(dir string) (*View, []Problem, error) {
	p := filepath.Join(dir, File)
	st, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if st.Size() > MaxViewBytes {
		return nil, []Problem{{File, fmt.Sprintf("%d bytes, over the %d MiB limit", st.Size(), MaxViewBytes>>20)}}, nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, nil, err
	}
	var raw rawView
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, []Problem{{File, "not JSON of the view schema: " + err.Error()}}, nil
	}
	if raw.Schema != Schema {
		return nil, []Problem{{File, fmt.Sprintf("schema %q, not %s", raw.Schema, Schema)}}, nil
	}
	c := checker{dir: dir}
	v := &View{Schema: Schema, Summary: map[string]Cell{}}
	c.summary(v, raw.Summary)
	c.hides(v, raw.Hide)
	c.events(v, raw.Events)
	c.panels(v, raw.Panels)
	return v, c.probs, nil
}

// Hidden reports whether the view hides the collected file rel (slash-separated, relative).
func (v *View) Hidden(rel string) bool {
	if v == nil {
		return false
	}
	for _, re := range v.hide {
		if re.MatchString(rel) {
			return true
		}
	}
	return false
}

type checker struct {
	dir   string
	probs []Problem
}

func (c *checker) problem(where, f string, a ...any) {
	c.probs = append(c.probs, Problem{where, fmt.Sprintf(f, a...)})
}

func (c *checker) summary(v *View, raw map[string]json.RawMessage) {
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		where := "summary." + k
		if !keyRE.MatchString(k) {
			c.problem(where, "key %q is not [a-z0-9_]{1,40}", k)
			continue
		}
		if len(v.Summary) == MaxSummary {
			c.problem(where, "more than %d summary values", MaxSummary)
			continue
		}
		cell, err := scalar(raw[k], MaxSummaryText)
		if err != nil {
			c.problem(where, "%v", err)
			continue
		}
		v.Summary[k] = cell
	}
}

func (c *checker) hides(v *View, globs []string) {
	for i, g := range globs {
		if i == MaxHide {
			c.problem("hide", "more than %d globs", MaxHide)
			break
		}
		re, err := globRE(g)
		if err != nil {
			c.problem(fmt.Sprintf("hide[%d]", i), "%v", err)
			continue
		}
		v.Hide = append(v.Hide, g)
		v.hide = append(v.hide, re)
	}
}

func (c *checker) events(v *View, raw []json.RawMessage) {
	lanes := map[string]bool{}
	for i, r := range raw {
		where := fmt.Sprintf("events[%d]", i)
		if len(v.Events) == MaxEvents {
			c.problem(where, "more than %d events: the rest left out", MaxEvents)
			return
		}
		var e struct {
			At, End, Lane, Text, Component, File string
		}
		if err := json.Unmarshal(r, &e); err != nil {
			c.problem(where, "not an event: %v", err)
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, e.At)
		if err != nil {
			c.problem(where, "at %q is not RFC 3339", e.At)
			continue
		}
		ev := Event{At: at, Lane: cut(strings.TrimSpace(e.Lane), MaxLane), Text: cut(e.Text, MaxText), Component: cut(e.Component, MaxComponent)}
		if ev.Lane == "" {
			ev.Lane = "operator"
		}
		if !lanes[ev.Lane] && len(lanes) == MaxLanes {
			c.problem(where, "lane %q: more than %d lanes, left out", ev.Lane, MaxLanes)
			continue
		}
		lanes[ev.Lane] = true
		if len(e.Text) > MaxText {
			c.problem(where, "text cut to %d bytes", MaxText)
		}
		if e.End != "" {
			end, err := time.Parse(time.RFC3339Nano, e.End)
			if err != nil || end.Before(at) {
				c.problem(where, "end %q is not an RFC 3339 time after at", e.End)
			} else {
				ev.End = &end
			}
		}
		if e.File != "" {
			if err := checkFile(c.dir, e.File); err != nil {
				c.problem(where, "file %s", err)
			} else {
				ev.File = e.File
			}
		}
		v.Events = append(v.Events, ev)
	}
}

func (c *checker) panels(v *View, raw []json.RawMessage) {
	for i, r := range raw {
		if i == MaxPanels {
			c.problem("panels", "more than %d panels: the rest left out", MaxPanels)
			return
		}
		var p struct {
			Type, Title, File string
			Columns           []string
			Rows              [][]json.RawMessage
		}
		where := fmt.Sprintf("panels[%d]", i)
		if err := json.Unmarshal(r, &p); err != nil {
			v.Panels = append(v.Panels, c.broken(where, Panel{Title: where}, "not a panel: %v", err))
			continue
		}
		title := cut(p.Title, MaxText)
		if title == "" {
			title = where
		}
		where += " (" + title + ")"
		out := Panel{Type: p.Type, Title: title}
		switch p.Type {
		case PanelTranscript:
			if err := checkFile(c.dir, p.File); err != nil {
				out = c.broken(where, out, "file %s", err)
			} else {
				out.File = p.File
			}
		case PanelTable:
			out = c.table(where, out, p.Columns, p.Rows)
		default:
			out = c.broken(where, out, "unknown panel type %q (table, transcript)", p.Type)
		}
		v.Panels = append(v.Panels, out)
	}
}

func (c *checker) table(where string, out Panel, cols []string, rows [][]json.RawMessage) Panel {
	switch {
	case len(cols) == 0 || len(cols) > MaxColumns:
		return c.broken(where, out, "%d columns (1 to %d)", len(cols), MaxColumns)
	case len(rows) > MaxRows:
		return c.broken(where, out, "%d rows (at most %d)", len(rows), MaxRows)
	}
	for _, col := range cols {
		out.Columns = append(out.Columns, cut(col, MaxText))
	}
	for i, row := range rows {
		if len(row) != len(cols) {
			return c.broken(where, out, "row %d has %d cells for %d columns", i, len(row), len(cols))
		}
		cells := make([]Cell, len(row))
		for j, raw := range row {
			cell, err := tableCell(c.dir, raw)
			if err != nil {
				return c.broken(where, out, "row %d cell %d: %v", i, j, err)
			}
			cells[j] = cell
		}
		out.Rows = append(out.Rows, cells)
	}
	return out
}

func (c *checker) broken(where string, p Panel, f string, a ...any) Panel {
	why := fmt.Sprintf(f, a...)
	c.problem(where, "%s", why)
	return Panel{Type: PanelError, Title: p.Title, Error: why}
}

// scalar reads a string, number, boolean or null.
func scalar(raw json.RawMessage, max int) (Cell, error) {
	var x any
	if err := json.Unmarshal(raw, &x); err != nil {
		return Cell{}, err
	}
	switch t := x.(type) {
	case nil:
		return Cell{}, nil
	case string:
		return Cell{Text: cut(t, max)}, nil
	case float64:
		return Cell{Text: strconv.FormatFloat(t, 'f', -1, 64), Num: &t}, nil
	case bool:
		return Cell{Text: strconv.FormatBool(t), Bool: &t}, nil
	}
	return Cell{}, errors.New("not a string, number or boolean")
}

// tableCell reads a scalar or a {text, file} link.
func tableCell(dir string, raw json.RawMessage) (Cell, error) {
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] == '{' {
		var l struct{ Text, File string }
		if err := json.Unmarshal(raw, &l); err != nil {
			return Cell{}, err
		}
		if err := checkFile(dir, l.File); err != nil {
			return Cell{}, fmt.Errorf("file %w", err)
		}
		text := l.Text
		if text == "" {
			text = filepath.Base(l.File)
		}
		return Cell{Text: cut(text, MaxCellText), File: l.File}, nil
	}
	return scalar(raw, MaxCellText)
}

// CheckFile says why rel is not a regular file inside dir ("" path, absolute,
// "..", a symlink out of dir, missing); nil when it is.
func CheckFile(dir, rel string) error { return checkFile(dir, rel) }

func checkFile(dir, rel string) error {
	switch {
	case rel == "":
		return errors.New("is empty")
	case filepath.IsAbs(rel) || strings.HasPrefix(rel, "/"):
		return fmt.Errorf("%q is absolute", rel)
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == ".." {
			return fmt.Errorf("%q leaves the collected directory", rel)
		}
	}
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("%q does not exist", rel)
	}
	if r, err := filepath.Rel(base, real); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%q leaves the collected directory (a link)", rel)
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%q is not a regular file", rel)
	}
	return nil
}

// globRE turns a slash glob into a regexp: ** any path (also none, as "**/"),
// * and ? within one path element. [ ] { } and \ are refused.
func globRE(g string) (*regexp.Regexp, error) {
	if g == "" || strings.ContainsAny(g, `[]{}\`) || strings.HasPrefix(g, "/") {
		return nil, fmt.Errorf("glob %q: only *, ** and ? are supported, relative paths", g)
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i++
		case g[i] == '*':
			b.WriteString("[^/]*")
		case g[i] == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// LoadTranscript reads the transcript file rel of the view (at most limit entries).
func LoadTranscript(dir string, v *View, rel string, limit int) (Transcript, error) {
	if err := checkFile(dir, rel); err != nil {
		return Transcript{}, fmt.Errorf("transcript %w", err)
	}
	if v.Hidden(rel) {
		return Transcript{}, fmt.Errorf("transcript %q is hidden by the view", rel)
	}
	f, err := os.Open(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		return Transcript{}, err
	}
	defer f.Close()
	return readTranscript(f, limit)
}

func readTranscript(r io.Reader, limit int) (Transcript, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxLineBytes)
	var t Transcript
	head := true
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if head {
			head = false
			var h struct{ Schema, Title, Source string }
			if err := json.Unmarshal(line, &h); err != nil || h.Schema != TranscriptSchema {
				return t, fmt.Errorf("the first line is not a %s header", TranscriptSchema)
			}
			t.Title, t.Source = cut(h.Title, MaxText), cut(h.Source, MaxText)
			continue
		}
		if len(t.Entries) == limit {
			t.More = true
			break
		}
		var e struct {
			At                string
			Role, Title, Text string
		}
		if err := json.Unmarshal(line, &e); err != nil {
			t.Entries = append(t.Entries, Entry{Role: RoleNote, Text: "(an entry that is not JSON was left out)"})
			continue
		}
		en := Entry{Role: e.Role, Title: cut(e.Title, MaxText), Text: cut(e.Text, MaxEntryText)}
		switch en.Role {
		case RoleUser, RoleAssistant, RoleReasoning, RoleTool, RoleOutput, RoleNote:
		default:
			en.Role = RoleNote
		}
		if at, err := time.Parse(time.RFC3339Nano, e.At); err == nil {
			en.At = &at
		}
		t.Entries = append(t.Entries, en)
	}
	if err := sc.Err(); err != nil {
		return t, err
	}
	if head {
		return t, errors.New("the transcript is empty")
	}
	return t, nil
}

// cut shortens s to at most n bytes on a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8Start(s[n]) {
		n--
	}
	return s[:n]
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

func sortStrings(s []string) { sort.Strings(s) }
