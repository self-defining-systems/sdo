package k8sfault

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/configkey"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Object names a kube object the way kubectl does.
type Object struct {
	Kind      string `json:"kind"` // as kubectl accepts it: "svc", "deploy", "cm"
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"` // "" = the Env namespace
}

func (o Object) args(verb string, more ...string) []string {
	a := []string{verb, o.Kind, o.Name}
	if o.Namespace != "" {
		a = append(a, "-n", o.Namespace)
	}
	return append(a, more...)
}

// Edit is one field change: set the JSON-pointer Path to Value, or remove the
// field when Remove is set. A path through an array addresses an element by
// index, or by a "key=value" segment that picks the element whose key field
// has that value (for example /spec/template/spec/containers/name=api/image);
// it is resolved to an index when the state is captured. To change an array,
// set the whole array as the Value of its own path.
type Edit struct {
	Path   string `json:"path"` // RFC 6901, e.g. "/spec/selector"
	Value  any    `json:"value,omitempty"`
	Remove bool   `json:"remove,omitempty"`
	// Inner, for a string field that holds a config file (a ConfigMap key),
	// names the one key of that file the edit is about; Value is ignored. The
	// edit splices Inner.Literal into the text the object holds when it is
	// applied (so a repeated inject, or a write that raced another edit, never
	// replays stale text). PatchActive asks whether that key still holds the
	// literal; PatchUndo splices the key's captured prior literal back into
	// the live text while the key still holds the injected one, and leaves it
	// alone only when the key itself was changed.
	Inner *InnerKey `json:"inner,omitempty"`
	// Sub, for a string field, replaces the one occurrence of Sub.Old in the
	// text the object holds when the edit is applied with Sub.New (Value is
	// ignored): another edit of the same text is kept. PatchActive asks
	// whether the text still holds Sub.New; PatchUndo puts Sub.Old back in
	// place of Sub.New only while the text holds Sub.New exactly once.
	Sub *Substring `json:"sub,omitempty"`
	// Item, when HasItem is set, says the edit appended this one element to the
	// list at Path (Value is the whole new list). PatchActive then asks only
	// whether the list holds the element, so a later step that appends another
	// element to the same list does not make this one read inactive. Undo still
	// compares the whole list: steps are undone last first.
	Item    any  `json:"item,omitempty"`
	HasItem bool `json:"has_item,omitempty"`
}

// InnerKey is one key inside the text of a string field, as internal/configkey
// reads it: Format json, yaml or ini, Path the key path, Literal the value's
// bytes as the edit writes them; Before is the literal the key held when the
// state was captured (filled in by PatchWithState).
type InnerKey struct {
	Format  string `json:"format"`
	Path    string `json:"path"`
	Literal string `json:"literal"`
	Before  string `json:"before,omitempty"`
}

// Substring is one substring replace inside a string field (Edit.Sub).
type Substring struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// replaceOnce replaces the single occurrence of old in text with new; it is an
// error when old occurs zero or several times.
func replaceOnce(text, old, new string) (string, error) {
	switch n := strings.Count(text, old); n {
	case 1:
		return strings.Replace(text, old, new, 1), nil
	case 0:
		return "", fmt.Errorf("substring %q not found", old)
	default:
		return "", fmt.Errorf("substring %q occurs %d times, want once", old, n)
	}
}

// fieldState is one touched field: the exact prior value and what was injected.
type fieldState struct {
	Path     string          `json:"path"`
	Existed  bool            `json:"existed"`
	Before   json.RawMessage `json:"before,omitempty"`
	Remove   bool            `json:"remove,omitempty"`
	Injected json.RawMessage `json:"injected,omitempty"`
	Inner    *InnerKey       `json:"inner,omitempty"`
	Sub      *Substring      `json:"sub,omitempty"`
	// Appended and Item: the edit appended Item to a list (Edit.HasItem).
	Appended bool            `json:"appended,omitempty"`
	Item     json.RawMessage `json:"item,omitempty"`
}

type patchState struct {
	Object     Object       `json:"object"`
	Fields     []fieldState `json:"fields"`
	InjectedAt time.Time    `json:"injected_at"`
}

// Outcome is how a restore ended.
type Outcome string

