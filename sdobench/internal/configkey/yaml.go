package configkey

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// container is a block map or list on the indentation stack.
type container struct {
	indent  int
	list    bool
	path    string
	count   int    // list: the next index
	pending string // the key or item with no value on its line: a deeper block belongs to this path
	has     bool
}

type yparser struct {
	text  string
	stack []*container
	out   []node
	seen  map[string]bool
	block int // indent of the key that started a block scalar; its deeper lines are content
}

func locateYAML(text string) ([]node, error) {
	p := &yparser{text: text, seen: map[string]bool{}, block: -1}
	docs := 0
	for off, ln := 0, 1; off < len(text); ln++ {
		end := strings.IndexByte(text[off:], '\n')
		next := len(text)
		lineEnd := len(text)
		if end >= 0 {
			lineEnd, next = off+end, off+end+1
		}
		for lineEnd > off && text[lineEnd-1] == '\r' {
			lineEnd--
		}
		line := text[off:lineEnd]
		trim := strings.TrimLeft(line, " ")
		indent := len(line) - len(trim)
		switch {
		case strings.TrimSpace(line) == "":
		case strings.HasPrefix(trim, "\t"):
			return nil, fmt.Errorf("yaml line %d: tab indentation", ln)
		case p.block >= 0 && indent > p.block: // a block scalar's lines
		case trim[0] == '#':
		case line == "---" || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "---\t"):
			if docs++; docs > 1 || len(p.stack) > 0 {
				return nil, fmt.Errorf("yaml line %d: more than one document", ln)
			}
			if rest := strings.TrimSpace(line[3:]); rest != "" && rest[0] != '#' {
				return nil, fmt.Errorf("yaml line %d: text after the document start is not supported", ln)
			}
		case line == "...":
		default:
			p.block = -1
			if err := p.parseLine(off+indent, lineEnd, indent, ln); err != nil {
				return nil, err
			}
		}
		off = next
	}
	return p.out, nil
}

func (p *yparser) parseLine(pos, lineEnd, col, ln int) error {
	for {
		content := p.text[pos:lineEnd]
		if content != "-" && !strings.HasPrefix(content, "- ") {
			break
		}
		c, err := p.enter(col, true, ln)
		if err != nil {
			return err
		}
		item, name := c.path+"/"+strconv.Itoa(c.count), strconv.Itoa(c.count)
		c.count++
		skip := 1
		for pos+skip < lineEnd && p.text[pos+skip] == ' ' {
			skip++
		}
		pos, col = pos+skip, col+skip
		content = p.text[pos:lineEnd]
		switch {
		case content == "" || content[0] == '#' || content == "-" || strings.HasPrefix(content, "- "):
			c.pending, c.has = item, true // a block (or a nested list on this line) belongs to the item
			if content == "" || content[0] == '#' {
				return nil
			}
		case isKeyLine(content):
			p.stack = append(p.stack, &container{indent: col, path: item})
		default:
			return p.scalar(item, name, pos, lineEnd, ln)
		}
	}
	content := p.text[pos:lineEnd]
	key, after, ok := splitKey(content)
	if !ok {
		return fmt.Errorf("yaml line %d: unsupported syntax %q (multi-line scalar, anchor or complex key)", ln, truncate(content))
	}
	c, err := p.enter(col, false, ln)
	if err != nil {
		return err
	}
	path := c.path + "/" + esc(key)
	if p.seen[path] {
		return fmt.Errorf("yaml line %d: key %q repeated", ln, path)
	}
	p.seen[path] = true
	c.has = false
	vpos := pos + after
	for vpos < lineEnd && p.text[vpos] == ' ' {
		vpos++
	}
	if vpos == lineEnd || p.text[vpos] == '#' {
		c.pending, c.has = path, true
		return nil
	}
	if ch := p.text[vpos]; ch == '|' || ch == '>' {
		p.out = append(p.out, node{Entry: Entry{Path: path, Name: key}, why: "a block scalar"})
		p.block = col
		return nil
	}
	return p.scalar(path, key, vpos, lineEnd, ln)
}

// enter returns the container for a line at the indent, popping the finished
// ones and opening a nested block under a pending key.
func (p *yparser) enter(indent int, list bool, ln int) (*container, error) {
	for {
		n := len(p.stack)
		if n > 0 && p.stack[n-1].indent > indent {
			p.stack = p.stack[:n-1]
			continue
		}
		// a list written at its parent key's indent ends when a key follows at that indent
		if n > 1 && p.stack[n-1].list && !list && p.stack[n-1].indent == indent && p.stack[n-2].indent == indent {
			p.stack = p.stack[:n-1]
			continue
		}
		break
	}
	push := func(path string) *container {
		c := &container{indent: indent, list: list, path: path}
		p.stack = append(p.stack, c)
		return c
	}
	n := len(p.stack)
	if n == 0 {
		return push(""), nil
	}
	top := p.stack[n-1]
	switch {
	case top.indent == indent && top.list == list:
		return top, nil
	case top.has && (top.indent < indent || (top.indent == indent && list && !top.list)):
		path := top.pending
		top.has = false
		return push(path), nil
	}
	return nil, fmt.Errorf("yaml line %d: unexpected indentation", ln)
}

