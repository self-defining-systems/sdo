package composite

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// drawBudget caps the pair checks one draw may spend searching for a
// conflict-free set of members.
const drawBudget = 50000

// draw draws one conflict-free set of members per seed (members in a fixed
// seeded order, backtracking when a member has no candidate left) and emits
// every take of it: the first K members for K = 1..len(members), so the
// K-member problem is a subset of the K+1-member one. Args: count (default 1)
// draws, with seeds seed, seed+1, ...; the entry's members are the largest
// take. Each instance's Problem is "<pool>/s<seed>/k<K>".
//
// Optional args (DrawOptions; all off by default):
//   - stagger_min, stagger_max (seconds): member i > 1 arrives a seeded
//     delay in [min, max] after member i-1 (`after`, from the first inject);
//   - mask (1): each later member prefers, in seeded order, candidates whose
//     template's impact journeys are all hurt by an earlier member (masked),
//     then ones that overlap them (similar symptoms);
//   - decoy (1): one seeded decoy instance from the pool, apart from every
//     fault member and conflict-free with them, joins every take as member
//     "decoy", arriving at a seeded time before member 2.
type draw struct{}

// DrawOptions are the draw composer's optional args.
type DrawOptions struct {
	StaggerMin, StaggerMax time.Duration
	Mask, Decoy            bool
}

// DrawOptionsOf reads the draw options from an entry's args.
func DrawOptionsOf(en *Entry) DrawOptions {
	o := DrawOptions{Mask: en.Arg("mask", 0) == 1, Decoy: en.Arg("decoy", 0) == 1}
	if mx := en.Arg("stagger_max", 0); mx > 0 {
		mn := min(en.Arg("stagger_min", 0), mx)
		o.StaggerMin, o.StaggerMax = time.Duration(mn)*time.Second, time.Duration(mx)*time.Second
	}
	return o
}

// DecoyMember is the name of the decoy member a draw adds (arg decoy).
const DecoyMember = "decoy"

func (draw) Name() string { return "draw" }
func (draw) Describe() string {
	return "per seed one conflict-free draw of every member, emitted as nested takes k1..kN (first K members); args: count (default 1) seeds from --seed; optional stagger_min/stagger_max (s between arrivals), mask (1: prefer overlapping journeys), decoy (1: add a seeded decoy)"
}

func (draw) Compose(en *Entry, pool []template.Instance, seed int64) ([]Instance, []Skipped) {
	cands, missing := Candidates(en, pool)
	if missing != "" {
		return nil, []Skipped{{en.Name, "no instance for member " + missing}}
	}
	label := PoolLabel(pool)
	opt := DrawOptionsOf(en)
	var out []Instance
	var skipped []Skipped
	for i := range en.Arg("count", 1) {
		s := seed + int64(i)
		chosen, why := drawWith(en, cands, s, opt.Mask)
		if chosen == nil {
			skipped = append(skipped, Skipped{en.Name, fmt.Sprintf("seed %d: no conflict-free draw of %d members: %s", s, len(en.Members), why)})
			continue
		}
		afters := arrivals(en, s, opt)
		var decoy *Member
		if opt.Decoy {
			d, why := drawDecoy(en, pool, chosen, s)
			if d == nil {
				skipped = append(skipped, Skipped{en.Name, fmt.Sprintf("seed %d: no decoy apart from every member: %s", s, why)})
				continue
			}
			names := make([]string, len(en.Members))
			for j, m := range en.Members {
				names[j] = m.Name
			}
			decoy = &Member{Name: DecoyMember, Role: fault.RoleDecoy, Instance: *d, After: decoyAfter(en, afters, s, opt), ApartFrom: names}
		}
		for k := 1; k <= len(chosen); k++ {
			in := Take(en, chosen, k)
			for j := range in.Members {
				in.Members[j].After = afters[j]
			}
			if decoy != nil {
				d := *decoy
				d.ApartFrom = d.ApartFrom[:k]
				in.Members = append(in.Members, d)
			}
			in.Problem = fmt.Sprintf("%s/s%d/k%d", label, s, k)
			if err := in.Check(checkNS); err != nil { // cannot happen: pairs were checked
				skipped = append(skipped, Skipped{en.Name, fmt.Sprintf("seed %d k%d: %v", s, k, err)})
				continue
			}
			out = append(out, in)
		}
	}
	return out, skipped
}

