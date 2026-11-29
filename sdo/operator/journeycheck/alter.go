package journeycheck

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"sdo.dev/operator/sdk/traffic"
)

// alterations are the wrong answers given to each read: no body, the last
// element missing, the probe's own text changed, and the answer the same request
// got in an earlier run. (That an error status is noticed is an offline rule.)
var alterations = []string{"empty", "drop", "text", "stale"}

var variable = regexp.MustCompile(`[0-9a-f]{16,}|\d+`)

// alterer passes requests through and alters the answer of one distinct
// request of an iteration, every time it is sent (a step that waits for its
// effect sends the same request again).
type alterer struct {
	client   traffic.Doer
	marker   string
	previous map[int][]byte
	write    map[int]bool
	// clean is every answer each distinct request got in the clean runs.
	clean map[int][][]byte

	mu      sync.Mutex
	step    int
	kind    string
	seen    []string
	applied bool
	line    string
}

// passThrough is the start step of an iteration that neither records nor
// alters anything: a second prober finishing its setup.
const passThrough = -2

func (a *alterer) start(step int, kind string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.step, a.kind, a.seen, a.applied, a.line = step, kind, nil, false, ""
}

// index is which distinct request of the iteration this is. Consecutive reads
// of one URL are one step (it polls); every write is its own.
func (a *alterer) index(r *http.Request) int {
	key := r.Method + " " + variable.ReplaceAllString(r.URL.RequestURI(), "N")
	if n := len(a.seen); n > 0 && a.seen[n-1] == key && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return n - 1
	}
	a.seen = append(a.seen, key)
	return len(a.seen) - 1
}

// Do implements traffic.Doer.
func (a *alterer) Do(r *http.Request) (*http.Response, error) {
	a.mu.Lock()
	at, step, kind := a.index(r), a.step, a.kind
	a.mu.Unlock()
	response, err := a.client.Do(r)
	if err != nil {
		return response, err
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, traffic.MaxResponseBody+1))
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if step == -1 {
		a.write[at] = r.Method != http.MethodGet && r.Method != http.MethodHead
		if _, ok := a.previous[at]; !ok {
			a.previous[at] = body
		}
		a.clean[at] = append(a.clean[at], body)
	}
	if at == step {
		altered := alter(kind, body, a.marker, a.previous[at])
		if !bytes.Equal(altered, body) {
			a.applied, a.line = true, r.Method+" "+r.URL.Path
			body = altered
		}
	}
	response.Body, response.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	response.Header.Del("Content-Length")
	return response, nil
}

// changes reports whether the wrong answer kind differs from an answer the
// distinct request at step got in a clean run: one that never does (no list
// to shorten, no marker to change, the same answer every time) judges nothing.
func (a *alterer) changes(step int, kind string) bool {
	for _, body := range a.clean[step] {
		if !bytes.Equal(alter(kind, body, a.marker, a.previous[step]), body) {
			return true
		}
	}
	return false
}

// twin is a second alterer for another prober, knowing the clean runs.
func (a *alterer) twin(client traffic.Doer) *alterer {
	return &alterer{client: client, marker: a.marker, previous: a.previous, write: a.write, clean: a.clean}
}

func alter(kind string, body []byte, marker string, previous []byte) []byte {
	switch kind {
	case "empty":
		return nil
	case "drop":
		var list []json.RawMessage
		if json.Unmarshal(body, &list) == nil && len(list) > 0 {
			if short, err := json.Marshal(list[:len(list)-1]); err == nil {
				return short
			}
		}
	case "text":
		if marker != "" {
			changed := marker[:len(marker)-1] + "~"
			return []byte(strings.ReplaceAll(string(body), marker, changed))
		}
	case "stale":
		if previous != nil && len(previous) > 0 {
			return previous
		}
	}
	return body
}
