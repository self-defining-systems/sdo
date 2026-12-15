package composite

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Instance is one composite: a template instance per member, with its role
// and timing. It is plain JSON and stands alone, like template.Instance.
type Instance struct {
	Composite string `json:"composite"`
	// Problem, set by the draw composer, names one problem of the entry:
	// "<pool>/s<seed>/k<K>" (the pool, the draw's seed, its member count).
	Problem string   `json:"problem,omitempty"`
	Members []Member `json:"members"`
}

// Member is one member of a composite instance.
type Member struct {
	Name        string            `json:"name"`
	Role        string            `json:"role"` // fault.RoleFault or fault.RoleDecoy
	Instance    template.Instance `json:"instance"`
	After       string            `json:"after,omitempty"`
	AfterActive string            `json:"after_active,omitempty"`
	ApartFrom   []string          `json:"apart_from,omitempty"`
}

// ID names the composite instance: name[member ID&member ID...], or
// name/problem[...] when it has a Problem. A run record's fault is this ID.
func (in Instance) ID() string {
	ids := make([]string, len(in.Members))
	for i, m := range in.Members {
		ids[i] = m.Instance.ID()
	}
	name := in.Composite
	if in.Problem != "" {
		name += "/" + in.Problem
	}
	return name + "[" + strings.Join(ids, "&") + "]"
}

// IsID reports whether s is a composite instance ID.
func IsID(s string) bool {
	i := strings.Index(s, "[")
	return i > 0 && strings.HasSuffix(s, "]") && !strings.Contains(s[:i], "@")
}

// IsSpec reports whether a job's instance JSON is a composite instance.
func IsSpec(b []byte) bool {
	var probe struct {
		Composite string `json:"composite"`
	}
	return json.Unmarshal(b, &probe) == nil && probe.Composite != ""
}

// Check validates the instance for namespace ns: every member instance
// validates and has the role its template has, the timing names earlier
// members, members are distinct, apart_from holds and no two members
// conflict under the rules.
func (in Instance) Check(ns string) error {
	// One member is allowed: the first take of a drawn problem (k1).
	if len(in.Members) < 1 {
		return fmt.Errorf("%s: no members", in.Composite)
	}
	faults := 0
	pos := map[string]int{}
	for i, m := range in.Members {
		if err := m.Instance.Validate(); err != nil {
			return fmt.Errorf("member %s: %w", m.Name, err)
		}
		en, _ := template.Get(m.Instance.Template)
		if en.RoleOf() != m.Role {
			return fmt.Errorf("member %s: role %q, but %s is a %s", m.Name, m.Role, en.Name, en.RoleOf())
		}
		if m.Role == fault.RoleFault {
			faults++
		}
		if _, dup := pos[m.Name]; dup {
			return fmt.Errorf("member %s: duplicate name", m.Name)
		}
		if m.After != "" {
			if _, err := time.ParseDuration(m.After); err != nil {
				return fmt.Errorf("member %s: after %q", m.Name, m.After)
			}
		}
		if m.AfterActive != "" {
			if _, ok := pos[m.AfterActive]; !ok {
				return fmt.Errorf("member %s: after_active must name an earlier member", m.Name)
			}
		}
		pos[m.Name] = i
	}
	if faults == 0 {
		return fmt.Errorf("%s: no fault member", in.Composite)
	}
	for i, a := range in.Members {
		for _, b := range in.Members[i+1:] {
			if a.Instance.ID() == b.Instance.ID() {
				return fmt.Errorf("members %s and %s are the same instance", a.Name, b.Name)
			}
			h, err := Conflict(a.Instance, b.Instance, ns)
			if err != nil {
				return err
			}
			if h != nil {
				return fmt.Errorf("members %s and %s conflict: %s", a.Name, b.Name, h)
			}
		}
		for _, other := range a.ApartFrom {
			j, ok := pos[other]
			if !ok {
				return fmt.Errorf("member %s: apart_from names no member %q", a.Name, other)
			}
			ok, shared, err := apart(a.Instance, in.Members[j].Instance, ns)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("member %s must be apart from %s but both touch %s", a.Name, other, shared)
			}
		}
	}
	return nil
}

// Cause is a member's ground truth, for grading a diagnosis.
type Cause struct {
	Member    string             `json:"member"`
	Role      string             `json:"role"`
	RootCause template.RootCause `json:"root_cause"`
	GradeOn   string             `json:"grade_on"`
}

// Causes resolves every member's root cause in namespace ns (a decoy's says
// what it could be mistaken for).
func (in Instance) Causes(ns string) ([]Cause, error) {
	var out []Cause
	for _, m := range in.Members {
		r, err := m.Instance.Resolve(ns)
		if err != nil {
			return nil, err
		}
		out = append(out, Cause{Member: m.Name, Role: m.Role, RootCause: r.RootCause, GradeOn: r.Entry.Grade()})
	}
	return out, nil
}

// PerExtraFault is how much longer a composite's operator window is for each
// fault member after the first (decoys do not count).
const PerExtraFault = 60 * time.Second

// Window is the composite's operator window for a run whose base window is
// base: base + PerExtraFault x (fault members - 1), and at least the last
// fault member's arrival (`after`) plus base, so a staggered fault that
// arrives late still gets a whole base window. A composite with one fault
// member (and any decoys) arriving at the start keeps the base window.
func (in Instance) Window(base time.Duration) time.Duration {
	n := 0
	var last time.Duration
	for _, m := range in.Members {
		if m.Role != fault.RoleFault {
			continue
		}
		n++
		if d, err := time.ParseDuration(m.After); err == nil {
			last = max(last, d)
		}
	}
	w := base
	if n > 1 {
		w += time.Duration(n-1) * PerExtraFault
	}
	return max(w, last+base)
}