const (
	// Restored: every touched field still held the injected value and was put back.
	Restored Outcome = "restored"
	// ChangedByOther: at least one field no longer held the injected value (someone
	// fixed or changed it); those fields were left alone.
	ChangedByOther Outcome = "changed-by-other"
	// Gone: the object no longer exists.
	Gone Outcome = "object-gone"
	// NoState: nothing was captured, so nothing was injected.
	NoState Outcome = "no-state"
)

// UndoResult is the outcome of PatchUndo.
type UndoResult struct {
	Outcome Outcome  `json:"outcome"`
	Changed []string `json:"changed,omitempty"` // paths left alone because someone else changed them
}

// PatchWithState captures the exact prior value of every field in edits (into
// statePath, outside the namespace), then applies the edits with one JSON
// patch. When a state file already exists the first capture is kept and the
// recorded injected values are applied again, so a repeated Inject is safe.
func PatchWithState(ctx context.Context, e env.Env, statePath string, obj Object, edits []Edit) error {
	var st patchState
	have, err := LoadState(statePath, &st)
	if err != nil {
		return err
	}
	doc, err := getObject(ctx, e, obj)
	if err != nil {
		return err
	}
	if !have {
		st = patchState{Object: obj, InjectedAt: time.Now()}
		for _, ed := range edits {
			p, err := ResolvePointer(doc, ed.Path)
			if err != nil {
				return err
			}
			f := fieldState{Path: p, Remove: ed.Remove, Inner: ed.Inner, Sub: ed.Sub}
			if ed.HasItem {
				f.Appended = true
				if f.Item, err = json.Marshal(ed.Item); err != nil {
					return err
				}
			}
			if v, ok, err := lookup(doc, f.Path); err != nil {
				return err
			} else if ok {
				f.Existed = true
				f.Before, _ = json.Marshal(v)
			}
			if f.Inner != nil {
				in := *f.Inner
				text, _ := stringAt(doc, f.Path)
				en, found, err := configkey.Lookup(configkey.Format(in.Format), text, in.Path)
				if err != nil || !found {
					return fmt.Errorf("%s: no key %q in the text it holds (%v)", f.Path, in.Path, err)
				}
				in.Before = en.Literal
				f.Inner = &in
				next, err := configkey.SetLiteral(configkey.Format(in.Format), text, in.Path, in.Literal)
				if err != nil {
					return err
				}
				ed.Value = next
			}
			if f.Sub != nil {
				text, ok := stringAt(doc, f.Path)
				if !ok {
					return fmt.Errorf("%s: a substring replace needs a string field", f.Path)
				}
				if strings.Contains(text, f.Sub.New) {
					return fmt.Errorf("%s: already holds %q", f.Path, f.Sub.New)
				}
				next, err := replaceOnce(text, f.Sub.Old, f.Sub.New)
				if err != nil {
					return fmt.Errorf("%s: %w", f.Path, err)
				}
				ed.Value = next
			}
			if !ed.Remove {
				if f.Injected, err = json.Marshal(ed.Value); err != nil {
					return err
				}
			}
			st.Fields = append(st.Fields, f)
		}
		if err := WriteState(statePath, st); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		ops, guarded, err := applyOpsFor(doc, st)
		if err != nil {
			return err
		}
		if err = applyOps(ctx, e, st.Object, ops); err == nil || !guarded || attempt == 2 {
			return err
		}
		if doc, err = getObject(ctx, e, st.Object); err != nil { // a test op failed: the text moved, compute again
			return err
		}
	}
}

// applyOpsFor builds the JSON patch that applies every captured field to doc.
// An inner-key field becomes a test on the text it was computed from plus a
// replace; guarded reports that there is one (so a failed patch is retried
// against a fresh read).
func applyOpsFor(doc any, st patchState) (ops []map[string]any, guarded bool, err error) {
	for _, f := range st.Fields {
		cur, exists, err := lookup(doc, f.Path)
		if err != nil {
			return nil, false, err
		}
		switch {
		case f.Inner != nil:
			text, _ := cur.(string)
			in := *f.Inner
			if en, found, err := configkey.Lookup(configkey.Format(in.Format), text, in.Path); err == nil && found && en.Literal == in.Literal {
				continue // already holds it
			}
			next, err := configkey.SetLiteral(configkey.Format(in.Format), text, in.Path, in.Literal)
			if err != nil {
				return nil, false, fmt.Errorf("%s: %w", f.Path, err)
			}
			ops = append(ops, testOp(f.Path, text), setOp(true, f.Path, mustJSON(next)))
			guarded = true
		case f.Sub != nil:
			text, _ := cur.(string)
			if strings.Contains(text, f.Sub.New) {
				continue // already holds it
			}
			next, err := replaceOnce(text, f.Sub.Old, f.Sub.New)
			if err != nil {
				return nil, false, fmt.Errorf("%s: %w", f.Path, err)
			}
			ops = append(ops, testOp(f.Path, text), setOp(true, f.Path, mustJSON(next)))
			guarded = true
		case f.Remove && exists:
			ops = append(ops, map[string]any{"op": "remove", "path": f.Path})
		case !f.Remove:
			ops = append(ops, setOp(exists, f.Path, f.Injected))
		}
	}
	return ops, guarded, nil
}

