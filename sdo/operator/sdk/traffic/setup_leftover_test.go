package traffic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// groupStore is a synthetic application whose search answers every group
// whose full path contains the term, so a search for a parent group also
// answers its children. A leftover child that a killed probe iteration never
// deleted sorts before the parent.
type groupStore struct {
	groups []map[string]any
}

func (s *groupStore) Do(request *http.Request) (*http.Response, error) {
	status, body := http.StatusOK, ""
	switch {
	case request.Method == http.MethodPost:
		status, body = http.StatusBadRequest, `{"message":"has already been taken"}`
	case request.URL.Path == "/groups":
		term := request.URL.Query().Get("search")
		var found []map[string]any
		for _, group := range s.groups {
			if strings.Contains(group["full_path"].(string), term) {
				found = append(found, group)
			}
		}
		encoded, _ := json.Marshal(found)
		body = string(encoded)
	default:
		status, body = http.StatusNotFound, `{"message":"404 Group Not Found"}`
		for _, group := range s.groups {
			if request.URL.Path == "/groups/"+jsonText(group["id"]) {
				encoded, _ := json.Marshal(group)
				status, body = http.StatusOK, string(encoded)
			}
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
}

func jsonText(value any) string {
	text, _ := jsonScalar(value)
	return text
}

func leftoverGroupStore() *groupStore {
	return &groupStore{groups: []map[string]any{
		{"id": 9, "path": "sdotest-g-leftover", "full_path": "sdotest-grp-main/sdotest-g-leftover"},
		{"id": 7, "path": "sdotest-grp-main", "full_path": "sdotest-grp-main"},
	}}
}

// groupsScenario looks its shared parent group up in setup the way probes
// do: ensure it exists, search for it, require the set and save its id.
func groupsScenario(steps ...Step) Scenario {
	if len(steps) == 0 {
		steps = []Step{{Name: "open", Endpoint: GET("/groups/{gid}", nil).JSONEquals("path", "sdotest-grp-main")}}
	}
	return Scenario{
		ID: "groups", Target: Target{Service: "web", Port: 80}, SideEffect: SideEffectRead, Marker: "sdotest",
		Setup: []Step{
			{Name: "ensure-group", Endpoint: POST("/groups", Params{"path": Const("sdotest-grp-main")}).Status(201).OrExisting(400, "has already been taken")},
			{Name: "find-group", Endpoint: GET("/groups", Params{"search": Const("sdotest-grp-main")}).
				ExactSet("", "path", "sdotest-grp-main").SaveJSON("0.id", "gid")},
		},
		Steps: steps,
	}
}

// A record a killed iteration left behind never breaks a later iteration's
// setup: setup finds the scenario's fixtures and judges nothing, so a lookup's
// ExactSet selects the wanted member and the saves read the selection.
func TestSetupLookupIsNotBrokenByALeftoverRecord(t *testing.T) {
	engine := setupEngine(t, groupsScenario(), leftoverGroupStore())
	_, sample := engine.Iterate(context.Background(), 0)
	if sample.Outcome != OutcomeOK {
		t.Fatalf("outcome %s at step %s: %s; want the leftover child ignored and the parent group found", sample.Outcome, sample.Step, sample.Error)
	}
}

// A wanted fixture that a setup lookup does not find, or finds twice, still
// fails: the selection is ambiguous or empty, never a guess.
func TestSetupLookupStillFailsWithoutExactlyOneWantedMember(t *testing.T) {
	for name, groups := range map[string][]map[string]any{
		"missing":   {{"id": 9, "path": "sdotest-g-leftover", "full_path": "sdotest-grp-main/sdotest-g-leftover"}},
		"duplicate": {{"id": 7, "path": "sdotest-grp-main", "full_path": "sdotest-grp-main"}, {"id": 8, "path": "sdotest-grp-main", "full_path": "x/sdotest-grp-main"}},
	} {
		t.Run(name, func(t *testing.T) {
			engine := setupEngine(t, groupsScenario(), &groupStore{groups: groups})
			_, sample := engine.Iterate(context.Background(), 0)
			if sample.Outcome == OutcomeOK || sample.Step != "find-group" {
				t.Fatalf("outcome %s at step %q; want find-group to fail", sample.Outcome, sample.Step)
			}
		})
	}
}

// Outside setup ExactSet still judges the application's answer: an extra
// member fails the step.
func TestStepExactSetStillFailsOnAnExtraMember(t *testing.T) {
	strict := Step{Name: "list", Endpoint: GET("/groups", Params{"search": Const("sdotest-grp-main")}).ExactSet("", "path", "sdotest-grp-main")}
	engine := setupEngine(t, groupsScenario(strict), leftoverGroupStore())
	_, sample := engine.Iterate(context.Background(), 0)
	if sample.Outcome == OutcomeOK || sample.Step != "list" {
		t.Fatalf("outcome %s at step %q; want the step's ExactSet to fail on the extra member", sample.Outcome, sample.Step)
	}
}
