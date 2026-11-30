package traffic

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// identifierToken matches the identifier shapes users paste into text: a
// commit-like hex digest, a UUID, a dotted package-like name.
var identifierToken = regexp.MustCompile(`[0-9a-f]{40}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[a-z]+(\.[a-z0-9_-]+){2,}`)

// Text draws values the size and shape users write: it starts with the
// prefix and a unique token, never exceeds max characters, reaches max on a
// share of iterations, and carries an identifier-like token and non-ASCII
// letters, so a length cap, a constraint or a rewrite of identifiers that a
// short synthetic name passes is exercised.
func TestTextReachesTheLimitWithIdentifiersAndUnicode(t *testing.T) {
	const max = 200
	param := Text("sdoprobe-t-", max)
	atMax, identifiers, unicodeSeen := 0, 0, 0
	for seed := range uint64(200) {
		value, err := param.Value(rand.New(rand.NewPCG(seed, 1)), State{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		n := utf8.RuneCountInString(value)
		if n > max || n < len("sdoprobe-t-")+UniqueWidth || !strings.HasPrefix(value, "sdoprobe-t-") {
			t.Fatalf("value %q has %d characters", value, n)
		}
		if strings.TrimSpace(value) != value || strings.Contains(value, "  ") {
			t.Fatalf("value %q has edge or doubled spaces an application may normalize", value)
		}
		if n == max {
			atMax++
		}
		if identifierToken.MatchString(value[len("sdoprobe-t-")+UniqueWidth:]) {
			identifiers++
		}
		if strings.IndexFunc(value, func(r rune) bool { return r > unicode.MaxASCII }) >= 0 {
			unicodeSeen++
		}
	}
	if atMax < 30 || identifiers < 150 || unicodeSeen < 150 {
		t.Fatalf("of 200 values %d reach the limit, %d carry an identifier, %d non-ASCII letters", atMax, identifiers, unicodeSeen)
	}
	if _, err := Text("sdoprobe-t-", 20).Value(rand.New(rand.NewPCG(1, 1)), State{}, nil); err == nil {
		t.Fatal("a limit shorter than the prefix and unique token is an error")
	}
}

// The sent Text value is kept in State under its parameter name, so the read
// back compares with what was sent, not with the write's own answer: an
// application that cuts the value on write and answers with the cut value
// fails the read back.
func TestTextIsKeptSoTheReadBackComparesWithWhatWasSent(t *testing.T) {
	stored, cut := "", 0
	clock := newSimClock()
	server := &simServer{clock: clock, handle: func(_ time.Time, request *http.Request) (int, string) {
		if request.Method == http.MethodPost {
			var body struct{ Title string }
			_ = json.NewDecoder(request.Body).Decode(&body)
			stored = string([]rune(body.Title)[:min(40, utf8.RuneCountInString(body.Title))])
			if stored != body.Title {
				cut++
			}
		}
		encoded, _ := json.Marshal(map[string]string{"title": stored})
		return 200, string(encoded)
	}}
	scenario := Scenario{
		ID: "titles", Target: Target{Service: "web", Port: 80}, SideEffect: SideEffectIdempotentWrite, Marker: "sdoprobe",
		Steps: []Step{
			{Name: "create", Endpoint: POST("/items", nil).WithJSON(`{"title":"{t}"}`, Params{"t": Text("sdoprobe-t-", 120)}).SaveJSON("title", "answered")},
			{Name: "read", Endpoint: GET("/items/1", nil).JSONEquals("title", "{t}")},
		},
	}
	engine := simEngine(t, probeWorkload("titles"), Catalog{scenario}, server)
	failed := 0
	for i := range uint64(20) {
		if _, sample := engine.Iterate(t.Context(), i); sample.Outcome == OutcomeError && sample.Step == "read" {
			failed++
		}
	}
	// Text picks a random length, so some titles fit in 40 characters and are
	// stored whole; exactly the iterations whose title was cut must fail.
	if cut == 0 || failed != cut {
		t.Fatalf("%d of 20 iterations failed the read back, want the %d whose title was cut to 40 characters", failed, cut)
	}
}

// Later sends its read once the delay passed, so a record the application
// rewrites seconds after the write answered (a hook, a background job) fails
// the probe; the wait is not the step's latency.
func TestLaterReadSeesARewriteAfterTheWriteAnswered(t *testing.T) {
	clock := newSimClock()
	var renamedAt time.Time
	server := &simServer{clock: clock, handle: func(now time.Time, request *http.Request) (int, string) {
		if request.Method == http.MethodPost {
			renamedAt = now.Add(3 * time.Second)
			return 201, `{"title":"sdoprobe-a"}`
		}
		if !now.Before(renamedAt) {
			return 200, `{"title":"renamed"}`
		}
		return 200, `{"title":"sdoprobe-a"}`
	}}
	scenario := Scenario{
		ID: "renames", Target: Target{Service: "web", Port: 80}, SideEffect: SideEffectIdempotentWrite, Marker: "sdoprobe",
		Steps: []Step{
			{Name: "create", Endpoint: POST("/items", nil).WithJSON(`{"title":"sdoprobe-a"}`, nil).Status(201)},
			{Name: "read", Endpoint: GET("/items/1", nil).JSONEquals("title", "sdoprobe-a")},
			{Name: "read-later", Endpoint: Later(GET("/items/1", nil).JSONEquals("title", "sdoprobe-a"), 5*time.Second)},
		},
	}
	engine := simEngine(t, probeWorkload("renames"), Catalog{scenario}, server)
	_, sample := engine.Iterate(t.Context(), 0)
	if sample.Outcome != OutcomeError || sample.Step != "read-later" {
		t.Fatalf("outcome %s at %s: want the later read to see the rename", sample.Outcome, sample.Step)
	}
	if sample.Latency >= 5*time.Second {
		t.Fatalf("latency %s counts the wait", sample.Latency)
	}
	if _, err := Later(POST("/items", nil), time.Second).Build(t.Context(), rand.New(rand.NewPCG(1, 1)), State{}); err == nil {
		t.Fatal("a later step only reads")
	}
}

// Coverage names the writes that send user-shaped text and the delayed reads.
func TestCoverageNamesUserTextWritesAndLaterReads(t *testing.T) {
	scenario := Scenario{
		ID: "content", Target: Target{Service: "web", Port: 80}, Marker: "sdoprobe",
		Steps: []Step{
			{Name: "name-only", Endpoint: POST("/tags", nil).WithJSON(`{"name":"{n}"}`, Params{"n": Unique("sdoprobe-")})},
			{Name: "create", Endpoint: POST("/items", Params{"t": Text("sdoprobe-t-", 100)})},
			{Name: "later", Endpoint: Later(GET("/items", nil).Contains("sdoprobe"), time.Second)},
		},
	}
	got := scenario.Coverage()
	if strings.Join(got.TextWrites, ",") != "create" || strings.Join(got.GeneratedWrites, ",") != "name-only,create" || strings.Join(got.LaterReads, ",") != "later" {
		t.Fatalf("coverage = %+v", got)
	}
}
