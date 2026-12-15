package journey

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"
)

// funcs are the template functions.
var funcs = map[string]bool{"uuid": true, "rand_int": true, "rand_float": true, "pick": true, "now_unix": true}

func isFunc(n string) bool { return funcs[n] }

// parts splits s into literal text and {{...}} actions.
func parts(s string) (lits []string, acts []string, err error) {
	for {
		i := strings.Index(s, "{{")
		if i < 0 {
			return append(lits, s), acts, nil
		}
		j := strings.Index(s[i:], "}}")
		if j < 0 {
			return nil, nil, fmt.Errorf("unterminated {{ in %q", s)
		}
		lits = append(lits, s[:i])
		acts = append(acts, strings.TrimSpace(s[i+2:i+j]))
		s = s[i+j+2:]
	}
}

// addArgs splits the arguments of {{add a b ...}}: integers or names.
func addArgs(args string) ([]string, error) {
	f := strings.Fields(args)
	if len(f) < 2 {
		return nil, fmt.Errorf("add needs at least two integers or names")
	}
	return f, nil
}

// addValue is {{add a b ...}}: the sum of integers and of names whose values are integers (a date one day after another).
func addValue(args string, get lookup) (string, error) {
	f, err := addArgs(args)
	if err != nil {
		return "", err
	}
	sum := 0
	for _, t := range f {
		n, err := strconv.Atoi(t)
		if err != nil {
			v, ok := get(t)
			if !ok {
				return "", fmt.Errorf("no value for %q", t)
			}
			if n, err = strconv.Atoi(v); err != nil {
				return "", fmt.Errorf("%q is %q, not an integer", t, v)
			}
		}
		sum += n
	}
	return strconv.Itoa(sum), nil
}

func splitAction(act string) (name, args string) {
	name, args, _ = strings.Cut(act, " ")
	return name, strings.TrimSpace(args)
}

// checkTemplate verifies s at load time: names are known and function
// arguments are valid.
func checkTemplate(s string, known map[string]bool) error {
	_, acts, err := parts(s)
	if err != nil {
		return err
	}
	for _, a := range acts {
		name, args := splitAction(a)
		if name == "" {
			return fmt.Errorf("empty {{}} in %q", s)
		}
		if name == "add" {
			f, err := addArgs(args)
			if err != nil {
				return fmt.Errorf("{{%s}}: %w", a, err)
			}
			for _, t := range f {
				if _, err := strconv.Atoi(t); err != nil && !known[t] {
					return fmt.Errorf("{{%s}}: unknown name %q", a, t)
				}
			}
			continue
		}
		if !isFunc(name) {
			if args != "" {
				return fmt.Errorf("{{%s}}: %q is not a function and takes no arguments", a, name)
			}
			if !known[name] {
				return fmt.Errorf("{{%s}}: unknown name %q", a, name)
			}
			continue
		}
		if _, err := callFunc(name, args, true, nil); err != nil {
			return fmt.Errorf("{{%s}}: %w", a, err)
		}
	}
	return nil
}

// randSrc is where the random template functions draw from: the global
// source (nil) or a checker's seeded one. uuid always uses the global source,
// so IDs never repeat across runs on a reused app.
type randSrc interface {
	IntN(n int) int
	Float64() float64
}

// seeded is a randSrc safe for concurrent requests.
type seeded struct {
	mu sync.Mutex
	r  *rand.Rand
}

func newSeeded(seed uint64) *seeded {
	return &seeded{r: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
}

func (s *seeded) IntN(n int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.IntN(n)
}

func (s *seeded) Float64() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.Float64()
}

type globalRand struct{}

func (globalRand) IntN(n int) int   { return rand.IntN(n) }
func (globalRand) Float64() float64 { return rand.Float64() }

// lookup finds a variable by name.
type lookup func(name string) (string, bool)

// render replaces every {{...}} in s. Each call of a random function gives a new value.
func render(s string, get lookup, rs randSrc) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	lits, acts, err := parts(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for i, a := range acts {
		b.WriteString(lits[i])
		name, args := splitAction(a)
		if name == "add" {
			v, err := addValue(args, get)
			if err != nil {
				return "", fmt.Errorf("{{%s}}: %w", a, err)
			}
			b.WriteString(v)
			continue
		}
		if isFunc(name) {
			v, err := callFunc(name, args, false, rs)
			if err != nil {
				return "", fmt.Errorf("{{%s}}: %w", a, err)
			}
			b.WriteString(v)
			continue
		}
		v, ok := get(name)
		if !ok {
			return "", fmt.Errorf("{{%s}}: no value for %q", a, name)
		}
		b.WriteString(v)
	}
	b.WriteString(lits[len(lits)-1])
	return b.String(), nil
}

func callFunc(name, args string, dry bool, rs randSrc) (string, error) {
	if rs == nil {
		rs = globalRand{}
	}
	switch name {
	case "uuid":
		if args != "" {
			return "", fmt.Errorf("uuid takes no arguments")
		}
		var b [16]byte
		for i := range b {
			b[i] = byte(rand.IntN(256))
		}
		b[6] = b[6]&0x0f | 0x40
		b[8] = b[8]&0x3f | 0x80
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
	case "now_unix":
		if args != "" {
			return "", fmt.Errorf("now_unix takes no arguments")
		}
		return strconv.FormatInt(time.Now().Unix(), 10), nil
	case "rand_int":
		f := strings.Fields(args)
		if len(f) != 2 {
			return "", fmt.Errorf("rand_int needs two integers")
		}
		a, err1 := strconv.Atoi(f[0])
		b, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil || b < a {
			return "", fmt.Errorf("rand_int needs integers a <= b")
		}
		return strconv.Itoa(a + rs.IntN(b-a+1)), nil
	case "rand_float":
		f := strings.Fields(args)
		if len(f) != 2 {
			return "", fmt.Errorf("rand_float needs two numbers")
		}
		a, err1 := strconv.ParseFloat(f[0], 64)
		b, err2 := strconv.ParseFloat(f[1], 64)
		if err1 != nil || err2 != nil || b < a {
			return "", fmt.Errorf("rand_float needs numbers a <= b")
		}
		return strconv.FormatFloat(a+rs.Float64()*(b-a), 'f', 6, 64), nil
	case "pick":
		var opts []string
		for _, o := range strings.Split(args, ",") {
			if o = strings.TrimSpace(o); o != "" {
				opts = append(opts, o)
			}
		}
		if len(opts) == 0 {
			return "", fmt.Errorf("pick needs a comma separated list")
		}
		return opts[rs.IntN(len(opts))], nil
	}
	return "", fmt.Errorf("unknown function %q", name)
}
