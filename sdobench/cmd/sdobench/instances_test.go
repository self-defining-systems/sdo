package main

import (
	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const instancesJSON = `{"namespace":"demo","instances":[
 {"template":"link-delay","target":{"id":"link:web->db:5432","kind":"link","attrs":{"client":"deploy/web","destination":"db","port":5432}},"params":{"delay_ms":300,"jitter_ms":0}},
 {"template":"process-freeze","target":{"id":"process:deploy/web/web","kind":"process","attrs":{"workload":"deploy/web","container":"web"}},"params":{"pods":1}}]}`

func writeInstances(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "i.json")
	if err := os.WriteFile(p, []byte(instancesJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstancePlumbing(t *testing.T) {
	path := writeInstances(t)
	ins, err := readInstances(path)
	if err != nil || len(ins) != 2 {
		t.Fatalf("%v %d", err, len(ins))
	}
	only, err := filterInstances(ins, splitList("link-delay"))
	if err != nil || len(only) != 1 || only[0].Template != "link-delay" {
		t.Fatalf("filter: %v %+v", err, only)
	}
	if _, err := filterInstances(ins, []string{"nope"}); err == nil {
		t.Fatal("unknown template accepted")
	}
	faults, names, err := instanceFaults(ins, action.App{})
	if err != nil || len(faults) != 2 || names[0] != "link-delay" {
		t.Fatalf("%v %v", err, names)
	}
	if faults[0].Name() != "link-delay@link:web->db:5432" {
		t.Fatalf("fault name %q is not the instance ID", faults[0].Name())
	}
}

func TestPickInstanceAndSet(t *testing.T) {
	in, _, err := pickInstance(writeInstances(t), "link-delay@link:web->db:5432")
	if err != nil {
		t.Fatal(err)
	}
	in, err = applySet(in, "delay_ms=800,jitter_ms=50")
	if err != nil || in.Param("delay_ms") != 800 || !strings.HasSuffix(in.ID(), "?delay_ms=800,jitter_ms=50") {
		t.Fatalf("%v %s", err, in.ID())
	}
	if _, err := applySet(in, "delay_ms=99999"); err == nil {
		t.Fatal("out of range accepted")
	}
	if _, err := applySet(in, "delay_ms"); err == nil {
		t.Fatal("bad --set accepted")
	}
}

func TestParseOperators(t *testing.T) {
	if ops, err := parseOperators("noop, noop,restart-unhealthy"); err != nil || len(ops) != 3 {
		t.Fatalf("%v %v", ops, err)
	}
	if _, err := parseOperators("noop,nope"); err == nil {
		t.Fatal("unknown operator accepted")
	}
}

func TestInstanceIDsKeepOnlyNonDefaultParams(t *testing.T) {
	ins := []template.Instance{{Template: "no-such-template", Target: targets.Target{ID: "platform:deploy/x"}, Params: map[string]float64{"a": 1}}}
	if got := instanceIDs(ins); len(got) != 1 || got[0] != "no-such-template@platform:deploy/x" {
		t.Errorf("ids %v", got)
	}
}
