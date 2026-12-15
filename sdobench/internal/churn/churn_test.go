package churn

import (
	"reflect"
	"testing"
	"time"
)

const workloadsJSON = `{"items":[
 {"kind":"Deployment","metadata":{"name":"api"},"spec":{"replicas":2,"selector":{"matchLabels":{"app":"api"}},"template":{"spec":{"containers":[{"image":"shop/api:1"}]}}}},
 {"kind":"Deployment","metadata":{"name":"worker"},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"worker"}},"template":{"spec":{"containers":[{"image":"shop/worker:1"}]}}}},
 {"kind":"Deployment","metadata":{"name":"redis"},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"redis"}},"template":{"spec":{"containers":[{"image":"redis:7"}]}}}},
 {"kind":"Deployment","metadata":{"name":"files"},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"files"}},"template":{"spec":{"containers":[{"image":"x/files"}],"volumes":[{"persistentVolumeClaim":{"claimName":"data"}}]}}}},
 {"kind":"StatefulSet","metadata":{"name":"postgres"},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"pg"}},"template":{"spec":{"containers":[{"image":"x/db"}]}}}},
 {"kind":"Deployment","metadata":{"name":"off"},"spec":{"replicas":0,"selector":{"matchLabels":{"app":"off"}},"template":{"spec":{"containers":[{"image":"x/off"}]}}}},
 {"kind":"Deployment","metadata":{"name":"tracing"},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"tr"}},"template":{"spec":{"containers":[{"image":"x/tr"}]}}}}
]}`

const podsJSON = `{"items":[
 {"metadata":{"labels":{"app":"api"}},"spec":{"nodeName":"n1"},"status":{"phase":"Running"}},
 {"metadata":{"labels":{"app":"api"}},"spec":{"nodeName":"n2"},"status":{"phase":"Running"}},
 {"metadata":{"labels":{"app":"worker"}},"spec":{"nodeName":"n2"},"status":{"phase":"Running"}}
]}`

const hpaJSON = `{"items":[{"spec":{"scaleTargetRef":{"kind":"Deployment","name":"worker"}}}]}`