// Take is the composite of the first k members of en with the chosen
// instances (apart_from limited to those k members).
func Take(en *Entry, chosen []template.Instance, k int) Instance {
	sub := *en
	sub.Members = make([]MemberSpec, k)
	for i, m := range en.Members[:k] {
		m.ApartFrom = nil
		for _, a := range en.Members[i].ApartFrom {
			for _, x := range en.Members[:k] {
				if x.Name == a {
					m.ApartFrom = append(m.ApartFrom, a)
				}
			}
		}
		sub.Members[i] = m
	}
	return Build(&sub, chosen[:k])
}

// Draw picks one instance per member from cands (Candidates), each member in
// turn from its candidates in a seeded order, so that no two picks are the
// same instance, conflict under the rules or break an apart_from. It
// backtracks when a member has nothing left, within drawBudget pair checks.
// It returns nil and the refusal tally when no draw was found.
func Draw(en *Entry, cands [][]template.Instance, seed int64) ([]template.Instance, string) {
	return drawWith(en, cands, seed, false)
}

// rngFor is the seeded generator of one stream of an entry's draw: the same
// entry, seed and stream always give the same numbers, and streams are
// independent (turning the decoy on does not change the faults or delays).
func rngFor(en *Entry, seed int64, stream string) *rand.Rand {
	h := fnv.New64a()
	h.Write([]byte(en.Name))
	if stream != "" {
		h.Write([]byte{0})
		h.Write([]byte(stream))
	}
	return rand.New(rand.NewPCG(uint64(seed), h.Sum64()))
}

// arrivals are the members' `after` offsets: none without a stagger, else
// member 1 at 0 and each later member a seeded delay in [StaggerMin,
// StaggerMax] (whole seconds) after the previous one.
func arrivals(en *Entry, seed int64, o DrawOptions) []string {
	out := make([]string, len(en.Members))
	for i, m := range en.Members {
		out[i] = m.After
	}
	if o.StaggerMax <= 0 {
		return out
	}
	rng := rngFor(en, seed, "stagger")
	lo, hi := int64(o.StaggerMin/time.Second), int64(o.StaggerMax/time.Second)
	var at int64
	for i := range out {
		if i > 0 {
			at += lo + rng.Int64N(hi-lo+1)
		}
		out[i] = ""
		if at > 0 {
			out[i] = fmt.Sprintf("%ds", at)
		}
	}
	return out
}

// decoyAfter is the decoy's seeded arrival: in [0, member 2's arrival), so
// it is a recent change when the symptoms start (with member 1 without a
// stagger).
func decoyAfter(en *Entry, afters []string, seed int64, o DrawOptions) string {
	if o.StaggerMax <= 0 || len(afters) < 2 {
		return ""
	}
	d, err := time.ParseDuration(afters[1])
	if err != nil || d < time.Second {
		return ""
	}
	if at := rngFor(en, seed, "decoy-at").Int64N(int64(d / time.Second)); at > 0 {
		return fmt.Sprintf("%ds", at)
	}
	return ""
}

// drawDecoy picks, in a seeded order, a decoy instance of the pool apart
// from every chosen member and in conflict with none.
func drawDecoy(en *Entry, pool []template.Instance, chosen []template.Instance, seed int64) (*template.Instance, string) {
	var cands []template.Instance
	seen := map[string]bool{}
	for _, in := range pool {
		t, ok := template.Get(in.Template)
		if !ok || t.RoleOf() != fault.RoleDecoy || seen[in.ID()] {
			continue
		}
		seen[in.ID()] = true
		cands = append(cands, in)
	}
	if len(cands) == 0 {
		return nil, "the pool has no decoy instance"
	}
	sort.Slice(cands, func(a, b int) bool { return cands[a].ID() < cands[b].ID() })
	why := tally{}
	for _, k := range rngFor(en, seed, "decoy").Perm(len(cands)) {
		c := cands[k]
		ok := true
		for _, o := range chosen {
			hit, err := Conflict(o, c, checkNS)
			if err != nil {
				why.add(err)
				ok = false
				break
			}
			if hit != nil {
				why[hit.Rule]++
				ok = false
				break
			}
			if apartOK, _, err := apart(c, o, checkNS); err != nil || !apartOK {
				why["apart_from"]++
				ok = false
				break
			}
		}
		if ok {
			return &c, ""
		}
	}
	return nil, why.String()
}

