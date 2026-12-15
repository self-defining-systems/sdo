package configkey

import (
	"strings"
	"testing"
)

// Review F3: a YAML string is written plain only when it is a plain-safe word;
// anything that a YAML reader could take for another type (or not read at all)
// is double quoted.
func TestYAMLWritesRiskyStringsQuoted(t *testing.T) {
	for _, v := range []string{".inf", "-.inf", ".nan", "0x1F", "0o17", "2024-01-01", "1:30", "= x", "a\x00b", "a\u0085b", "a b", "1e3", "~", "null", "Yes", "ON", "n", "", " lead", "a: b", "a #b", "-x", "/path", "a,b", "a'b", "a\tb", "True", "<<"} {
		out, err := Set(YAML, "k: old\n", "/k", v)
		if err != nil {
			t.Errorf("%q: %v", v, err)
			continue
		}
		got, ok, err := Lookup(YAML, out, "/k")
		if err != nil || !ok || got.Kind != KindString || got.Value != v {
			t.Errorf("%q written as %q reads back as %+v (%v)", v, out, got, err)
		}
		if !strings.Contains(out, `"`) {
			t.Errorf("%q written plain: %q", v, out)
		}
	}
	for _, v := range []string{"on-call", "api", "a_b.c/d-e", "_x"} { // plain-safe words stay plain
		if v == "on-call" || v == "api" || v == "a_b.c/d-e" || v == "_x" {
			out, _ := Set(YAML, "k: old\n", "/k", v)
			if out != "k: "+v+"\n" {
				t.Errorf("%q: %q", v, out)
			}
		}
	}
	if _, err := Set(YAML, "k: old\n", "/k", "a\xffb"); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Errorf("invalid UTF-8 in YAML: %v", err)
	}
}

func TestJSONAndINIRefuseInvalidUTF8AndNonFinite(t *testing.T) {
	for _, f := range []Format{JSON, INI} {
		text := map[Format]string{JSON: `{"k": "x"}`, INI: "k = x\n"}[f]
		path := map[Format]string{JSON: "/k", INI: "k"}[f]
		if _, err := Set(f, text, path, "a\xffb"); err == nil || !strings.Contains(err.Error(), "UTF-8") {
			t.Errorf("%s: %v", f, err)
		}
	}
	if _, err := Set(JSON, `{"k": 1}`, "/k", nanFloat()); err == nil {
		t.Error("NaN accepted")
	}
}

// Review F4: a section header may carry a comment; any other line that starts
// with "[" is refused rather than ignored.
func TestINIHeaderWithCommentAndMalformedHeaders(t *testing.T) {
	es, err := Entries(INI, "[a]\nx=1\n[b] ; c\ny=2\n[c.d]# c\nz=3\n")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		got = append(got, e.Path)
	}
	if strings.Join(got, " ") != "a.x b.y c.d.z" {
		t.Fatalf("paths %v", got)
	}
	for _, bad := range []string{"[a\nx=1\n", "[a] junk\nx=1\n", "[a]]\nx=1\n", "[]\nx=1\n"} {
		if _, err := Entries(INI, bad); err == nil || !strings.Contains(err.Error(), "section header") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// Review F5: continuation lines are refused; an inline comment is not part of the
// value, is kept when the value is written, and a quoted value keeps its quotes.
func TestINIContinuationsAndInlineComments(t *testing.T) {
	for _, bad := range []string{"k = a \\\n  b\n", "k = a\\\\\\\n b\n", "[s]\nk = a\n  more\n", "k=1\n\tmore\n", "a: b=c\n"} {
		if _, err := Entries(INI, bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := Entries(INI, "k = a\\\\\nj = 2\n"); err != nil { // an even number of backslashes ends the line
		t.Errorf("escaped backslash: %v", err)
	}
	if _, err := Entries(INI, "  a=1\n  b=2\n"); err != nil { // a file indented as a whole is fine
		t.Errorf("indented file: %v", err)
	}
	cases := []struct{ in, path, val, want string }{
		{"a=1 # c\n", "a", "5", "a=5 # c\n"},
		{"a = 1\t; c\n", "a", "5", "a = 5\t; c\n"},
		{`a="x y" # c` + "\n", "a", "z w", `a="z w" # c` + "\n"},
		{"u = http://h/#frag\n", "u", "x", "u = x\n"}, // no blank before #: part of the value
	}
	for _, c := range cases {
		got, err := Set(INI, c.in, c.path, c.val)
		if err != nil || got != c.want {
			t.Errorf("%q: got %q (%v), want %q", c.in, got, err, c.want)
		}
	}
	e, _, _ := Lookup(INI, "a=1 # c\n", "a")
	if e.Value != "1" || e.Kind != KindNumber || e.Literal != "1" {
		t.Errorf("entry %+v", e)
	}
}

// Review F6.
func TestYAMLTabCommentAndDocumentStart(t *testing.T) {
	e, ok, err := Lookup(YAML, "a: 1\t# c\n", "/a")
	if err != nil || !ok || e.Value != "1" || e.Kind != KindNumber {
		t.Fatalf("%+v %v %v", e, ok, err)
	}
	if got, _ := Set(YAML, "a: 1\t# c\n", "/a", 2.0); got != "a: 2\t# c\n" {
		t.Errorf("%q", got)
	}
	for _, bad := range []string{"--- {a: 1}\n", "--- text\n", "---\na: 1\n--- \nb: 2\n"} {
		if _, err := Entries(YAML, bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, ok := range []string{"---\na: 1\n", "--- # c\na: 1\n"} {
		if _, err := Entries(YAML, ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

func TestSetLiteralSplicesTheRawBytes(t *testing.T) {
	out, err := SetLiteral(JSON, `{"a": 1, "b": "x"}`, "/b", `"y"`)
	if err != nil || out != `{"a": 1, "b": "y"}` {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := SetLiteral(JSON, `{"a": 1}`, "/a", `{"x":`); err == nil {
		t.Error("a literal that breaks the file")
	}
	if _, err := SetLiteral(JSON, `{"a": 1}`, "/zz", `2`); err == nil {
		t.Error("absent key")
	}
}
