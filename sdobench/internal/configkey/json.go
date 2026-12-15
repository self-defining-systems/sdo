package configkey

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var numberRE = regexp.MustCompile(`^[-+]?(\d+(\.\d*)?|\.\d+)([eE][-+]?\d+)?$`)

func esc(seg string) string { return strings.ReplaceAll(strings.ReplaceAll(seg, "~", "~0"), "/", "~1") }

type jparser struct {
	s   string
	i   int
	out []node
}

func locateJSON(text string) ([]node, error) {
	p := &jparser{s: text}
	p.ws()
	if err := p.value("", ""); err != nil {
		return nil, err
	}
	p.ws()
	if p.i != len(p.s) {
		return nil, fmt.Errorf("json: trailing text at byte %d", p.i)
	}
	return p.out, nil
}

func (p *jparser) ws() {
	for p.i < len(p.s) && strings.IndexByte(" \t\r\n", p.s[p.i]) >= 0 {
		p.i++
	}
}

func (p *jparser) fail(what string) error { return fmt.Errorf("json: %s at byte %d", what, p.i) }

func (p *jparser) value(path, name string) error {
	if p.i >= len(p.s) {
		return p.fail("unexpected end")
	}
	start := p.i
	switch c := p.s[p.i]; {
	case c == '{':
		idx := len(p.out)
		p.out = append(p.out, node{Entry: Entry{Path: path, Name: name}, start: start, why: "an object"})
		p.i++
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == '}' {
			p.i++
		} else {
			for {
				p.ws()
				k, err := p.str()
				if err != nil {
					return err
				}
				p.ws()
				if p.i >= len(p.s) || p.s[p.i] != ':' {
					return p.fail("want :")
				}
				p.i++
				p.ws()
				if err := p.value(path+"/"+esc(k), k); err != nil {
					return err
				}
				p.ws()
				if p.i < len(p.s) && p.s[p.i] == ',' {
					p.i++
					continue
				}
				if p.i < len(p.s) && p.s[p.i] == '}' {
					p.i++
					break
				}
				return p.fail("want , or }")
			}
		}
		p.out[idx].end = p.i
	case c == '[':
		idx := len(p.out)
		p.out = append(p.out, node{Entry: Entry{Path: path, Name: name}, start: start, why: "an array"})
		p.i++
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == ']' {
			p.i++
		} else {
			for n := 0; ; n++ {
				p.ws()
				if err := p.value(path+"/"+strconv.Itoa(n), strconv.Itoa(n)); err != nil {
					return err
				}
				p.ws()
				if p.i < len(p.s) && p.s[p.i] == ',' {
					p.i++
					continue
				}
				if p.i < len(p.s) && p.s[p.i] == ']' {
					p.i++
					break
				}
				return p.fail("want , or ]")
			}
		}
		p.out[idx].end = p.i
	case c == '"':
		v, err := p.str()
		if err != nil {
			return err
		}
		p.out = append(p.out, node{Entry: Entry{Path: path, Name: name, Kind: KindString, Value: v, Literal: p.s[start:p.i]}, start: start, end: p.i, leaf: true, quote: '"'})
	default:
		for p.i < len(p.s) && strings.IndexByte(",}] \t\r\n", p.s[p.i]) < 0 {
			p.i++
		}
		lit := p.s[start:p.i]
		var kind string
		switch {
		case lit == "true" || lit == "false":
			kind = KindBool
		case lit == "null":
			kind = KindNull
		case json.Valid([]byte(lit)):
			kind = KindNumber
		default:
			p.i = start
			return p.fail("bad value " + strconv.Quote(lit))
		}
		p.out = append(p.out, node{Entry: Entry{Path: path, Name: name, Kind: kind, Value: lit, Literal: lit}, start: start, end: p.i, leaf: true})
	}
	return nil
}

// str reads a JSON string literal at p.i and returns its decoded value.
func (p *jparser) str() (string, error) {
	if p.i >= len(p.s) || p.s[p.i] != '"' {
		return "", p.fail("want a string")
	}
	start := p.i
	p.i++
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case '\\':
			p.i += 2
			continue
		case '"':
			p.i++
			var v string
			if err := json.Unmarshal([]byte(p.s[start:p.i]), &v); err != nil {
				return "", p.fail("bad string")
			}
			return v, nil
		}
		p.i++
	}
	return "", p.fail("unterminated string")
}
