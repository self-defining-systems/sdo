package main

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/churn"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

func TestChurnFlagsAndCacheKey(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	apply := timingFlags(fs)
	if err := fs.Parse([]string{"--churn-kinds=pod-restart,load-step"}); err != nil {
		t.Fatal(err)
	}
	var cfg run.Config
	apply(&cfg)
	if cfg.Churn == nil || churn.KindList(cfg.Churn.Kinds) != "pod-restart,load-step" {
		t.Fatalf("churn %+v", cfg.Churn)
	}
	if got := forwardFlags(fs, []string{"churn", "churn-kinds"}); len(got) != 2 || got[1] != "--churn-kinds=pod-restart,load-step" {
		t.Fatalf("forwarded %v", got)
	}
	if churnKey(nil) != "" || churnKey(cfg.Churn) == churnKey(&run.Churn{Kinds: churn.Kinds}) {
		t.Fatal("cache keys must tell churn settings apart")
	}
	if err := fs.Parse([]string{"--churn-kinds=reboot"}); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

func TestResumedSuiteWithoutChurnKeepsItOff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runs.jsonl")
	b, _ := json.Marshal(run.Record{Fault: "f", Operator: "noop", Valid: true})
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	apply := timingFlags(fs)
	_ = fs.Parse(nil)
	keepChurnOff(fs, path)
	var cfg run.Config
	apply(&cfg)
	if cfg.Churn != nil {
		t.Fatal("a suite measured without churn stays without it")
	}
	fs2 := flag.NewFlagSet("y", flag.ContinueOnError)
	apply2 := timingFlags(fs2)
	_ = fs2.Parse(nil)
	keepChurnOff(fs2, filepath.Join(dir, "none.jsonl"))
	apply2(&cfg)
	if cfg.Churn == nil {
		t.Fatal("a new suite has churn on")
	}
}

func TestProbeActionsCoverComponentClientAndEntry(t *testing.T) {
	inv := churn.Inventory{Nodes: 3, Workloads: []churn.Workload{
		{Ref: "deploy/api", Replicas: 1, Nodes: []string{"n1"}},
		{Ref: "deploy/front", Replicas: 1, Nodes: []string{"n1"}},
		{Ref: "deploy/worker", Replicas: 1, Nodes: []string{"n2"}},
	}}
	roles := map[string][]string{churn.RoleComponent: {"deployment/api"}, churn.RoleClient: {"deploy/worker"}, roleOther: {"deploy/api", "deploy/front"}}
	var got []string
	for _, p := range probeActions(inv, roles, []churn.Kind{churn.PodRestart, churn.LoadStep}) {
		got = append(got, p.Trigger+"="+p.Action.String())
	}
	want := "pod-restart component=pod-restart deploy/api pod-restart client=pod-restart deploy/worker pod-restart=pod-restart deploy/front load-step=load-step"
	if strings.Join(got, " ") != want {
		t.Fatalf("probes\n%v\nwant\n%v", strings.Join(got, " "), want)
	}
}

func TestCacheKeyIgnoresTriggers(t *testing.T) {
	a := specWithoutTriggers([]byte(`{"template":"x","target":{"id":"t"},"triggers":null}`))
	b := specWithoutTriggers([]byte(`{"template":"x","target":{"id":"t"},"triggers":["load-step"]}`))
	if string(a) != string(b) {
		t.Fatalf("%s != %s", a, b)
	}
}

func TestCacheKeyIgnoresTriggerFieldPresence(t *testing.T) {
	if string(specWithoutTriggers([]byte(`{"template":"x","target":{"id":"t"}}`))) != string(specWithoutTriggers([]byte(`{"target":{"id":"t"},"template":"x","triggers":[]}`))) {
		t.Fatal("absent and empty triggers must hash alike")
	}
}
