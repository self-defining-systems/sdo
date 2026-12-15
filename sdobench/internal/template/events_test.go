package template

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

const eventFixture = `{"items":[
 {"metadata":{"creationTimestamp":"2026-01-01T10:00:00Z"},"involvedObject":{"name":"api-old"},"message":"Liveness probe failed: from an earlier run","lastTimestamp":"2026-01-01T10:00:05Z"},
 {"metadata":{"creationTimestamp":"2026-01-01T10:00:00Z"},"involvedObject":{"name":"api-recurring"},"message":"Back-off restarting failed container","lastTimestamp":"2026-01-01T10:00:05Z","series":{"lastObservedTime":"2026-01-01T10:05:30.123456Z"}},
 {"metadata":{"creationTimestamp":"2026-01-01T10:00:00Z"},"involvedObject":{"name":"api-new"},"message":"Liveness probe failed: new","lastTimestamp":"2026-01-01T10:05:20Z"},
 {"metadata":{"creationTimestamp":"2026-01-01T09:00:00Z"},"involvedObject":{"name":"api-et"},"note":"FailedScheduling via eventTime","eventTime":"2026-01-01T10:06:00.000000Z"},
 {"metadata":{"creationTimestamp":"2026-01-01T10:05:10Z"},"involvedObject":{"name":"api-created"},"message":"only creation time known"}
]}`

var injectedAt = time.Date(2026, 1, 1, 10, 5, 10, 700_000_000, time.UTC)

func TestFilterEventsKeepsOnlyAfterInject(t *testing.T) {
	got, err := filterEvents([]byte(eventFixture), injectedAt)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"api-recurring  Back-off", "api-new  Liveness probe failed: new", "api-et  FailedScheduling via eventTime", "api-created  only creation"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "api-old") {
		t.Errorf("an event from before the inject counted:\n%s", got)
	}
	if got, _ := filterEvents([]byte(eventFixture), injectedAt.Add(time.Hour)); got != "" {
		t.Errorf("nothing is newer than an hour after: %q", got)
	}
}

func TestEventQueryRewrite(t *testing.T) {
	if !isEventQuery([]string{"get", "events", "--field-selector", "reason=FailedCreate", "-o", "custom-columns=OBJ:.involvedObject.name"}) || isEventQuery([]string{"get", "pods"}) {
		t.Fatal("isEventQuery")
	}
	got := strings.Join(eventArgs([]string{"get", "events", "--field-selector", "reason=FailedCreate", "-o", "custom-columns=X", "-ojson", "--output=yaml"}), " ")
	if got != "get events --field-selector reason=FailedCreate -o json" {
		t.Fatalf("args %q", got)
	}
	if got := strings.Join(withSince([]string{"logs", "deploy/api"}, injectedAt), " "); got != "logs deploy/api --since-time=2026-01-01T10:05:10Z" {
		t.Fatalf("logs args %q", got)
	}
	if got := strings.Join(withSince([]string{"logs", "x", "--since=5m"}, injectedAt), " "); strings.Contains(got, "since-time") {
		t.Fatalf("an explicit bound is kept: %q", got)
	}
}

// An old event whose text matches must not show; a new one must.
func TestCheckEvidenceEventsAfterInject(t *testing.T) {
	var asked []string
	e := env.Env{Namespace: "ns"}.WithDefaults().WithRunner(func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		asked = args
		return []byte(eventFixture), nil
	})
	ev := Evidence{Signal: "probe fails", Kubectl: []string{"get", "events", "-o", "custom-columns=OBJ:.involvedObject.name,MSG:.message"}, Expect: `api-\S+\s+.*Liveness probe failed`}
	if s := CheckEvidence(context.Background(), e, ev, injectedAt); !s.Shown || !strings.Contains(s.Detail, "api-new") {
		t.Fatalf("new event must show: %+v", s)
	}
	if !strings.Contains(strings.Join(asked, " "), "-o json") {
		t.Fatalf("events are read as json: %v", asked)
	}
	ev.Expect = `api-old\s+.*earlier run`
	if s := CheckEvidence(context.Background(), e, ev, injectedAt); s.Shown {
		t.Fatalf("event from an earlier run counted: %+v", s)
	}
	if s := CheckEvidence(context.Background(), e, ev, injectedAt.Add(-time.Hour)); !s.Shown {
		t.Fatalf("with an earlier cut-off the old event is visible: %+v", s)
	}
}
