package run

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/churn"
)

func TestChurnChangesAreNotOperatorActions(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	obs := &Observed{Polls: 10, Mutations: []Mutation{
		{At: at(20), Object: "deployment/api", Op: MutChanged, Target: "deployment/api"},       // churn's rollout restart
		{At: at(23), Object: "pod/api-x", Op: MutPodStarted, Target: "deployment/api"},         // its pods
		{At: at(60), Object: "pod/api-y", Op: MutPodStarted, Target: "deployment/api"},         // later: someone else's restart
		{At: at(25), Object: "deployment/worker", Op: MutChanged, Target: "deployment/worker"}, // the operator, meanwhile
	}}
	c := &ChurnRecord{Events: []churn.Event{
		{Action: churn.Action{Kind: churn.RolloutRestart, Target: "deploy/api"}, Start: at(19), End: at(30), Objects: []string{"deploy/api"}},
		{Action: churn.Action{Kind: churn.PodRestart, Target: "deploy/worker"}, Skipped: "the window ended first"},
	}}
	markChurn(obs, c)
	var got []string
	for _, a := range actionsOf(obs.Mutations) {
		got = append(got, a.Key())
	}
	if strings.Join(got, ";") != "changed deployment/worker;restarted deployment/api" {
		t.Fatalf("actions %v", got)
	}
}

func TestChurnHoldsTheHealthyStopUntilItIsOver(t *testing.T) {
	inject := time.Now()
	var none *churnRun
	if none.settled(inject, time.Minute) != 0 {
		t.Fatal("no churn, no wait")
	}
	cr := &churnRun{rec: ChurnRecord{Planned: []churn.Action{{Kind: churn.LoadStep, At: 20}}}}
	if cr.settled(inject, 150*time.Second) != 150*time.Second {
		t.Fatal("a pending action blocks the healthy stop")
	}
	cr.add(churn.Event{Action: cr.rec.Planned[0], Start: inject.Add(20 * time.Second), End: inject.Add(50 * time.Second)})
	cr.done = true
	if got := cr.settled(inject, 150*time.Second); got != 50*time.Second {
		t.Fatalf("settled %s, want 50s", got)
	}
	// The early stop's trigger: the clean period must lie after the churn.
	w := window{inject: inject, now: inject.Add(60 * time.Second), full: 150 * time.Second, actionsOK: true, causeGone: true, trigger: 50 * time.Second}
	if s, _, _ := DefaultEarlyStop.decide(w); s != "" {
		t.Fatalf("stopped %q 10 s after the churn", s)
	}
}

// triggeredFault is a fault with a measured trigger set.
type triggeredFault struct{ fakeFault }

func (*triggeredFault) Triggers() []string { return []string{"pod-restart component"} }
func (*triggeredFault) ChurnRoles(string) map[string][]string {
	return map[string][]string{"component": {"deploy/api"}}
}

func TestChurnRecordMarksATriggerThatRan(t *testing.T) {
	now := time.Now()
	cr := &churnRun{}
	cr.add(churn.Event{Action: churn.Action{Kind: churn.PodRestart, Target: "deploy/api"}, Start: now, End: now})
	rec := cr.record(&triggeredFault{}, "ns")
	if !rec.Triggered || len(rec.Triggers) != 1 {
		t.Fatalf("record %+v", rec)
	}
	var w bytes.Buffer
	writeChurn(&w, []Record{{Fault: "f@t", Operator: "noop", Seed: 1, Valid: true, Churn: rec}})
	if !strings.Contains(w.String(), "pod-restart deploy/api @0 → 0 set off") {
		t.Fatalf("report:\n%s", w.String())
	}
}

func TestReuseIgnoresARolloutRestartStamp(t *testing.T) {
	obj := func(ann string) []byte {
		return []byte(`{"items":[{"kind":"Deployment","metadata":{"name":"api"},"spec":{"replicas":2,"template":{"metadata":{` + ann + `},"spec":{"containers":[{"name":"c","image":"x:1"}]}}}}]}`)
	}
	a, _ := objectsOf(obj(``), nil)
	b, _ := objectsOf(obj(`"annotations":{"kubectl.kubernetes.io/restartedAt":"2026-11-11T00:00:00Z"}`), nil)
	c, _ := objectsOf(obj(`"annotations":{"other":"1"}`), nil)
	if a["deployment/api"] != b["deployment/api"] || a["deployment/api"] == c["deployment/api"] {
		t.Fatalf("fingerprints %v %v %v", a, b, c)
	}
}

func TestChurnWaitsForAFaultStepToEnd(t *testing.T) {
	g := &stepGate{}
	if !g.wait(context.Background()) {
		t.Fatal("an idle gate blocked")
	}
	g.begin()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if g.wait(ctx) {
		t.Fatal("churn went on while a step was executing")
	}
	done := make(chan bool)
	go func() { done <- g.wait(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	g.end()
	if !<-done {
		t.Fatal("churn did not resume after the step")
	}
	var none *stepGate
	none.begin()
	none.end()
	if !none.wait(context.Background()) {
		t.Fatal("a nil gate blocked")
	}
}
