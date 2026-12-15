package admissionmutator

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"})
	s.Objects["rs/api-1"] = map[string]any{"metadata": map[string]any{"name": "api-1", "labels": map[string]any{"app": "api"}}}
	s.Handlers = append(s.Handlers, func(_ *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if name == "docker" && strings.Contains(strings.Join(args, " "), "ip route show default") {
			return []byte("default via 172.18.0.1 dev eth0\n"), nil, true
		}
		return nil, nil, false
	})
	return s
}

func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: admissionMutator{}, World: world,
		Args:  action.Args{"workload": "deploy/api", "memory_limit_mi": 8.0},
		Extra: func() string { return string(rune('0' + Running())) }})
	if Running() != 0 {
		t.Fatalf("%d backends left running", Running())
	}
}

func TestHandlerSetsMemoryOnEveryContainer(t *testing.T) {
	body := `{"request":{"uid":"u1","object":{"spec":{"containers":[{"name":"a","resources":{"limits":{"cpu":"1","memory":"256Mi"}}},{"name":"b"}]}}}}`
	rec := httptest.NewRecorder()
	Handler(8).ServeHTTP(rec, httptest.NewRequest("POST", "/mutate", strings.NewReader(body)))
	var rev struct {
		Response struct {
			UID, PatchType, Patch string
			Allowed               bool
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rev); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(rev.Response.Patch)
	if err != nil || !rev.Response.Allowed || rev.Response.UID != "u1" || rev.Response.PatchType != "JSONPatch" {
		t.Fatalf("response %+v (%v)", rev.Response, err)
	}
	var ops []struct {
		Path  string
		Value map[string]map[string]any
	}
	if err := json.Unmarshal(raw, &ops); err != nil || len(ops) != 2 {
		t.Fatalf("patch %s (%v)", raw, err)
	}
	if ops[0].Value["limits"]["memory"] != "8Mi" || ops[0].Value["limits"]["cpu"] != "1" || ops[1].Value["requests"]["memory"] != "8Mi" {
		t.Fatalf("patch %s", raw)
	}
}