// Journeys are the journeys an instance's template claims to hurt (its
// impact; none for a generic template).
func Journeys(in template.Instance) []string {
	t, ok := template.Get(in.Template)
	if !ok || t.Impact == nil {
		return nil
	}
	return t.Impact.Journeys
}

// maskTier ranks how well c hides behind the chosen members' symptoms: 0
// when every journey it hurts is one an earlier member hurts (masked), 1 when
// some are (overlapping), 2 otherwise (or no journeys known).
func maskTier(chosen []template.Instance, c template.Instance) int {
	js := Journeys(c)
	if len(js) == 0 {
		return 2
	}
	seen := map[string]bool{}
	for _, o := range chosen {
		for _, j := range Journeys(o) {
			seen[j] = true
		}
	}
	n := 0
	for _, j := range js {
		if seen[j] {
			n++
		}
	}
	switch {
	case n == len(js):
		return 0
	case n > 0:
		return 1
	}
	return 2
}

// drawWith is Draw; with mask, each later member tries its candidates by
// maskTier (masked, then overlapping, then the rest), each tier in the seeded
// order.
func drawWith(en *Entry, cands [][]template.Instance, seed int64, mask bool) ([]template.Instance, string) {
	rng := rngFor(en, seed, "")
	orders := make([][]int, len(cands))
	for i, c := range cands {
		orders[i] = rng.Perm(len(c))
	}
	why := tally{}
	checks := 0
	pos := map[string]int{}
	for i, m := range en.Members {
		pos[m.Name] = i
	}
	mustApart := func(i, j int) bool {
		for _, a := range en.Members[i].ApartFrom {
			if pos[a] == j {
				return true
			}
		}
		for _, a := range en.Members[j].ApartFrom {
			if pos[a] == i {
				return true
			}
		}
		return false
	}
	fits := func(chosen []template.Instance, c template.Instance) bool {
		i := len(chosen)
		for j, o := range chosen {
			checks++
			if o.ID() == c.ID() {
				why["same instance"]++
				return false
			}
			hit, err := Conflict(o, c, checkNS)
			if err != nil {
				why.add(err)
				return false
			}
			if hit != nil {
				why[hit.Rule]++
				return false
			}
			if mustApart(i, j) {
				ok, _, err := apart(c, o, checkNS)
				if err != nil {
					why.add(err)
					return false
				}
				if !ok {
					why["apart_from"]++
					return false
				}
			}
		}
		return true
	}
	var chosen []template.Instance
	var dfs func(i int) bool
	dfs = func(i int) bool {
		if i == len(cands) {
			return true
		}
		order := orders[i]
		if mask && i > 0 {
			var tiers [3][]int
			for _, k := range order {
				t := maskTier(chosen, cands[i][k])
				tiers[t] = append(tiers[t], k)
			}
			order = slices.Concat(tiers[0], tiers[1], tiers[2])
		}
		for _, k := range order {
			if checks >= drawBudget {
				return false
			}
			c := cands[i][k]
			if !fits(chosen, c) {
				continue
			}
			chosen = append(chosen, c)
			if dfs(i + 1) {
				return true
			}
			chosen = chosen[:len(chosen)-1]
		}
		return false
	}
	if dfs(0) {
		return chosen, ""
	}
	s := why.String()
	if checks >= drawBudget {
		s += fmt.Sprintf(" (search stopped after %d pair checks)", drawBudget)
	}
	return nil, s
}

// PoolLabel names a pool by its instances: "p" and eight hex digits of a hash
// of the sorted instance IDs, so the same pool always has the same label.
func PoolLabel(pool []template.Instance) string {
	ids := make([]string, len(pool))
	for i, in := range pool {
		ids[i] = in.ID()
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	return "p" + hex.EncodeToString(sum[:4])
}

// NameProblems prefixes each drawn instance's Problem with the app's name
// ("<app>-p<hash>/s<seed>/k<K>"), so its ID names the app as well as the pool.
func NameProblems(ins []Instance, app string) {
	if app == "" {
		return
	}
	for i := range ins {
		if ins[i].Problem != "" && !strings.HasPrefix(ins[i].Problem, app+"-") {
			ins[i].Problem = app + "-" + ins[i].Problem
		}
	}
}
