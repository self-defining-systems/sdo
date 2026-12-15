package configkey

import (
	"fmt"
	"strings"
)

// locateINI reads key=value text with optional [sections]. It refuses what it
// would otherwise misread: a "[" line that is not a clean header, a value that
// continues on the next line, and a "key: value" line whose value holds "=".
func locateINI(text string) ([]node, error) {
	var out []node
	section := ""
	prevKey := -1 // indent of the previous line when it was a key line, else -1
	for off, ln := 0, 1; off < len(text); ln++ {
		end := strings.IndexByte(text[off:], '\n')
		lineEnd, next := len(text), len(text)
		if end >= 0 {
			lineEnd, next = off+end, off+end+1
		}
		for lineEnd > off && text[lineEnd-1] == '\r' {
			lineEnd--
		}
		line := text[off:lineEnd]
		t := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		switch {
		case t == "" || t[0] == '#' || t[0] == ';':
		case prevKey >= 0 && indent > prevKey:
			return nil, fmt.Errorf("ini line %d: a continuation line (an indented line after a key) is not supported", ln)
		case t[0] == '[':
			name, ok := iniHeader(t)
			if !ok {
				return nil, fmt.Errorf("ini line %d: %q is not a clean section header", ln, truncate(t))
			}
			section, prevKey = name, -1
			off = next
			continue
		default:
			prevKey = -1
			eq := strings.IndexByte(line, '=')
			if eq <= 0 {
				break
			}
			key := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line[:eq]), "export "))
			if key == "" || strings.ContainsRune(key, ':') {
				return nil, fmt.Errorf("ini line %d: %q is not a key=value line (a key: value line whose value holds =)", ln, truncate(t))
			}
			vstart := eq + 1
			for vstart < len(line) && (line[vstart] == ' ' || line[vstart] == '\t') {
				vstart++
			}
			lit, quote := iniValue(line[vstart:])
			if raw := strings.TrimRight(line, " \t"); quote == 0 && trailingBackslashes(raw)%2 == 1 {
				return nil, fmt.Errorf("ini line %d: a value that continues on the next line is not supported", ln)
			}
			path := key
			if section != "" {
				path = section + "." + key
			}
			n := node{Entry: Entry{Path: path, Name: key, Literal: lit}, start: off + vstart, end: off + vstart + len(lit), leaf: true, quote: quote}
			val := lit
			if quote != 0 {
				val = lit[1 : len(lit)-1]
				n.Kind = KindString
			} else if n.Kind = classify(lit); n.Kind == KindNull { // "~" or "null" in key=value text is just text
				n.Kind = KindString
			}
			n.Value = val
			out = append(out, n)
			prevKey = indent
		}
		off = next
	}
	return out, nil
}

func trailingBackslashes(s string) int {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n
}

// iniHeader parses "[name]" with an optional trailing ";" or "#" comment.
func iniHeader(t string) (string, bool) {
	i := strings.IndexByte(t, ']')
	if i < 0 {
		return "", false
	}
	name := strings.TrimSpace(t[1:i])
	rest := strings.TrimSpace(t[i+1:])
	if name == "" || strings.ContainsAny(name, "[]") || (rest != "" && rest[0] != ';' && rest[0] != '#') {
		return "", false
	}
	return name, true
}

// iniValue returns the value's literal at the start of rest, without a
// trailing comment (a ";" or "#" after a blank) or trailing blanks, and the
// quote character when the whole value is quoted.
func iniValue(rest string) (lit string, quote byte) {
	if rest != "" && (rest[0] == '"' || rest[0] == '\'') {
		if i := strings.IndexByte(rest[1:], rest[0]); i >= 0 {
			after := strings.TrimSpace(rest[i+2:])
			if after == "" || after[0] == '#' || after[0] == ';' {
				return rest[:i+2], rest[0]
			}
		}
	}
	end := len(rest)
	for i := 1; i < len(rest); i++ {
		if (rest[i] == '#' || rest[i] == ';') && (rest[i-1] == ' ' || rest[i-1] == '\t') {
			end = i - 1
			break
		}
	}
	return strings.TrimRight(rest[:end], " \t"), 0
}

func renderINI(old node, v any) (string, error) {
	s, err := Text(v)
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(s, "\r\n") {
		return "", fmt.Errorf("a key=value text value cannot hold a newline")
	}
	if old.quote != 0 {
		if strings.IndexByte(s, old.quote) >= 0 {
			return "", fmt.Errorf("the value holds the file's quote character %c", old.quote)
		}
		return string(old.quote) + s + string(old.quote), nil
	}
	if strings.HasSuffix(s, `\`) || strings.Contains(s, " #") || strings.Contains(s, " ;") || strings.Contains(s, "\t#") || strings.Contains(s, "\t;") ||
		s != strings.TrimSpace(s) {
		return "", fmt.Errorf("the value would read back differently in key=value text (a trailing backslash, a blank-then-comment, or edge blanks)")
	}
	return s, nil
}