// splitKey reads "key:" or "key: value" and returns the key and the offset in
// content just after the colon. ok is false when the line is not a key line.
func splitKey(content string) (key string, after int, ok bool) {
	if content == "" {
		return "", 0, false
	}
	if q := content[0]; q == '"' || q == '\'' {
		end, dec, ok := quoted(content)
		if !ok || end >= len(content) || content[end] != ':' || (end+1 < len(content) && content[end+1] != ' ') {
			return "", 0, false
		}
		return dec, end + 1, true
	}
	if strings.ContainsRune("[{&*!|>%@`", rune(content[0])) {
		return "", 0, false
	}
	for i := 0; i < len(content); i++ {
		if content[i] == ' ' && i+1 < len(content) && content[i+1] == '#' {
			return "", 0, false
		}
		if content[i] == ':' && (i+1 == len(content) || content[i+1] == ' ') {
			return strings.TrimRight(content[:i], " "), i + 1, true
		}
	}
	return "", 0, false
}

func isKeyLine(content string) bool { _, _, ok := splitKey(content); return ok }

// quoted reads a quoted scalar at the start of s: the offset just past the
// closing quote and the decoded text.
func quoted(s string) (end int, dec string, ok bool) {
	q := s[0]
	for i := 1; i < len(s); i++ {
		switch {
		case q == '"' && s[i] == '\\':
			i++
		case q == '"' && s[i] == '"':
			var v string
			if json.Unmarshal([]byte(s[:i+1]), &v) != nil {
				v = s[1:i]
			}
			return i + 1, v, true
		case q == '\'' && s[i] == '\'':
			if i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			return i + 1, strings.ReplaceAll(s[1:i], "''", "'"), true
		}
	}
	return 0, "", false
}

func truncate(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

// scalar records the value at text[pos:lineEnd] (after the key's colon, or
// after an item's dash).
func (p *yparser) scalar(path, name string, pos, lineEnd, ln int) error {
	v := p.text[pos:lineEnd]
	switch v[0] {
	case '&', '*', '!', '%', '@', '`':
		return fmt.Errorf("yaml line %d: anchors, tags and aliases are not supported (%q)", ln, truncate(v))
	case '|', '>':
		return fmt.Errorf("yaml line %d: a block scalar here is not supported", ln)
	case '{', '[':
		end := commentStart(v)
		p.out = append(p.out, node{Entry: Entry{Path: path, Name: name}, start: pos, end: pos + end, why: "a flow collection"})
		return nil
	case '"', '\'':
		end, dec, ok := quoted(v)
		if !ok {
			return fmt.Errorf("yaml line %d: unterminated quoted scalar", ln)
		}
		if rest := strings.TrimSpace(v[end:]); rest != "" && rest[0] != '#' {
			return fmt.Errorf("yaml line %d: text after a quoted scalar", ln)
		}
		p.out = append(p.out, node{Entry: Entry{Path: path, Name: name, Kind: KindString, Value: dec, Literal: v[:end]}, start: pos, end: pos + end, leaf: true, quote: v[0]})
		return nil
	}
	end := commentStart(v)
	lit := strings.TrimRight(v[:end], " \t")
	p.out = append(p.out, node{Entry: Entry{Path: path, Name: name, Kind: classify(lit), Value: lit, Literal: lit}, start: pos, end: pos + len(lit), leaf: true})
	return nil
}

// commentStart is the offset of a trailing comment in v (a "#" after a space
// or a tab), or len(v).
func commentStart(v string) int {
	for i := 1; i < len(v); i++ {
		if v[i] == '#' && (v[i-1] == ' ' || v[i-1] == '\t') {
			return i - 1
		}
	}
	return len(v)
}

func renderYAML(old node, v any) (string, error) {
	switch x := v.(type) {
	case string:
		if old.quote == '\'' && !yamlHasControl(x) {
			return "'" + strings.ReplaceAll(x, "'", "''") + "'", nil
		}
		if old.quote == '"' || old.quote == '\'' || yamlNeedsQuotes(x) {
			return yamlDouble(x)
		}
		return x, nil
	case nil:
		return "null", nil
	}
	return Text(v)
}

// yamlDouble writes s as a double-quoted YAML scalar: the JSON form, with the
// characters YAML 1.1 reads as line breaks (U+0085) escaped as well.
func yamlDouble(s string) (string, error) {
	b, err := json.Marshal(s)
	return strings.ReplaceAll(string(b), "\u0085", `\u0085`), err
}

// yamlHasControl: a control character or a line break (these cannot sit in a
// single-quoted scalar).
func yamlHasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 {
			return true
		}
	}
	return false
}

// yamlNeedsQuotes: everything but a plain-safe word is double quoted (the JSON
// string form is valid YAML and escapes control characters). A plain-safe word
// starts with a letter or an underscore, holds only letters, digits and _ . / -,
// and is not a bool or null word in any case.
func yamlNeedsQuotes(s string) bool {
	if !plainSafe.MatchString(s) {
		return true
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "on", "off", "yes", "no", "y", "n":
		return true
	}
	return false
}

var plainSafe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_./-]*$`)
