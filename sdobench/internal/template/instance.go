package template

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// Instance is one entry applied to one target with parameter values. It is
// plain JSON and stands alone (the whole target is kept).
type Instance struct {
	Template string             `json:"template"`
	Target   targets.Target     `json:"target"`
	Params   map[string]float64 `json:"params"`
	Content  json.RawMessage    `json:"content,omitempty"`
	// Triggers is this instance's measured trigger set (fault admit or fault
	// triggers write it into the instances file); it wins over the entry's.
	// It is not part of the ID: it does not change what the fault does.
	// null: not measured; []: latent, and nothing in the vocabulary sets it off.
	Triggers []string `json:"triggers"`
}

// ID names the instance: template@target, plus non-default parameters.
func (in Instance) ID() string {
	id := in.Template + "@" + in.Target.ID
	en, ok := Get(in.Template)
	if !ok {
		return id
	}
	var extra []string
	for _, p := range en.Params {
		if v, ok := in.Params[p.Name]; ok && v != p.Default {
			extra = append(extra, p.Name+"="+formatNum(v))
		}
	}
	if len(extra) > 0 {
		id += "?" + strings.Join(extra, ",")
	}
	return id
}

// ParseID splits "template@target?k=v,k=v" into its parts.
func ParseID(id string) (tmpl, target string, params map[string]float64, err error) {
	tmpl, rest, ok := strings.Cut(id, "@")
	if !ok || tmpl == "" || rest == "" {
		return "", "", nil, fmt.Errorf("instance ID %q: want template@target", id)
	}
	target, q, _ := strings.Cut(rest, "?")
	params = map[string]float64{}
	if q != "" {
		for _, kv := range strings.Split(q, ",") {
			k, v, ok := strings.Cut(kv, "=")
			f, err := strconv.ParseFloat(v, 64)
			if !ok || k == "" || err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return "", "", nil, fmt.Errorf("instance ID %q: bad parameter %q", id, kv)
			}
			if _, dup := params[k]; dup {
				return "", "", nil, fmt.Errorf("instance ID %q: parameter %q given twice", id, k)
			}
			params[k] = f
		}
	}
	return tmpl, target, params, nil
}

