package composite

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"

	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Composer turns a composite entry into instances, choosing each member from
// the pool of template instances (from `sdobench instances`). Composers are
// registered like actions; an entry names its composer. Every instance a
// composer returns must pass Instance.Check (use Accept).
type Composer interface {
	Name() string
	Describe() string
	Compose(en *Entry, pool []template.Instance, seed int64) ([]Instance, []Skipped)
}

// Skipped is a composite entry that produced nothing, and why.
type Skipped struct {
	Composite string `json:"composite"`
	Reason    string `json:"reason"`
}

var (
	cmu       sync.Mutex
	composers = map[string]Composer{}
)

// RegisterComposer adds a composer. It panics on a duplicate or empty name.
func RegisterComposer(c Composer) {
	cmu.Lock()
	defer cmu.Unlock()
	if c.Name() == "" {
		panic("composite: composer without a name")
	}
	if _, ok := composers[c.Name()]; ok {
		panic("composite: duplicate composer " + c.Name())
	}
	composers[c.Name()] = c
}

// GetComposer looks a composer up by name.
func GetComposer(name string) (Composer, bool) {
	cmu.Lock()
	defer cmu.Unlock()
	c, ok := composers[name]
	return c, ok
}

// ComposerNames lists the registered composers.
func ComposerNames() []string {
	cmu.Lock()
	defer cmu.Unlock()
	var out []string
	for n := range composers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Composers returns the registered composers sorted by name.
func Composers() []Composer {
	var out []Composer
	for _, n := range ComposerNames() {
		c, _ := GetComposer(n)
		out = append(out, c)
	}
	return out
}

// Compose expands one entry with its composer.
func Compose(en *Entry, pool []template.Instance, seed int64) ([]Instance, []Skipped) {
	c, ok := GetComposer(en.ComposerName())
	if !ok {
		return nil, []Skipped{{en.Name, "no composer " + en.ComposerName()}}
	}
	return c.Compose(en, pool, seed)
}

// Expand expands every entry over the pool.
func Expand(entries []*Entry, pool []template.Instance, seed int64) ([]Instance, []Skipped) {
	var out []Instance
	var skipped []Skipped
	for _, en := range entries {
		ins, sk := Compose(en, pool, seed)
		out = append(out, ins...)
		skipped = append(skipped, sk...)
	}
	return out, skipped
}

// Candidates lists, for each member of en, the pool instances it may be (with
// the member's parameters applied), sorted by ID. A member with none makes
// the second result name it.
func Candidates(en *Entry, pool []template.Instance) ([][]template.Instance, string) {
	out := make([][]template.Instance, len(en.Members))
	for i, m := range en.Members {
		seen := map[string]bool{}
		for _, in := range pool {
			if !m.matchTemplate(in.Template) || !m.matchTarget(in.Target.ID) {
				continue
			}
			if len(m.Params) > 0 {
				params := map[string]float64{}
				for k, v := range in.Params {
					params[k] = v
				}
				for k, v := range m.Params {
					params[k] = v
				}
				t, _ := template.Get(in.Template)
				x, err := template.New(t, in.Target, params, in.Content)
				if err != nil {
					continue
				}
				in = x
			}
			if !seen[in.ID()] {
				seen[in.ID()] = true
				out[i] = append(out[i], in)
			}
		}
		sort.Slice(out[i], func(a, b int) bool { return out[i][a].ID() < out[i][b].ID() })
		if len(out[i]) == 0 {
			return nil, m.Name
		}
	}
	return out, ""
}

// Build makes the composite instance of en with the chosen member instances.
func Build(en *Entry, chosen []template.Instance) Instance {
	in := Instance{Composite: en.Name}
	for i, m := range en.Members {
		in.Members = append(in.Members, Member{Name: m.Name, Role: m.Role(), Instance: chosen[i],
			After: m.After, AfterActive: m.AfterActive, ApartFrom: m.ApartFrom})
	}
	return in
}

// tally counts why combinations were refused, for the skip reason.
type tally map[string]int

func (t tally) add(err error) {
	msg := err.Error()
	if i := strings.Index(msg, "conflict: "); i >= 0 {
		msg = strings.SplitN(msg[i+len("conflict: "):], " ", 2)[0]
	} else if strings.Contains(msg, "must be apart") {
		msg = "apart_from"
	}
	t[msg]++
}

func (t tally) String() string {
	var parts []string
	for k, v := range t {
		parts = append(parts, fmt.Sprintf("%s x%d", k, v))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// checkNS is the namespace footprints are resolved in while composing (they
// do not depend on it except through {{namespace}} bindings).
const checkNS = "compose"

// named takes the combinations in order (member by member, each candidate
// list sorted by ID) and keeps the first `limit` (default 1) that pass the
// checks. A named composite pinned to one target per member is thus exactly
// that composite.
type named struct{}

func (named) Name() string { return "named" }
func (named) Describe() string {
	return "the first combinations (in ID order) that pass the conflict and apart_from checks; args: limit (default 1)"
}

func (named) Compose(en *Entry, pool []template.Instance, _ int64) ([]Instance, []Skipped) {
	cands, missing := Candidates(en, pool)
	if missing != "" {
		return nil, []Skipped{{en.Name, "no instance for member " + missing}}
	}
	limit := en.Arg("limit", 1)
	var out []Instance
	why := tally{}
	idx := make([]int, len(cands))
	for tries := 0; tries < 100000 && len(out) < limit; tries++ {
		chosen := make([]template.Instance, len(cands))
		for i, k := range idx {
			chosen[i] = cands[i][k]
		}
		in := Build(en, chosen)
		if err := in.Check(checkNS); err != nil {
			why.add(err)
		} else {
			out = append(out, in)
		}
		// next combination (odometer, last member fastest)
		i := len(idx) - 1
		for ; i >= 0; i-- {
			if idx[i]++; idx[i] < len(cands[i]) {
				break
			}
			idx[i] = 0
		}
		if i < 0 {
			break
		}
	}
	if len(out) == 0 {
		return nil, []Skipped{{en.Name, "every combination was refused: " + why.String()}}
	}
	return out, nil
}

// random draws combinations at random (seeded by the suite's seed and the
// entry's name) and keeps `count` (default 3) distinct ones that pass the
// checks.
type random struct{}

func (random) Name() string { return "random" }
func (random) Describe() string {
	return "random combinations drawn with the seed that pass the conflict and apart_from checks; args: count (default 3)"
}

func (random) Compose(en *Entry, pool []template.Instance, seed int64) ([]Instance, []Skipped) {
	cands, missing := Candidates(en, pool)
	if missing != "" {
		return nil, []Skipped{{en.Name, "no instance for member " + missing}}
	}
	h := fnv.New64a()
	h.Write([]byte(en.Name))
	rng := rand.New(rand.NewPCG(uint64(seed), h.Sum64()))
	count := en.Arg("count", 3)
	var out []Instance
	seen := map[string]bool{}
	why := tally{}
	for tries := 0; tries < 200*count && len(out) < count; tries++ {
		chosen := make([]template.Instance, len(cands))
		for i, c := range cands {
			chosen[i] = c[rng.IntN(len(c))]
		}
		in := Build(en, chosen)
		if seen[in.ID()] {
			continue
		}
		seen[in.ID()] = true
		if err := in.Check(checkNS); err != nil {
			why.add(err)
			continue
		}
		out = append(out, in)
	}
	if len(out) == 0 {
		return nil, []Skipped{{en.Name, "no drawn combination passed: " + why.String()}}
	}
	return out, nil
}

func init() {
	RegisterComposer(named{})
	RegisterComposer(random{})
	RegisterComposer(draw{}) // draw.go
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