func inv(t *testing.T, p Policy) Inventory {
	t.Helper()
	i, err := ParseInventory([]byte(workloadsJSON), []byte(podsJSON), []byte(hpaJSON), 3, p)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func refs(i Inventory) []string {
	var out []string
	for _, w := range i.Workloads {
		out = append(out, w.Ref)
	}
	return out
}

func TestInventoryLeavesOutDataExcludedAndEmptyWorkloads(t *testing.T) {
	i := inv(t, Policy{Exclude: []string{"deploy/tr*"}})
	if got, want := refs(i), []string{"deploy/api", "deploy/worker"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("churnable %v, want %v (skipped %v)", got, want, i.Skipped)
	}
	if w, _ := i.Find("deployment/api"); !reflect.DeepEqual(w.Nodes, []string{"n1", "n2"}) {
		t.Fatalf("api nodes %v", w.Nodes)
	}
	if w, _ := i.Find("deploy/worker"); !w.Scaled {
		t.Fatal("worker has an autoscaler")
	}
	// The pack opts a data-holding workload in.
	if got := refs(inv(t, Policy{Stateful: []string{"sts/postgres"}})); len(got) != 4 || got[3] != "sts/postgres" {
		t.Fatalf("with stateful opt-in: %v", got)
	}
}

func TestCandidatesRespectKindPreconditions(t *testing.T) {
	i := inv(t, Policy{Exclude: []string{"deploy/tracing"}})
	var got []string
	for _, a := range Candidates(i, Kinds) {
		got = append(got, a.String())
	}
	want := []string{"pod-restart deploy/api", "pod-restart deploy/worker", "rollout-restart deploy/api", "rollout-restart deploy/worker",
		"scale-up deploy/api", "node-drain deploy/api", "node-drain deploy/worker", "load-step"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates\n%v\nwant\n%v", got, want)
	}
	i.Nodes = 1
	for _, a := range Candidates(i, Kinds) {
		if a.Kind == NodeDrain {
			t.Fatal("no node drain on a one-node cluster")
		}
	}
}

func TestPlanIsSeededBoundedAndSpread(t *testing.T) {
	i := inv(t, Policy{})
	from, to := 15*time.Second, 90*time.Second
	kinds := map[Kind]int{}
	for seed := 1; seed <= 400; seed++ {
		p := Plan(seed, "f@t", i, Kinds, from, to)
		if !reflect.DeepEqual(p, Plan(seed, "f@t", i, Kinds, from, to)) {
			t.Fatal("same seed, different plan")
		}
		if len(p) < 1 || len(p) > 2 {
			t.Fatalf("seed %d: %d actions", seed, len(p))
		}
		for _, a := range p {
			if a.At < from.Seconds() || a.At > to.Seconds() {
				t.Fatalf("seed %d: action at %v outside the span", seed, a.At)
			}
			kinds[a.Kind]++
		}
		if len(p) == 2 && p[1].At-p[0].At < (to-from).Seconds()/4-1 {
			t.Fatalf("seed %d: actions %v and %v too close", seed, p[0].At, p[1].At)
		}
	}
	// Kinds are drawn uniformly, whatever the number of workloads.
	for _, k := range Kinds {
		if kinds[k] < 60 {
			t.Fatalf("kind %s drawn %d times of ~120: %v", k, kinds[k], kinds)
		}
	}
	if Plan(1, "a", i, Kinds, from, to)[0] == Plan(1, "b", i, Kinds, from, to)[0] && Plan(2, "a", i, Kinds, from, to)[0] == Plan(2, "b", i, Kinds, from, to)[0] {
		t.Fatal("the fault does not change the plan")
	}
	if Plan(1, "a", Inventory{}, []Kind{PodRestart}, from, to) != nil {
		t.Fatal("no candidates, no plan")
	}
}

func TestMatchesRolesAndRefs(t *testing.T) {
	roles := map[string][]string{RoleComponent: {"deployment/api"}, RoleClient: {"deploy/worker"}}
	cases := []struct {
		a    Action
		trig []string
		want bool
	}{
		{Action{Kind: PodRestart, Target: "deploy/api"}, []string{"pod-restart component"}, true},
		{Action{Kind: PodRestart, Target: "deploy/worker"}, []string{"pod-restart component"}, false},
		{Action{Kind: ScaleUp, Target: "deploy/worker"}, []string{"scale-up client"}, true},
		{Action{Kind: RolloutRestart, Target: "deploy/x"}, []string{"rollout-restart"}, true},
		{Action{Kind: RolloutRestart, Target: "deploy/x"}, []string{"rollout-restart deployment/x"}, true},
		{Action{Kind: LoadStep}, []string{"load-step"}, true},
		{Action{Kind: LoadStep}, []string{"always"}, false},
	}
	for _, c := range cases {
		if got := c.a.Matches(c.trig, roles); got != c.want {
			t.Errorf("%s matches %v: %v, want %v", c.a, c.trig, got, c.want)
		}
	}
}

func TestValidTrigger(t *testing.T) {
	for _, ok := range []string{"pod-restart", "pod-restart component", "scale-up client", "node-drain deploy/x", "load-step"} {
		if err := ValidTrigger(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"reboot", "pod-restart somewhere", ""} {
		if ValidTrigger(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := ParseKinds("pod-restart,nope"); err == nil {
		t.Error("unknown kind accepted")
	}
	if k, _ := ParseKinds("all"); len(k) != len(Kinds) {
		t.Error("all")
	}
}

func TestReadyPodsSkipsTerminatingOnes(t *testing.T) {
	n, names := readyPods([]byte(`{"items":[
 {"metadata":{"name":"a"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
 {"metadata":{"name":"b","deletionTimestamp":"x"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
 {"metadata":{"name":"c"},"status":{"conditions":[{"type":"Ready","status":"False"}]}}]}`))
	if n != 1 || len(names) != 3 {
		t.Fatalf("%d %v", n, names)
	}
}

func TestPlanNeverRepeatsAnAction(t *testing.T) {
	i := inv(t, Policy{})
	for seed := 1; seed <= 400; seed++ {
		p := Plan(seed, "f@t", i, Kinds, 15*time.Second, 90*time.Second)
		if len(p) == 2 && p[0].Kind == p[1].Kind && p[0].Target == p[1].Target {
			t.Fatalf("seed %d: %v twice", seed, p[0])
		}
	}
}

func TestWithoutNeverPlansTheAvoidedWorkload(t *testing.T) {
	inv := Inventory{Nodes: 3, Workloads: []Workload{
		{Ref: "deploy/api", Replicas: 2, Nodes: []string{"n1"}},
		{Ref: "deploy/toolbox", Replicas: 1, Nodes: []string{"n1", "n2"}},
		{Ref: "deploy/web", Replicas: 1, Nodes: []string{"n2"}},
	}}
	got := inv.Without([]string{"deployment/toolbox"}, "test")
	if _, ok := got.Find("deploy/toolbox"); ok || len(got.Workloads) != 2 || len(got.Skipped) != 1 {
		t.Fatalf("inventory %+v", got)
	}
	for seed := 0; seed < 300; seed++ {
		for _, a := range Plan(seed, "f", got, Kinds, 10*time.Second, 90*time.Second) {
			if a.Target == "deploy/toolbox" {
				t.Fatalf("seed %d plans %s on the avoided workload", seed, a)
			}
		}
	}
}