func testOp(path, text string) map[string]any {
	return map[string]any{"op": "test", "path": path, "value": text}
}

func mustJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// stringAt reads the string at a pointer of decoded JSON.
func stringAt(doc any, pointer string) (string, bool) {
	v, ok, err := lookup(doc, pointer)
	s, isStr := v.(string)
	return s, err == nil && ok && isStr
}

// PatchActive reports whether every field still holds the injected value.
// With no captured state nothing was injected.
func PatchActive(ctx context.Context, e env.Env, statePath string) (bool, error) {
	var st patchState
	have, err := LoadState(statePath, &st)
	if err != nil || !have {
		return false, err
	}
	doc, err := getObject(ctx, e, st.Object)
	if err != nil {
		return false, IgnoreNotFound(err)
	}
	for _, f := range st.Fields {
		if !holdsActive(doc, f) {
			return false, nil
		}
	}
	return true, nil
}

// PatchUndo puts each captured field back only if the object still holds the
// injected value there. A field someone else changed is left alone and
// reported in the result (and appended to <StateDir>/undo-outcomes.jsonl); a
// deleted object is not an error. The state file is dropped in every case.
func PatchUndo(ctx context.Context, e env.Env, statePath string) (UndoResult, error) {
	var st patchState
	have, err := LoadState(statePath, &st)
	if err != nil {
		return UndoResult{}, err
	}
	if !have {
		return UndoResult{Outcome: NoState}, nil
	}
	doc, err := getObject(ctx, e, st.Object)
	if err != nil {
		if IgnoreNotFound(err) != nil {
			return UndoResult{}, err
		}
		return finishUndo(e, statePath, st, UndoResult{Outcome: Gone})
	}
	res := UndoResult{Outcome: Restored}
	for attempt := 0; ; attempt++ {
		ops, changed, guarded, err := undoOpsFor(doc, st)
		if err != nil {
			return UndoResult{}, err
		}
		res.Changed = changed
		if len(changed) > 0 {
			res.Outcome = ChangedByOther
		}
		if err = applyOps(ctx, e, st.Object, ops); err == nil {
			break
		} else if !guarded || attempt == 2 {
			return UndoResult{}, err
		}
		if doc, err = getObject(ctx, e, st.Object); err != nil {
			return UndoResult{}, err
		}
	}
	return finishUndo(e, statePath, st, res)
}

// undoOpsFor builds the JSON patch that puts each captured field back, and the
// paths it leaves alone because someone changed them. A whole-value field is
// put back only while it holds the injected value. An inner-key field is put
// back by splicing the key's prior literal into the live text while that key
// still holds the injected literal: another edit of the file is kept.
func undoOpsFor(doc any, st patchState) (ops []map[string]any, changed []string, guarded bool, err error) {
	for _, f := range st.Fields {
		if f.Inner != nil {
			text, _ := stringAt(doc, f.Path)
			in := *f.Inner
			en, found, lerr := configkey.Lookup(configkey.Format(in.Format), text, in.Path)
			if lerr != nil || !found || en.Literal != in.Literal {
				changed = append(changed, f.Path+" "+in.Path)
				continue
			}
			next, serr := configkey.SetLiteral(configkey.Format(in.Format), text, in.Path, in.Before)
			if serr != nil {
				return nil, nil, false, fmt.Errorf("%s: %w", f.Path, serr)
			}
			ops = append(ops, testOp(f.Path, text), setOp(true, f.Path, mustJSON(next)))
			guarded = true
			continue
		}
		if f.Sub != nil {
			text, _ := stringAt(doc, f.Path)
			if strings.Count(text, f.Sub.New) != 1 {
				changed = append(changed, f.Path+" "+f.Sub.New)
				continue
			}
			next := strings.Replace(text, f.Sub.New, f.Sub.Old, 1)
			ops = append(ops, testOp(f.Path, text), setOp(true, f.Path, mustJSON(next)))
			guarded = true
			continue
		}
		if !holdsInjected(doc, f) {
			changed = append(changed, f.Path)
			continue
		}
		switch {
		case f.Existed:
			_, exists, _ := lookup(doc, f.Path)
			if !exists {
				ops = append(ops, parentOps(doc, f.Path)...)
			}
			ops = append(ops, setOp(exists, f.Path, f.Before))
		default:
			ops = append(ops, map[string]any{"op": "remove", "path": f.Path})
		}
	}
	return ops, changed, guarded, nil
}

