package template

import (
	"slices"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// A fault whose step execs in a workload names it: churn must leave it alone.
func TestExecHostsNameTheWorkloadsStepsAndEvidenceRunIn(t *testing.T) {
	if err := LoadPack("../../examples/gitlab", "gitlab"); err != nil {
		t.Fatal(err)
	}
	en, ok := Get("sidekiq-pipeline-jobs-dead")
	if !ok {
		t.Fatal("no entry")
	}
	tg := targets.Target{ID: "dependency:sts/gitlab-redis:6379", Kind: "dependency", Attrs: map[string]any{"workload": "sts/gitlab-redis"}}
	in, err := New(en, tg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := in.ExecHosts("ns")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(hosts, "deploy/gitlab-toolbox") {
		t.Fatalf("exec hosts %v lack the workload the inject runs in", hosts)
	}
	r := &Runner{in: in, en: en}
	if got := r.ChurnAvoid("ns"); !slices.Equal(got, hosts) {
		t.Fatalf("ChurnAvoid %v, want %v", got, hosts)
	}
}