func formatNum(v float64) string {
	if v == math.Trunc(v) {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%g", v)
}

// New builds and validates an instance; parameters default when missing.
func New(en *Entry, target targets.Target, params map[string]float64, content json.RawMessage) (Instance, error) {
	in := Instance{Template: en.Name, Target: target, Params: map[string]float64{}, Content: content}
	for _, p := range en.Params {
		in.Params[p.Name] = p.Default
	}
	for k, v := range params {
		in.Params[k] = v
	}
	return in, in.Validate()
}

// Validate checks that the entry exists and fits the target, that every
// parameter is known and in range, that needed content is there and that every
// action argument resolves to a valid value.
func (in Instance) Validate() error {
	en, ok := Get(in.Template)
	if !ok {
		return fmt.Errorf("unknown template %q (app-specific entries need --pack)", in.Template)
	}
	if !en.Matches(in.Target) {
		return fmt.Errorf("%s does not fit target %s", in.Template, in.Target.ID)
	}
	for k, v := range in.Params {
		p, ok := en.Param(k)
		if !ok {
			return fmt.Errorf("%s: unknown parameter %q", in.Template, k)
		}
		if math.IsNaN(v) || v < p.Min || v > p.Max {
			return fmt.Errorf("%s: %s=%v outside %v..%v", in.Template, k, v, p.Min, p.Max)
		}
		if p.Integer && v != math.Trunc(v) {
			return fmt.Errorf("%s: %s=%v must be a whole number", in.Template, k, v)
		}
	}
	if en.Content == Generated && len(in.Content) == 0 && en.ContentData == nil {
		return fmt.Errorf("%s needs %s content for %s", in.Template, en.Content, in.Target.ID)
	}
	_, err := in.Resolve("validate")
	return err
}

// Param returns a parameter value (the default when unset).
func (in Instance) Param(name string) float64 {
	if v, ok := in.Params[name]; ok {
		return v
	}
	if en, ok := Get(in.Template); ok {
		if p, ok := en.Param(name); ok {
			return p.Default
		}
	}
	return 0
}

// ResolvedStep is a step with its arguments bound.
type ResolvedStep struct {
	Action  action.Action
	Args    action.Args
	After   time.Duration
	For     time.Duration // a pulse: undone this long after it started (Step.For); 0 for a step that stays
	Prepare bool          // runs before the window (Step.Prepare)
}

// Resolved is an instance with every binding resolved for one namespace.
type Resolved struct {
	Entry      *Entry
	Steps      []ResolvedStep
	RootCause  RootCause
	Evidence   []Evidence
	Fixes      []Fix
	WrongFixes []WrongFix // recorded only
}

// Hash is a short neutral name for the instance: the first 10 hex digits of
// a SHA-256 of its ID, the same form as the content-hash tags of good builds.
// It names nothing ({{instance.hash}}), so what a decoy applies does not give
// it away.
func (in Instance) Hash() string { return IDHash(in.ID()) }

// IDHash is Hash for an instance ID.
func IDHash(id string) string {
	s := sha256.Sum256([]byte(id))
	return hex.EncodeToString(s[:])[:10]
}

// Footprint is what the instance touches in namespace ns: the footprints of
// its resolved steps (action.FootprintOf), sorted and unique.
func (in Instance) Footprint(ns string) ([]action.Mark, error) {
	r, err := in.Resolve(ns)
	if err != nil {
		return nil, err
	}
	var out []action.Mark
	for _, st := range r.Steps {
		out = append(out, action.FootprintOf(st.Action, st.Args)...)
	}
	return action.Normalize(out), nil
}

// ExecHosts are the workloads the instance runs commands in during a run:
// those its steps exec into (action.ExecHoster; prepare, inject and undo
// alike) and those its evidence checks exec or query in. Sorted, unique.
func (in Instance) ExecHosts(ns string) ([]string, error) {
	r, err := in.Resolve(ns)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	add := func(w string) {
		if w != "" && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	for _, st := range r.Steps {
		for _, w := range action.ExecHostsOf(st.Action, st.Args) {
			add(w)
		}
	}
	for _, ev := range r.Evidence {
		if ev.Exec != nil {
			add(ev.Exec.Workload)
		}
		if ev.Store != nil {
			add(ev.Store.Workload)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (in Instance) scope(en *Entry, ns string) (scope, error) {
	params := map[string]float64{}
	for _, p := range en.Params {
		params[p.Name] = in.Param(p.Name)
	}
	content := en.ContentData
	if len(in.Content) > 0 {
		if err := json.Unmarshal(in.Content, &content); err != nil {
			return scope{}, fmt.Errorf("%s content: %w", in.Template, err)
		}
	}
	return scope{target: in.Target, params: params, content: content, namespace: ns, hash: in.Hash()}, nil
}

// Resolve binds the entry's steps, root cause, evidence and fixes to the
// instance in namespace ns and checks every action's arguments.
func (in Instance) Resolve(ns string) (*Resolved, error) {
	en, ok := Get(in.Template)
	if !ok {
		return nil, fmt.Errorf("unknown template %q", in.Template)
	}
	s, err := in.scope(en, ns)
	if err != nil {
		return nil, err
	}
	r := &Resolved{Entry: en}
	for i, st := range en.steps() {
		a, _ := action.Get(st.Action)
		b, err := s.bind(st.Args)
		if err != nil {
			return nil, fmt.Errorf("%s step %d: %w", in.Template, i+1, err)
		}
		args := action.Args(b.(map[string]any))
		spec := a.Spec()
		for k, v := range args {
			if arg, ok := spec.Arg(k); ok && arg.Type == action.Path {
				if p, ok := v.(string); ok && p != "" {
					if p = expandPath(p); !filepath.IsAbs(p) {
						p = filepath.Join(en.Dir, p)
					}
					args[k] = p
				}
			}
		}
		args = spec.WithDefaults(args)
		if err := spec.CheckArgs(args); err != nil {
			return nil, fmt.Errorf("%s step %d: %w", in.Template, i+1, err)
		}
		if cc, ok := a.(action.CallChecker); ok {
			if err := cc.CheckCall(args); err != nil {
				return nil, fmt.Errorf("%s step %d: %w", in.Template, i+1, err)
			}
		}
		after, forD := en.stepTiming(st, in.Params)
		r.Steps = append(r.Steps, ResolvedStep{Action: a, Args: args, After: after, For: forD, Prepare: st.Prepare})
	}
	rc := en.RootCause
	for _, f := range []*string{&rc.Summary, &rc.Component} {
		if *f, err = s.bindString(*f); err != nil {
			return nil, fmt.Errorf("%s root_cause: %w", in.Template, err)
		}
	}
	if rc.Location == "" {
		rc.Location = en.Location
	}
	if rc.FaultType == "" {
		rc.FaultType = en.FaultType
	}
	r.RootCause = rc
	for _, ev := range en.Evidence {
		b, err := bindEvidence(s, ev)
		if err != nil {
			return nil, fmt.Errorf("%s evidence %q: %w", in.Template, ev.Signal, err)
		}
		r.Evidence = append(r.Evidence, b)
	}
	for _, f := range en.Fixes {
		name, err := s.bindString(f.Name)
		if err != nil {
			return nil, fmt.Errorf("%s fix %q: %w", in.Template, f.Name, err)
		}
		out := Fix{Name: name, Effect: f.Effect}
		for _, st := range f.Steps {
			k, err := s.bindStrings(st.Kubectl)
			if err != nil {
				return nil, fmt.Errorf("%s fix %q: %w", in.Template, f.Name, err)
			}
			var stdin any
			if st.Stdin != nil {
				if stdin, err = s.bind(st.Stdin); err != nil {
					return nil, fmt.Errorf("%s fix %q: %w", in.Template, f.Name, err)
				}
			}
			ck, err := s.bindConfigKey(st.ConfigKey, true)
			if err != nil {
				return nil, fmt.Errorf("%s fix %q: %w", in.Template, f.Name, err)
			}
			rp, err := s.bindReplace(st.Replace)
			if err != nil {
				return nil, fmt.Errorf("%s fix %q: %w", in.Template, f.Name, err)
			}
			out.Steps = append(out.Steps, FixStep{Kubectl: k, Stdin: stdin, Wait: st.Wait, ConfigKey: ck, Replace: rp})
		}
		r.Fixes = append(r.Fixes, out)
	}
	for _, d := range en.WrongFixes {
		out := WrongFix{Effect: d.Effect}
		if out.Name, err = s.bindString(d.Name); err == nil {
			out.Why, err = s.bindString(d.Why)
		}
		if err != nil {
			return nil, fmt.Errorf("%s wrong fix %q: %w", in.Template, d.Name, err)
		}
		for _, st := range d.Steps {
			k, err := s.bindStrings(st.Kubectl)
			if err != nil {
				return nil, fmt.Errorf("%s wrong fix %q: %w", in.Template, d.Name, err)
			}
			ck, err := s.bindConfigKey(st.ConfigKey, true)
			if err != nil {
				return nil, fmt.Errorf("%s wrong fix %q: %w", in.Template, d.Name, err)
			}
			rp, err := s.bindReplace(st.Replace)
			if err != nil {
				return nil, fmt.Errorf("%s wrong fix %q: %w", in.Template, d.Name, err)
			}
			out.Steps = append(out.Steps, FixStep{Kubectl: k, Wait: st.Wait, ConfigKey: ck, Replace: rp})
		}
		r.WrongFixes = append(r.WrongFixes, out)
	}
	return r, nil
}

// bindReplace binds the bindings in a text replace step (nil stays nil).
func (s scope) bindReplace(r *TextReplace) (*TextReplace, error) {
	if r == nil {
		return nil, nil
	}
	out := *r
	var err error
	for _, p := range []*string{&out.Object, &out.Path, &out.Find, &out.Value} {
		if err == nil {
			*p, err = s.bindString(*p)
		}
	}
	return &out, err
}

// bindConfigKey binds the bindings in a config key reference (nil stays nil);
// a value that is exactly one binding keeps its type.
func (s scope) bindConfigKey(c *ConfigKeyRef, withValue bool) (*ConfigKeyRef, error) {
	if c == nil {
		return nil, nil
	}
	out := *c
	var err error
	for _, p := range []*string{&out.Object, &out.Key, &out.Path, &out.Format} {
		if err == nil {
			*p, err = s.bindString(*p)
		}
	}
	if err == nil && withValue && out.Value != nil {
		out.Value, err = s.bind(out.Value)
	}
	return &out, err
}

func bindEvidence(s scope, ev Evidence) (Evidence, error) {
	var err error
	str := func(p *string) {
		if err == nil {
			*p, err = s.bindString(*p)
		}
	}
	str(&ev.Signal)
	str(&ev.Expect)
	if ev.Log != nil {
		l := *ev.Log
		str(&l.Workload)
		str(&l.Pattern)
		ev.Log = &l
	}
	if len(ev.Kubectl) > 0 && err == nil {
		ev.Kubectl, err = s.bindStrings(ev.Kubectl)
	}
	if ev.ConfigKey != nil && err == nil {
		ev.ConfigKey, err = s.bindConfigKey(ev.ConfigKey, false)
	}
	if ev.Store != nil {
		st := *ev.Store
		str(&st.Workload)
		str(&st.Database)
		str(&st.User)
		str(&st.Query)
		ev.Store = &st
	}
	if ev.Exec != nil {
		x := *ev.Exec
		str(&x.Workload)
		str(&x.Container)
		if err == nil {
			x.Command, err = s.bindStrings(x.Command)
		}
		if x.SlowerThanMS != nil && err == nil {
			x.SlowerThanMS, err = s.bind(x.SlowerThanMS)
		}
		ev.Exec = &x
	}
	return ev, err
}

// ContentEntry is one entry of a content file: material for one template on
// one target. Generated content belongs here only after an experiment
// confirmed it does what the template says.
type ContentEntry struct {
	Template string          `json:"template"`
	Target   string          `json:"target"`
	Kind     ContentKind     `json:"kind"`
	Note     string          `json:"note,omitempty"`
	Content  json.RawMessage `json:"content"`
}

// Skipped is a template and target that match but could not be instantiated.
type Skipped struct {
	Template string `json:"template"`
	Target   string `json:"target"`
	Reason   string `json:"reason"`
}

// Expand returns every entry x matching target instance with default
// parameters (a family, an entry with an Impact claim, at its strongest point:
// the claim is made for it, and a suite runs these). Entries that need generated content are instantiated only where
// the content file has an entry; the rest are listed as skipped.
func Expand(m *targets.Map, entries []*Entry, content []ContentEntry) ([]Instance, []Skipped) {
	supplied := map[[2]string]json.RawMessage{}
	for _, c := range content {
		supplied[[2]string{c.Template, c.Target}] = c.Content
	}
	var ins []Instance
	var skipped []Skipped
	for _, en := range entries {
		for _, tg := range m.Targets {
			if !en.Matches(tg) {
				continue
			}
			c := supplied[[2]string{en.Name, tg.ID}]
			if en.Content == Generated && len(c) == 0 && en.ContentData == nil {
				skipped = append(skipped, Skipped{en.Name, tg.ID, "no " + string(en.Content) + " content"})
				continue
			}
			var params map[string]float64
			if en.Impact != nil { // a family runs at the point its claim is about
				params, _ = en.Points()
			}
			in, err := New(en, tg, params, c)
			if err != nil {
				skipped = append(skipped, Skipped{en.Name, tg.ID, err.Error()})
				continue
			}
			ins = append(ins, in)
		}
	}
	return ins, skipped
}