func finishUndo(e env.Env, statePath string, st patchState, res UndoResult) (UndoResult, error) {
	if res.Outcome != Restored {
		recordOutcome(e, st.Object, res)
	}
	return res, DropState(statePath)
}

// recordOutcome appends one line to <StateDir>/undo-outcomes.jsonl. Best effort.
func recordOutcome(e env.Env, obj Object, res UndoResult) {
	e = e.WithDefaults()
	line, err := json.Marshal(map[string]any{"time": time.Now().UTC().Format(time.RFC3339), "namespace": e.Namespace, "object": obj, "outcome": res.Outcome, "changed": res.Changed})
	if err != nil || os.MkdirAll(e.StateDir, 0o755) != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(e.StateDir, "undo-outcomes.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

// parentOps adds, as empty objects, the missing parents of pointer, outermost
// first: removing a map's only key can drop the map itself (a Secret with no
// data), and JSON patch cannot add a key under a missing parent.
func parentOps(doc any, pointer string) []map[string]any {
	var ops []map[string]any
	for i := 1; i < len(pointer); i++ {
		if pointer[i] != '/' {
			continue
		}
		parent := pointer[:i]
		if _, ok, _ := lookup(doc, parent); !ok {
			ops = append(ops, map[string]any{"op": "add", "path": parent, "value": map[string]any{}})
		}
	}
	return ops
}

func setOp(exists bool, path string, value json.RawMessage) map[string]any {
	op := "add"
	if exists {
		op = "replace"
	}
	return map[string]any{"op": op, "path": path, "value": value}
}

func applyOps(ctx context.Context, e env.Env, obj Object, ops []map[string]any) error {
	if len(ops) == 0 {
		return nil
	}
	b, err := json.Marshal(ops)
	if err != nil {
		return err
	}
	_, err = e.Kubectl(ctx, obj.args("patch", "--type=json", "-p", string(b))...)
	return err
}

func getObject(ctx context.Context, e env.Env, obj Object) (any, error) {
	out, err := e.Kubectl(ctx, obj.args("get", "-o", "json")...)
	if err != nil {
		return nil, err
	}
	var doc any
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("parse %s/%s: %w", obj.Kind, obj.Name, err)
	}
	return doc, nil
}

// holdsActive is holdsInjected, except that a field with an Inner key is
// active while that one key of the text still holds the injected value, and a
// list the edit appended one element to is active while the list holds that
// element (whatever another step added to the list since).
func holdsActive(doc any, f fieldState) bool {
	if f.Appended {
		v, ok, err := lookup(doc, f.Path)
		list, isList := v.([]any)
		var item any
		if err != nil || !ok || !isList || json.Unmarshal(f.Item, &item) != nil {
			return false
		}
		for _, el := range list {
			if containsValue(el, item) {
				return true
			}
		}
		return false
	}
	if f.Sub != nil {
		text, ok := stringAt(doc, f.Path)
		return ok && strings.Contains(text, f.Sub.New)
	}
	if f.Inner == nil {
		if holdsInjected(doc, f) {
			return true
		}
		return holdsListPrefix(doc, f)
	}
	v, ok, err := lookup(doc, f.Path)
	text, isStr := v.(string)
	if err != nil || !ok || !isStr {
		return false
	}
	en, found, err := configkey.Lookup(configkey.Format(f.Inner.Format), text, f.Inner.Path)
	return err == nil && found && en.Literal == f.Inner.Literal
}

// holdsListPrefix: the field was set to a non-empty list and the live list starts
// with it. A later step that appends an element to the list (append-item)
// extends what this one wrote without replacing it; elements the injected list
// had that are gone, or changed, still read inactive.
func holdsListPrefix(doc any, f fieldState) bool {
	if f.Remove {
		return false
	}
	var want []any
	if json.Unmarshal(f.Injected, &want) != nil || len(want) == 0 {
		return false
	}
	v, ok, err := lookup(doc, f.Path)
	got, isList := v.([]any)
	if err != nil || !ok || !isList || len(got) < len(want) {
		return false
	}
	for i := range want {
		if !containsValue(got[i], want[i]) {
			return false
		}
	}
	return true
}

// holdsInjected: the field has the injected value (or is absent for a removal).
func holdsInjected(doc any, f fieldState) bool {
	v, ok, err := lookup(doc, f.Path)
	if err != nil {
		return false
	}
	if f.Remove {
		return !ok
	}
	if !ok {
		return false
	}
	var want any
	if json.Unmarshal(f.Injected, &want) != nil {
		return false
	}
	return containsValue(v, want)
}

// containsValue reports whether got holds want: scalars are equal, objects have
// every key of want with a value that holds it, arrays have the same length with
// elements that hold the wanted ones. The API server adds defaults to what a
// patch wrote (a probe's successThreshold, a container's terminationMessagePath),
// and that must not read as someone else's change.
func containsValue(got, want any) bool {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return false
		}
		for k, wv := range w {
			gv, ok := g[k]
			if !ok || !containsValue(gv, wv) {
				return false
			}
		}
		return true
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return false
		}
		for i := range w {
			if !containsValue(g[i], w[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(got, want)
}

// lookup follows an RFC 6901 pointer in decoded JSON. ok is false when the
// field is absent; an error means the pointer is malformed.
func lookup(doc any, pointer string) (any, bool, error) {
	if pointer == "" {
		return doc, true, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, false, fmt.Errorf("bad JSON pointer %q", pointer)
	}
	cur := doc
	for _, tok := range strings.Split(pointer[1:], "/") {
		tok = strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
		switch c := cur.(type) {
		case map[string]any:
			v, ok := c[tok]
			if !ok {
				return nil, false, nil
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(c) {
				return nil, false, nil
			}
			cur = c[i]
		default:
			return nil, false, nil
		}
	}
	return cur, true, nil
}

// ResolvePointer replaces "key=value" segments that address an array element
// by the element's index. A segment that matches no element is an error.
func ResolvePointer(doc any, pointer string) (string, error) {
	if pointer == "" || !strings.Contains(pointer, "=") {
		return pointer, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return "", fmt.Errorf("bad JSON pointer %q", pointer)
	}
	cur := doc
	toks := strings.Split(pointer[1:], "/")
	for i, tok := range toks {
		raw := strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
		switch c := cur.(type) {
		case map[string]any:
			cur = c[raw]
		case []any:
			if k, v, ok := strings.Cut(raw, "="); ok {
				found := -1
				for j, el := range c {
					if m, ok := el.(map[string]any); ok && fmt.Sprint(m[k]) == v {
						found = j
						break
					}
				}
				if found < 0 {
					return "", fmt.Errorf("%s: no element with %s", pointer, raw)
				}
				toks[i] = strconv.Itoa(found)
				cur = c[found]
				continue
			}
			j, err := strconv.Atoi(raw)
			if err != nil || j < 0 || j >= len(c) {
				return "", fmt.Errorf("%s: bad index %q", pointer, raw)
			}
			cur = c[j]
		default:
			cur = nil
		}
	}
	return "/" + strings.Join(toks, "/"), nil
}

// Lookup reads the value at a pointer ("key=value" segments allowed) in an
// object fetched with kubectl; ok is false when the field is absent.
func Lookup(ctx context.Context, e env.Env, obj Object, pointer string) (any, bool, error) {
	doc, err := getObject(ctx, e, obj)
	if err != nil {
		return nil, false, err
	}
	p, err := ResolvePointer(doc, pointer)
	if err != nil {
		return nil, false, err
	}
	return lookup(doc, p)
}

// ReplaceText replaces the single occurrence of find in the string at pointer
// of obj with value, guarded by a test of the text it read (one retry on a
// concurrent write).
func ReplaceText(ctx context.Context, e env.Env, obj Object, pointer, find, value string) error {
	for attempt := 0; ; attempt++ {
		doc, err := getObject(ctx, e, obj)
		if err != nil {
			return err
		}
		p, err := ResolvePointer(doc, pointer)
		if err != nil {
			return err
		}
		text, ok := stringAt(doc, p)
		if !ok {
			return fmt.Errorf("%s/%s %s: not a string field", obj.Kind, obj.Name, pointer)
		}
		next, err := replaceOnce(text, find, value)
		if err != nil {
			return fmt.Errorf("%s/%s %s: %w", obj.Kind, obj.Name, pointer, err)
		}
		if err = applyOps(ctx, e, obj, []map[string]any{testOp(p, text), setOp(true, p, mustJSON(next))}); err == nil || attempt == 1 {
			return err
		}
	}
}

// Get fetches an object with kubectl as decoded JSON.
func Get(ctx context.Context, e env.Env, obj Object) (any, error) { return getObject(ctx, e, obj) }

// LookupIn reads the value at a pointer ("key=value" segments allowed) of a
// decoded object; found is false when the field (or a selected element) is absent.
func LookupIn(doc any, pointer string) (any, bool, error) {
	p, err := ResolvePointer(doc, pointer)
	if err != nil {
		return nil, false, nil
	}
	return lookup(doc, p)
}

// Holds reports whether got holds want (see containsValue): objects need the
// wanted keys, lists the same length with elements that hold the wanted ones.
func Holds(got, want any) bool { return containsValue(got, want) }

// HasState reports whether a capture exists at statePath.
func HasState(statePath string) bool {
	_, err := os.Stat(statePath)
	return err == nil
}

// JSONEqual compares two JSON documents by value; empty and null both mean absent.
func JSONEqual(a, b json.RawMessage) bool {
	absent := func(r json.RawMessage) bool {
		s := string(bytes.TrimSpace(r))
		return s == "" || s == "null"
	}
	if absent(a) || absent(b) {
		return absent(a) && absent(b)
	}
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// PatchPreFault reads whether the object already holds, in every captured
// field, exactly the value it had before the inject (someone restored it),
// and when it was last written (the newest time in its managedFields; zero
// when it has none). known is false when nothing was captured or the object
// is gone. A substring replace is at its prior state when the text holds the
// old substring once and the new one nowhere; an inner key when it holds its
// prior literal; any other field when it equals its prior value (or is
// absent, when it did not exist).
func PatchPreFault(ctx context.Context, e env.Env, statePath string) (at bool, written time.Time, known bool, err error) {
	var st patchState
	have, err := LoadState(statePath, &st)
	if err != nil || !have {
		return false, time.Time{}, false, err
	}
	out, err := e.Kubectl(ctx, st.Object.args("get", "-o", "json", "--show-managed-fields")...)
	if err != nil {
		return false, time.Time{}, false, IgnoreNotFound(err)
	}
	var doc any
	if err := json.Unmarshal(out, &doc); err != nil {
		return false, time.Time{}, false, fmt.Errorf("parse %s/%s: %w", st.Object.Kind, st.Object.Name, err)
	}
	at = true
	for _, f := range st.Fields {
		if !holdsBefore(doc, f) {
			at = false
			break
		}
	}
	return at, lastWrite(doc), true, nil
}

// holdsBefore: the field holds the value it had before the inject.
func holdsBefore(doc any, f fieldState) bool {
	cur, ok, err := lookup(doc, f.Path)
	if err != nil {
		return false
	}
	switch {
	case f.Sub != nil:
		text, isStr := cur.(string)
		return ok && isStr && strings.Count(text, f.Sub.Old) == 1 && !strings.Contains(text, f.Sub.New)
	case f.Inner != nil:
		text, isStr := cur.(string)
		if !ok || !isStr {
			return false
		}
		en, found, err := configkey.Lookup(configkey.Format(f.Inner.Format), text, f.Inner.Path)
		return err == nil && found && en.Literal == f.Inner.Before
	case !f.Existed:
		return !ok
	}
	return ok && JSONEqual(mustJSON(cur), f.Before)
}

// lastWrite is the newest managedFields time of a decoded object (zero: none).
func lastWrite(doc any) time.Time {
	var newest time.Time
	mf, _, _ := lookup(doc, "/metadata/managedFields")
	list, _ := mf.([]any)
	for _, m := range list {
		entry, _ := m.(map[string]any)
		s, _ := entry["time"].(string)
		if t, err := time.Parse(time.RFC3339, s); err == nil && t.After(newest) {
			newest = t
		}
	}
	return newest
}
