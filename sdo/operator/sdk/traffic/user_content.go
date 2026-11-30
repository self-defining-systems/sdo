package traffic

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// textWords, textUnicode and the identifier shapes are what users write into
// free text: words, letters beyond ASCII, and identifiers they paste.
var (
	textWords   = []string{"note", "release", "fix", "update", "review", "deploy", "backlog", "draft", "plan", "meeting"}
	textUnicode = []string{"café", "naïve", "Straße", "façade", "Ελληνικά", "日本語", "Привет", "señal"}
)

func textIdentifier(rng *rand.Rand) string {
	switch rng.IntN(3) {
	case 0:
		return fmt.Sprintf("%016x%016x%08x", rng.Uint64(), rng.Uint64(), rng.Uint32())
	case 1:
		a, b := rng.Uint64(), rng.Uint64()
		return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", a>>32, a>>16&0xffff, a&0xffff, b>>48, b&0xffffffffffff)
	}
	return fmt.Sprintf("org.example%d.%s-%s_v%d", rng.IntN(100), textWords[rng.IntN(len(textWords))], textWords[rng.IntN(len(textWords))], rng.IntN(10))
}

// textParam is the Param of Text.
type textParam struct {
	prefix string
	max    int
}

// Text is free text the size and shape users write: prefix, UniqueWidth hex
// digits (as Unique, so the value is the iteration's own and a prefix search
// finds it), then words, an identifier users paste (a commit-like digest, a
// UUID or a dotted package-like name) and letters beyond ASCII, single
// spaced. Its length in characters is max on a quarter of the iterations and
// otherwise uniform up to max, so set max to the field's own limit, read in
// the application's source or schema (a column size, a validation rule), not
// a guess. A length cap, a check constraint, or a rewrite of identifiers or
// non-ASCII text that a short synthetic name passes then fails the probe.
// The value sent is kept in State under the parameter's name, so a later
// check compares the read back with what was sent ("{name}"), never with the
// write's own answer, which may already be the rewritten value. Use it for
// titles, descriptions, comments and messages, not for slugs, paths or
// other fields with a format.
func Text(prefix string, max int) Param { return textParam{prefix: prefix, max: max} }

func (p textParam) keepsValue() {}

func (p textParam) Value(rng *rand.Rand, _ State, _ map[string]string) (string, error) {
	head := fmt.Sprintf("%s%0*x", p.prefix, UniqueWidth, rng.Uint64())
	floor := utf8.RuneCountInString(head)
	if p.max < floor {
		return "", fmt.Errorf("Text max %d is shorter than its prefix and unique token (%d characters)", p.max, floor)
	}
	length := p.max
	if rng.IntN(4) != 0 {
		length = floor + rng.IntN(p.max-floor+1)
	}
	words := []string{head}
	extra := []string{textIdentifier(rng), textUnicode[rng.IntN(len(textUnicode))]}
	size := floor
	for size < length {
		var word string
		switch {
		case len(extra) > 0:
			word, extra = extra[0], extra[1:]
		case rng.IntN(5) == 0:
			word = textUnicode[rng.IntN(len(textUnicode))]
		case rng.IntN(7) == 0:
			word = textIdentifier(rng)
		default:
			word = textWords[rng.IntN(len(textWords))]
		}
		words = append(words, word)
		size += 1 + utf8.RuneCountInString(word)
	}
	runes := []rune(strings.Join(words, " "))[:length]
	if runes[len(runes)-1] == ' ' {
		runes[len(runes)-1] = 'x'
	}
	return string(runes), nil
}

// keptParam is a Param whose generated value Generate also keeps in State
// under the parameter's name.
type keptParam interface{ keepsValue() }

// LaterEndpoint is a read sent again once a delay passed. See Later.
type LaterEndpoint struct {
	Endpoint Endpoint
	After    time.Duration
}

// Later wraps a read of what an earlier step wrote, to be sent once after
// waits (bounded by the iteration's deadline): users read their records again
// later, and an application that rewrites, truncates or loses a record
// seconds after the write answered (a hook, a background job, a delayed
// policy) passes an immediate read back but fails this one. Use the same
// checks as the immediate read. Only a GET or HEAD may be wrapped. The wait
// is not part of the sample's latency; it lengthens the iteration, so keep it
// to seconds and under the workload's iterationTimeout.
func Later(endpoint Endpoint, after time.Duration) *LaterEndpoint {
	return &LaterEndpoint{Endpoint: endpoint, After: after}
}

// Build builds the wrapped read and refuses anything but GET or HEAD.
func (l *LaterEndpoint) Build(ctx context.Context, rng *rand.Rand, state State) (Request, error) {
	if l == nil || l.Endpoint == nil {
		return Request{}, fmt.Errorf("a later step needs the read it sends")
	}
	request, err := l.Endpoint.Build(ctx, rng, state)
	if err != nil {
		return Request{}, err
	}
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		return Request{}, fmt.Errorf("a later step reads what an earlier step wrote, so it must be a GET or HEAD, not %s", request.Method)
	}
	return request, nil
}

// Check is the wrapped read's check.
func (l *LaterEndpoint) Check(response Response, state State) Verdict {
	return l.Endpoint.Check(response, state)
}

// usesText reports whether any parameter of params is a Text.
func usesText(params ...Params) bool {
	for _, p := range params {
		for _, param := range p {
			if _, ok := param.(textParam); ok {
				return true
			}
		}
	}
	return false
}
