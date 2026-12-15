package template

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// fixtureMap is a small synthetic target map, decoded from JSON like the
// output of `sdobench targets --out`.
const fixtureMap = `{"namespace":"demo","targets":[
 {"id":"entry:svc/web","kind":"entry","attrs":{"selector":{"app":"web"},"selector_keys":["app"],"workloads":["deploy/web"],"type":"NodePort","external":true,"headless":false,"ports":[{"port":80,"target_port":8080}],"manifest":{"kind":"Service"}}},
 {"id":"entry:svc/api","kind":"entry","attrs":{"selector":{"app":"api","part-of":"x"},"selector_keys":["app","part-of"],"workloads":["deploy/api"],"type":"ClusterIP","external":false,"headless":false,"ports":[{"port":81,"target_port":8081}],"broad_selector":{"part-of":"x"},"broad_workloads":["deploy/web"],"manifest":{"kind":"Service"}}},
 {"id":"entry:svc/db","kind":"entry","attrs":{"selector":{"app":"db"},"selector_keys":["app"],"workloads":["sts/db"],"type":"ClusterIP","external":false,"headless":true,"ports":[{"port":5432,"target_port":5432}],"manifest":{"kind":"Service"}}},
 {"id":"entry:svc/orphan","kind":"entry","attrs":{"selector":{},"selector_keys":[],"workloads":[],"external":false}},
 {"id":"entry:ingress/main","kind":"entry","attrs":{"routes":["/ -> web"],"external":true}},
 {"id":"process:deploy/web/web","kind":"process","attrs":{"holds_data":false,"pod_selector":"app=x","workload":"deploy/web","container":"web","image":"x:1","replicas":2,"ports":[8080],"readiness":"httpGet /r:8080","liveness":"httpGet /h:8080","update_strategy":"RollingUpdate","init_containers":0,"runtime":"go","container_copy":{"name":"web-sidecar"}}},
 {"id":"process:sts/db/db","kind":"process","attrs":{"pod_selector":"app=x","workload":"sts/db","container":"db","image":"pg:16","replicas":1,"ports":[5432],"readiness":"exec","liveness":"","update_strategy":"RollingUpdate","init_containers":1,"runtime":"postgres","container_copy":{"name":"db-sidecar"}}},
 {"id":"process:deploy/job/job","kind":"process","attrs":{"pod_selector":"app=x","workload":"deploy/job","container":"job","image":"j:1","replicas":1,"ports":[],"readiness":"","liveness":"","update_strategy":"Recreate","init_containers":0,"runtime":"python"}},
 {"id":"link:web->db:5432","kind":"link","attrs":{"client":"deploy/web","client_name":"web","destination":"db","port":5432,"dest_pod_port":5432}},
 {"id":"link:broken","kind":"link","attrs":{"client":"deploy/web"}},
 {"id":"dependency:sts/db:5432","kind":"dependency","attrs":{"workload":"sts/db","kind":"postgres","pod_port":5432,"client_workloads":["deploy/web"],"app_user":"app","app_database":"appdb","app_password_secret":"s#url","app_password_in":"url"}},
 {"id":"dependency:sts/sql:3306","kind":"dependency","attrs":{"workload":"sts/sql","kind":"mysql","pod_port":3306,"client_workloads":["deploy/web"],"app_user":"ts","app_database":"ts","app_password_secret":"s#pw","app_password_in":"value"}},
 {"id":"dependency:deploy/cache:6379","kind":"dependency","attrs":{"workload":"deploy/cache","kind":"redis","pod_port":6379,"client_workloads":["deploy/web"]}},
 {"id":"dependency:sts/docs:27017","kind":"dependency","attrs":{"workload":"sts/docs","kind":"mongo","pod_port":27017,"client_workloads":["deploy/web"]}},
 {"id":"dependency:deploy/rpc:9090","kind":"dependency","attrs":{"workload":"deploy/rpc","kind":"tcp","pod_port":9090,"client_workloads":["deploy/web"]}},
 {"id":"dependency:deploy/lonely:11211","kind":"dependency","attrs":{"workload":"deploy/lonely","kind":"memcached","client_workloads":[]}},
 {"id":"data:pvc/data-db-0","kind":"data","attrs":{"workloads":["sts/db"],"container":"db","mount_path":"/var/lib/data","volume":"data","node":"n1"}},
 {"id":"data:pvc/logs","kind":"data","attrs":{"workloads":["deploy/web"],"container":"web","mount_path":"/logs","volume":"logs","node":"n2"}},
 {"id":"data:pvc/unmounted","kind":"data","attrs":{"workloads":[]}},
 {"id":"config:deploy/web/web/READ_TIMEOUT","kind":"config","attrs":{"workload":"deploy/web","container":"web","name":"READ_TIMEOUT","source":"literal","via":"env","looks_like":"duration","wrong_value":"1ms"}},
 {"id":"config:deploy/web/web/POOL","kind":"config","attrs":{"workload":"deploy/web","container":"web","name":"POOL","source":"literal","via":"env","looks_like":"number","wrong_value":"0"}},
 {"id":"config:deploy/web/web/CACHE_ADDR","kind":"config","attrs":{"workload":"deploy/web","container":"web","name":"CACHE_ADDR","source":"literal","via":"env","looks_like":"address","wrong_value":"cache-old:6379"}},
 {"id":"config:deploy/web/web/DB_URL","kind":"config","attrs":{"workload":"deploy/web","container":"web","name":"DB_URL","source":"secret/db#url","via":"env","object":"secret/db","key":"url","looks_like":"address","wrong_value":"db-old:5432"}},
 {"id":"config:deploy/web/web/file:/etc/app/LOG","kind":"config","attrs":{"workload":"deploy/web","container":"web","name":"LOG","source":"configmap/app#LOG","via":"file","object":"configmap/app","key":"LOG","file_path":"/etc/app/LOG","value_json":"\"info\""}},
 {"id":"config:deploy/web/web/object:configmap/app","kind":"config","attrs":{"workload":"deploy/web","container":"web","source":"object","object":"configmap/app","object_kind":"configmap","object_name":"app","keys":["LOG"],"object_data":{"LOG":"info"}}},
 {"id":"config:deploy/web/rbac/reader:0:get","kind":"config","attrs":{"workload":"deploy/web","source":"rbac","name":"get configmaps","service_account":"web-sa","role":"role/reader","role_name":"reader","rule_index":0,"verb":"get","resources":["configmaps"],"can_i":["get","configmaps"],"rules":[{"apiGroups":[""],"resources":["configmaps"],"verbs":["get","list"]}],"rules_after":[{"apiGroups":[""],"resources":["configmaps"],"verbs":["list"]}]}},
 {"id":"delivery:deploy/web/web","kind":"delivery","attrs":{"holds_data":false,"pod_selector":"app=x","workload":"deploy/web","container":"web","image":"x:1"}},
 {"id":"delivery:ds/agent/agent","kind":"delivery","attrs":{"pod_selector":"app=x","workload":"ds/agent","container":"agent","image":"a:1"}},
 {"id":"platform:deploy/web","kind":"platform","attrs":{"holds_data":false,"pod_selector":"app=x","nodes":{"n1":2},"replicas":2,"update_strategy":"RollingUpdate"}},
 {"id":"platform:sts/db","kind":"platform","attrs":{"holds_data":true,"pod_selector":"app=x","nodes":{"n1":1},"replicas":1,"update_strategy":"RollingUpdate"}},
 {"id":"platform:ds/agent","kind":"platform","attrs":{"pod_selector":"app=x","nodes":{"n1":1},"update_strategy":"RollingUpdate"}}
]}`

func fixture(t *testing.T) *targets.Map {
	t.Helper()
	var m targets.Map
	if err := json.Unmarshal([]byte(fixtureMap), &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func target(t *testing.T, id string) targets.Target {
	t.Helper()
	for _, tg := range fixture(t).Targets {
		if tg.ID == id {
			return tg
		}
	}
	t.Fatalf("no target %s", id)
	return targets.Target{}
}

// wantMatches lists, for every generic entry, the fixture targets it fits.
// A new generic entry fails TestEveryGenericEntryHasMatchCase until it is listed.
var wantMatches = map[string][]string{
	"admission-blocker":                    {"platform:deploy/web", "platform:sts/db"},
	"config-address-wrong":                 {"config:deploy/web/web/CACHE_ADDR"},
	"config-env-shadowed":                  {"config:deploy/web/web/CACHE_ADDR", "config:deploy/web/web/DB_URL", "config:deploy/web/web/POOL", "config:deploy/web/web/READ_TIMEOUT"},
	"config-key-missing":                   {"config:deploy/web/web/file:/etc/app/LOG"},
	"config-value-wrong":                   {"config:deploy/web/web/READ_TIMEOUT"},
	"configmap-deleted":                    {"config:deploy/web/web/object:configmap/app"},
	"data-poison-record":                   {"dependency:sts/db:5432"},
	"decoy-autoscaler-added":               {"platform:deploy/web"},
	"decoy-configmap-key-added":            {"config:deploy/web/web/object:configmap/app"},
	"decoy-env-added":                      {"delivery:deploy/web/web"},
	"decoy-image-rebuilt":                  {"delivery:deploy/web/web"},
	"decoy-probe-period-changed":           {"process:deploy/web/web"},
	"decoy-replicas-raised":                nil, // the fixture has no one-replica stateless Deployment
	"decoy-rollout-restarted":              {"delivery:deploy/web/web"},
	"decoy-warning-event":                  {"platform:deploy/web"},
	"dependency-auth-revoked-mysql":        {"dependency:sts/sql:3306"},
	"dependency-auth-revoked-postgres":     {"dependency:sts/db:5432"},
	"dependency-auth-revoked-redis":        {"dependency:deploy/cache:6379"},
	"dependency-connection-flood-mysql":    {"dependency:sts/sql:3306"},
	"dependency-connection-flood-postgres": {"dependency:sts/db:5432"},
	"dependency-connection-flood-redis":    {"dependency:deploy/cache:6379"},
	"dependency-connection-flood-tcp":      {"dependency:deploy/rpc:9090"},
	"dependency-delay":                     {"dependency:deploy/cache:6379", "dependency:deploy/rpc:9090", "dependency:sts/db:5432", "dependency:sts/docs:27017", "dependency:sts/sql:3306"},
	"dependency-disk-slow":                 {"data:pvc/data-db-0", "data:pvc/logs"},
	"dependency-made-replica-redis":        {"dependency:deploy/cache:6379"},
	"dependency-memory-full-redis":         {"dependency:deploy/cache:6379"},
	"dependency-packet-loss":               {"dependency:deploy/cache:6379", "dependency:deploy/rpc:9090", "dependency:sts/db:5432", "dependency:sts/docs:27017", "dependency:sts/sql:3306"},
	"dependency-password-changed-mysql":    {"dependency:sts/sql:3306"},
	"dependency-password-changed-postgres": {"dependency:sts/db:5432"},
	"dependency-password-changed-redis":    {"dependency:deploy/cache:6379"},
	"dependency-unreachable":               {"dependency:deploy/cache:6379", "dependency:deploy/rpc:9090", "dependency:sts/db:5432", "dependency:sts/docs:27017", "dependency:sts/sql:3306"},
	"dependency-writes-blocked-mongo":      {"dependency:sts/docs:27017"},
	"dependency-writes-blocked-mysql":      {"dependency:sts/sql:3306"},
	"dependency-writes-blocked-postgres":   {"dependency:sts/db:5432"},
	"dependency-writes-blocked-redis":      {"dependency:deploy/cache:6379"},
	"dependency-writes-rejected-mongo":     {"dependency:sts/docs:27017"},
	"dns-name-broken":                      {"link:web->db:5432"},
	"dns-policy-wrong":                     {"platform:deploy/web", "platform:ds/agent", "platform:sts/db"},
	"image-wrong":                          {"delivery:deploy/web/web"},
	"init-wait-hang":                       {"process:deploy/job/job", "process:deploy/web/web"},
	"link-delay":                           {"link:web->db:5432"},
	"link-loss":                            {"link:web->db:5432"},
	"liveness-probe-too-tight":             {"process:deploy/web/web"},
	"liveness-probe-wrong":                 {"process:deploy/web/web", "process:sts/db/db"},
	"load-surge":                           {"entry:svc/web"},
	"memory-limit-low":                     {"process:deploy/job/job", "process:deploy/web/web", "process:sts/db/db"},
	"network-policy-deny":                  {"link:web->db:5432"},
	"port-range-narrow":                    {"link:web->db:5432"},
	"process-cpu-starved":                  {"process:deploy/job/job", "process:deploy/web/web", "process:sts/db/db"},
	"process-fd-limit-low":                 {"process:deploy/job/job", "process:deploy/web/web", "process:sts/db/db"},
	"process-freeze":                       {"process:deploy/job/job", "process:deploy/web/web", "process:sts/db/db"},
	"process-shm-full":                     {"process:deploy/job/job", "process:deploy/web/web", "process:sts/db/db"},
	"rbac-permission-removed":              {"config:deploy/web/rbac/reader:0:get"},
	"readiness-probe-wrong":                {"process:deploy/web/web", "process:sts/db/db"},
	"rollout-strategy-unsafe":              {"process:deploy/web/web"},
	"runtime-gc-aggressive":                {"process:deploy/web/web"},
	"scale-to-zero":                        {"platform:deploy/web", "platform:sts/db"},
	"secret-key-missing":                   {"config:deploy/web/web/DB_URL"},
	"selector-mismatch":                    {"entry:svc/api", "entry:svc/db", "entry:svc/web"},
	"selector-too-broad":                   {"entry:svc/api"},
	"service-deleted":                      {"entry:svc/api", "entry:svc/db", "entry:svc/web"},
	"sidecar-port-conflict":                {"process:deploy/web/web", "process:sts/db/db"},
	"target-port-wrong":                    {"entry:svc/api", "entry:svc/web"},
	"admission-mutator":                    {"platform:deploy/web", "platform:sts/db"},
	"admission-slow":                       {"platform:deploy/web", "platform:sts/db"},
	"anti-affinity-unsatisfiable":          {"process:deploy/job/job", "process:deploy/web/web", "process:sts/db/db"},
	"autoscaler-broken":                    {"platform:deploy/web"},
	"host-port-conflict":                   {"process:deploy/web/web", "process:sts/db/db"},
	"namespace-limitrange-tight":           {"platform:deploy/web", "platform:sts/db"},
	"namespace-quota-tight":                {"platform:deploy/web", "platform:sts/db"},
	"node-selector-unsatisfiable":          {"process:deploy/job/job", "process:deploy/web/web", "process:sts/db/db"},
	"noisy-neighbor":                       {"process:deploy/job/job", "process:deploy/web/web", "process:sts/db/db"},
	"pod-security-restricted":              {"platform:deploy/web", "platform:sts/db"},
	"pvc-claim-wrong":                      {"data:pvc/logs"},
	"request-too-large":                    {"process:deploy/job/job", "process:deploy/web/web", "process:sts/db/db"},
	"rwo-volume-shared":                    {"data:pvc/logs"},
	"volume-node-conflict":                 {"data:pvc/data-db-0", "data:pvc/logs"},
}

func TestEveryGenericEntryHasMatchCase(t *testing.T) {
	m := fixture(t)
	for _, en := range All() {
		if en.App != "" {
			continue
		}
		want, ok := wantMatches[en.Name]
		if !ok {
			t.Errorf("%s: add it to wantMatches", en.Name)
			continue
		}
		var got []string
		for _, tg := range m.Targets {
			if en.Matches(tg) {
				got = append(got, tg.ID)
			}
		}
		sort.Strings(got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s matches %v, want %v", en.Name, got, want)
		}
	}
}

func TestShopPackLoadsAndBindsToItsTargets(t *testing.T) {
	if err := LoadPack("../../examples/shop", "shop"); err != nil {
		t.Fatal(err)
	}
	if err := LoadPack("../../examples/shop", "shop"); err != nil {
		t.Fatalf("second load: %v", err)
	}
	en, ok := Get("bad-build-conn-leak")
	if !ok || en.App != "shop" || en.Class() != AppSpecificHand {
		t.Fatalf("bad-build-conn-leak: %+v", en)
	}
	tg := targets.Target{ID: "delivery:deploy/api/api", Kind: "delivery", Attrs: map[string]any{"workload": "deploy/api", "container": "api"}}
	in, err := New(en, tg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := in.Resolve("ns")
	if err != nil {
		t.Fatal(err)
	}
	patch := r.Steps[0].Args.Str("patch")
	if !strings.HasSuffix(patch, "examples/shop/faults/conn-leak.patch") || !strings.HasPrefix(patch, "/") {
		t.Errorf("patch path %q is not resolved next to the entry", patch)
	}
	if en.Matches(target(t, "delivery:deploy/web/web")) {
		t.Error("an app-specific entry must match only its own target")
	}
}

// valid is a minimal valid entry; tests break one field at a time.
func valid() *Entry {
	return &Entry{
		Name: "x-test", Description: "d", FaultType: Slow, Location: "link", Trigger: Immediate,
		Persistence: PerWorkload, Family: "environment", Content: NoContent,
		Match:  Match{Kind: "link", Attrs: map[string]any{"client": "*"}},
		Params: []Param{{Name: "delay_ms", Help: "h", Default: 10, Min: 1, Max: 100, Strength: "higher"}},
		Action: "link-shape", Args: map[string]any{"workload": "{{target.client}}", "delay_ms": "{{param.delay_ms}}"},
		Symptom: "s", RootCause: RootCause{Summary: "s", Component: "{{target.client}}", Mechanism: "network-delay"},
		Evidence: []Evidence{{Signal: "s", Metric: "m"}}, GradeOn: GradeDiagnosis,
	}
}

func TestValidateRejects(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid entry: %v", err)
	}
	cases := map[string]func(*Entry){
		"unknown action":           func(e *Entry) { e.Action = "no-such" },
		"unknown argument":         func(e *Entry) { e.Args["speed"] = 1.0 },
		"literal out of range":     func(e *Entry) { e.Args["delay_ms"] = 99999.0 },
		"param range exceeds arg":  func(e *Entry) { e.Params[0].Max = 99999 },
		"param unbound":            func(e *Entry) { e.Args["delay_ms"] = 5.0 },
		"unknown param binding":    func(e *Entry) { e.Args["jitter_ms"] = "{{param.nope}}" },
		"missing required arg":     func(e *Entry) { delete(e.Args, "workload") },
		"action wrong target kind": func(e *Entry) { e.Match.Kind = "config"; e.Location = "config" },
		"artifact action not per-artifact": func(e *Entry) {
			e.Action, e.Args, e.Params = "patch-field", map[string]any{"object": "{{target.ref}}", "path": "/x", "value": 1.0}, nil
		},
		"no root cause":             func(e *Entry) { e.RootCause = RootCause{} },
		"unknown mechanism":         func(e *Entry) { e.RootCause.Mechanism = "goblins-ate-it" },
		"no evidence":               func(e *Entry) { e.Evidence = nil },
		"evidence two checks":       func(e *Entry) { e.Evidence[0].Kubectl = []string{"get", "pods"} },
		"kubectl without expect":    func(e *Entry) { e.Evidence[0] = Evidence{Signal: "s", Kubectl: []string{"get", "pods"}} },
		"recovery without fix":      func(e *Entry) { e.GradeOn = "" },
		"bad grade_on":              func(e *Entry) { e.GradeOn = "vibes" },
		"fix without effect":        func(e *Entry) { e.Fixes = []Fix{{Name: "f", Steps: []FixStep{{Kubectl: []string{"x"}}}}} },
		"two strength knobs":        func(e *Entry) { e.Params = append(e.Params, Param{Name: "j", Help: "h", Max: 5, Strength: "higher"}) },
		"default outside range":     func(e *Entry) { e.Params[0].Default = 500 },
		"bad fault type":            func(e *Entry) { e.FaultType = "weird" },
		"content without content":   func(e *Entry) { e.RootCause.Summary = "{{content.x}}" },
		"bad after":                 func(e *Entry) { e.Action, e.Steps = "", []Step{{Action: "link-shape", Args: e.Args, After: "soon"}} },
		"procedure without command": func(e *Entry) { e.Procedures = []Procedure{{Name: "p", Workload: "deploy/tools"}} },
		"procedure bad pattern":     func(e *Entry) { e.Procedures = []Procedure{{Name: "p", Workload: "deploy/tools", Command: "a("}} },
		"prepare only": func(e *Entry) {
			e.Action, e.Steps = "", []Step{{Action: "link-shape", Args: e.Args, Prepare: true}}
		},
		"prepare after the fault": func(e *Entry) {
			e.Action, e.Steps = "", []Step{{Action: "link-shape", Args: e.Args}, {Action: "link-shape", Args: e.Args, Prepare: true}}
		},
		"procedure twice": func(e *Entry) {
			e.Procedures = []Procedure{{Name: "p", Workload: "deploy/a", Command: "x"}, {Name: "p", Workload: "deploy/b", Command: "y"}}
		},
	}
	for name, breakIt := range cases {
		e := valid()
		breakIt(e)
		if err := e.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	if _, err := Parse([]byte("name: x\nacton: link-shape\n")); err == nil {
		t.Fatal("a typo in a field name must be an error")
	}
}

func TestResolveBindings(t *testing.T) {
	en, _ := Get("config-value-wrong")
	in, err := New(en, target(t, "config:deploy/web/web/READ_TIMEOUT"), map[string]float64{"value_ms": 7}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := in.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	a := r.Steps[0].Args
	if a.Str("path") != "/spec/template/spec/containers/name=web/env/name=READ_TIMEOUT/value" || a.Str("value") != "7ms" || !a.Bool("wait_rollout") {
		t.Errorf("args %v", a)
	}
	if r.RootCause.Summary != "Setting READ_TIMEOUT of deploy/web was changed to 7ms in a rollout" || r.RootCause.Location != "config" || r.RootCause.Mechanism != "config-value-wrong" {
		t.Errorf("root cause %+v", r.RootCause)
	}
	if got := r.Evidence[0].Expect; got != "^7ms$" {
		t.Errorf("evidence expect %q", got)
	}
	if r.Fixes[0].Name != "Roll deploy/web back to the previous revision" {
		t.Errorf("fix name %q", r.Fixes[0].Name)
	}
	if got := strings.Join(r.Fixes[0].Steps[0].Kubectl, " "); got != "rollout undo deploy/web" {
		t.Errorf("fix %q", got)
	}

	sel, _ := Get("selector-mismatch")
	in, _ = New(sel, target(t, "entry:svc/web"), nil, nil)
	r, err = in.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	if p := r.Steps[0].Args["path"]; !reflect.DeepEqual(p, []any{"spec", "selector", "app"}) {
		t.Errorf("path %v", p)
	}
	if f := r.Fixes[0].Steps[0].Kubectl; f[len(f)-1] != `{"spec":{"selector":{"app":"web"}}}` {
		t.Errorf("fix patch %q", f[len(f)-1])
	}
	dep, _ := Get("dependency-delay")
	in, _ = New(dep, target(t, "dependency:sts/db:5432"), nil, nil)
	r, _ = in.Resolve("demo")
	if v, ok := r.Steps[0].Args["delay_ms"].(float64); !ok || v != 300 {
		t.Errorf("a whole binding keeps the number type: %#v", r.Steps[0].Args["delay_ms"])
	}
}

func TestInstanceJSONRoundTripAndID(t *testing.T) {
	en, _ := Get("link-delay")
	in, err := New(en, target(t, "link:web->db:5432"), map[string]float64{"delay_ms": 800}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.ID() != "link-delay@link:web->db:5432?delay_ms=800" {
		t.Errorf("ID %s", in.ID())
	}
	b, _ := json.Marshal(in)
	var back Instance
	if err := json.Unmarshal(b, &back); err != nil || back.ID() != in.ID() || back.Validate() != nil {
		t.Fatalf("round trip: %v %s", err, back.ID())
	}
	tm, tg, ps, err := ParseID(in.ID())
	if err != nil || tm != "link-delay" || tg != "link:web->db:5432" || ps["delay_ms"] != 800 {
		t.Errorf("ParseID: %s %s %v %v", tm, tg, ps, err)
	}
	if _, err := New(en, target(t, "link:web->db:5432"), map[string]float64{"delay_ms": 99999}, nil); err == nil {
		t.Error("parameter outside the safe range accepted")
	}
	if _, err := New(en, target(t, "link:broken"), nil, nil); err == nil {
		t.Error("instance on a target the entry does not fit accepted")
	}
}

func TestExpandSkipsGeneratedWithoutContent(t *testing.T) {
	var generic []*Entry
	for _, en := range All() {
		if en.App == "" {
			generic = append(generic, en)
		}
	}
	ins, skipped := Expand(fixture(t), generic, nil)
	n := 0
	for _, w := range wantMatches {
		n += len(w)
	}
	if len(ins) != n-1 || len(skipped) != 1 || skipped[0].Template != "data-poison-record" {
		t.Fatalf("%d instances, skipped %v", len(ins), skipped)
	}
	content := []ContentEntry{{Template: "data-poison-record", Target: "dependency:sts/db:5432", Kind: Generated,
		Content: json.RawMessage(`{"database":"d","user":"u","poison":"P","restore":"R","check":"C"}`)}}
	ins, skipped = Expand(fixture(t), generic, content)
	if len(ins) != n || len(skipped) != 0 {
		t.Fatalf("with content: %d instances, skipped %v", len(ins), skipped)
	}
}

// recorder is a fake action that records calls in memory.
type recorder struct {
	mu  sync.Mutex
	on  map[string]bool
	log []string
}

func (r *recorder) Spec() action.Spec {
	return action.Spec{Name: "test-recorder", Describe: "test", Targets: []string{"link"}, Blast: action.BlastPod, Persistence: action.PerInstance,
		Args: []action.Arg{{Name: "name", Type: action.String, Help: "h", Required: true}}}
}
func (r *recorder) Inject(_ context.Context, _ env.Env, c action.Call) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.on[c.Args.Str("name")] = true
	r.log = append(r.log, "inject "+c.Args.Str("name"))
	return nil
}
func (r *recorder) Active(_ context.Context, _ env.Env, c action.Call) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.on[c.Args.Str("name")], nil
}
func (r *recorder) Undo(_ context.Context, _ env.Env, c action.Call) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.on, c.Args.Str("name"))
	r.log = append(r.log, "undo "+c.Args.Str("name"))
	return nil
}

// isOn, drop, clearLog and lines are the test's own reads and writes of the
// recorder, under its lock (the take goroutines read it too).
func (r *recorder) isOn(n string) bool { r.mu.Lock(); defer r.mu.Unlock(); return r.on[n] }
func (r *recorder) drop(n string)      { r.mu.Lock(); defer r.mu.Unlock(); delete(r.on, n) }
func (r *recorder) clearLog()          { r.mu.Lock(); defer r.mu.Unlock(); r.log = nil }
func (r *recorder) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.log...)
}

var rec = &recorder{on: map[string]bool{}}

func init() { action.Register(rec) }

func TestRunnerStepsWithDelay(t *testing.T) {
	en := valid()
	en.Name, en.Params, en.Action, en.Args = "x-steps", nil, "", nil
	en.Persistence = PerInstance
	en.Steps = []Step{
		{Action: "test-recorder", Args: map[string]any{"name": "build"}},
		{Action: "test-recorder", Args: map[string]any{"name": "trigger"}, After: "2s"},
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() })
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := AsFault(in, action.App{})
	if err != nil {
		t.Fatal(err)
	}
	clk := withClock(r)
	ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
	if on, _ := r.Active(ctx, e); on {
		t.Fatal("active before inject")
	}
	if err := r.Inject(ctx, e); err != nil {
		t.Fatal(err)
	}
	if on, _ := r.Active(ctx, e); !on || rec.isOn("trigger") {
		t.Fatalf("after inject: active=%v trigger=%v (the delayed step must wait)", on, rec.isOn("trigger"))
	}
	if acted, _ := r.Reapply(ctx, e); acted {
		t.Fatal("reapply ran the delayed step early")
	}
	clk.Advance(2100 * time.Millisecond)
	if acted, err := r.Reapply(ctx, e); !acted || err != nil || !rec.isOn("trigger") {
		t.Fatalf("reapply after the delay: %v %v", acted, err)
	}
	rec.drop("trigger") // a replacement pod lost the trigger
	if acted, _ := r.Reapply(ctx, e); !acted || !rec.isOn("trigger") {
		t.Fatal("a delayed step that was removed must be put back")
	}
	rec.drop("build") // someone rolled back the build: per-instance steps are not put back
	if acted, _ := r.Reapply(ctx, e); acted || rec.isOn("build") {
		t.Fatal("a removed non-delayed step of a per-instance entry was put back")
	}
	if on, _ := r.Active(ctx, e); on {
		t.Fatal("active although the first step was removed")
	}
	rec.clearLog()
	if err := r.Undo(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.lines(), []string{"undo trigger", "undo build"}) {
		t.Errorf("undo order %v", rec.lines())
	}
}

func TestDiagnosisJSON(t *testing.T) {
	var d Diagnosis
	err := json.Unmarshal([]byte(`{"component":"sts/postgres","location":"dependency","fault_type":"slow","mechanism":"network-delay","summary":"pg slow"}`), &d)
	if err != nil || d.Mechanism != "network-delay" || d.Component != "sts/postgres" {
		t.Fatalf("%+v %v", d, err)
	}
	if _, ok := Mechanisms[d.Mechanism]; !ok {
		t.Error("vocabulary")
	}
}

// A target read from a saved snapshot holds placeholders instead of values:
// it can be described but never injected.
func TestAsFaultRefusesSnapshotTarget(t *testing.T) {
	en, ok := Get("process-cpu-starved")
	if !ok {
		t.Fatal("no process-cpu-starved")
	}
	tg := targets.Target{ID: "process:deploy/web/web", Kind: targets.KindProcess,
		Attrs: map[string]any{"workload": "deploy/web", "container": "web", "wrong_value": targets.ValueOmitted}}
	in, err := New(en, tg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = AsFault(in, action.App{})
	if err == nil || !strings.Contains(err.Error(), "snapshot") {
		t.Fatalf("AsFault on a snapshot target: %v", err)
	}
	// the error says how to get a live map (a config or env value target needs one)
	for _, want := range []string{"fault admit", "without --targets", "targets --namespace", "--out"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not say %q: %v", want, err)
		}
	}
}

// TestRunnerPrepare: a prepare step runs in Prepare (before the window) and not
// again in Inject; without Prepare, Inject runs it; Undo undoes it last.
func TestRunnerPrepare(t *testing.T) {
	en := valid()
	en.Name, en.Params, en.Action, en.Args = "x-prepare", nil, "", nil
	en.Persistence = PerInstance
	en.Steps = []Step{
		{Action: "test-recorder", Args: map[string]any{"name": "backup"}, Prepare: true},
		{Action: "test-recorder", Args: map[string]any{"name": "loss"}},
	}
	if err := en.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, prepare := range []bool{true, false} {
		r, err := AsFault(in, action.App{})
		if err != nil {
			t.Fatal(err)
		}
		ctx, e := context.Background(), env.Env{StateDir: t.TempDir()}
		rec.clearLog()
		if prepare {
			if err := r.Prepare(ctx, e); err != nil {
				t.Fatal(err)
			}
			if !rec.isOn("backup") || rec.isOn("loss") {
				t.Fatalf("prepare ran %v", rec.lines())
			}
		}
		if err := r.Inject(ctx, e); err != nil {
			t.Fatal(err)
		}
		if err := r.Undo(ctx, e); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(rec.lines(), ","); got != "inject backup,inject loss,undo loss,undo backup" {
			t.Errorf("prepare=%v: %s", prepare, got)
		}
	}
}

func TestInstanceTriggersWinOverTheEntrys(t *testing.T) {
	en := valid()
	en.Name = "x-triggers"
	en.Triggers = []string{"pod-restart component"}
	if err := en.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	in, err := New(en, target(t, "link:web->db:5432"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := in.ID()
	r, _ := AsFault(in, action.App{})
	if got := r.Triggers(); len(got) != 1 || got[0] != "pod-restart component" {
		t.Fatalf("entry triggers %v", got)
	}
	in.Triggers = []string{}
	r, _ = AsFault(in, action.App{})
	if got := r.Triggers(); got == nil || len(got) != 0 || in.ID() != id {
		t.Fatalf("instance triggers %v (id %s)", got, in.ID())
	}
	bad := valid()
	bad.Triggers = []string{"always", "load-step"}
	if bad.Validate() == nil {
		t.Fatal("always must stand alone")
	}
	bad.Triggers = []string{"reboot"}
	if bad.Validate() == nil {
		t.Fatal("unknown trigger kind accepted")
	}
}

// A whole binding keeps the number type unless it ends in |text, which writes the number as a string (a ConfigMap value).
func TestBindingTextSuffixWritesTheNumberAsAString(t *testing.T) {
	s := scope{params: map[string]float64{"retries": 30}}
	if v, err := s.bind("{{param.retries}}"); err != nil || v != float64(30) {
		t.Fatalf("whole binding: %#v %v", v, err)
	}
	if v, err := s.bind("{{param.retries|text}}"); err != nil || v != "30" {
		t.Fatalf("|text: %#v %v", v, err)
	}
	if v, err := s.bind(map[string]any{"K": "{{ param.retries|text }}", "L": "x{{param.retries}}"}); err != nil || !reflect.DeepEqual(v, map[string]any{"K": "30", "L": "x30"}) {
		t.Fatalf("in a map: %#v %v", v, err)
	}
	if got := names("{{param.retries|text}}"); !reflect.DeepEqual(got, []string{"param.retries"}) {
		t.Fatalf("names: %v", got)
	}
}

// `settle` is an optional per-entry wait after a fix: a Go duration above 0
// and at most MaxSettle.
func TestEntrySettle(t *testing.T) {
	en := valid()
	if en.SettleTime() != 0 {
		t.Fatalf("absent settle: %v", en.SettleTime())
	}
	for _, ok := range []string{"1m", "3m", "90s", "10m"} {
		en.Settle = ok
		if err := en.Validate(); err != nil {
			t.Errorf("settle %q: %v", ok, err)
		}
		if d, _ := time.ParseDuration(ok); en.SettleTime() != d {
			t.Errorf("settle %q read as %v", ok, en.SettleTime())
		}
	}
	for _, bad := range []string{"soon", "3", "0s", "-1m", "11m"} {
		en.Settle = bad
		if err := en.Validate(); err == nil || !strings.Contains(err.Error(), "settle") {
			t.Errorf("settle %q accepted: %v", bad, err)
		}
	}
}

// The settle is read from the entry's YAML and reaches the runner's fault.
func TestEntrySettleLoadsAndReachesTheFault(t *testing.T) {
	en, err := Parse([]byte("name: x-test\nsettle: 2m\n"))
	if err != nil {
		t.Fatal(err)
	}
	if en.Settle != "2m" {
		t.Fatalf("Settle = %q", en.Settle)
	}
	var f fault.Fault = &Runner{en: en}
	if s, ok := f.(fault.Settler); !ok || s.Settle() != 2*time.Minute {
		t.Fatalf("the runner's fault does not report the entry's settle: %v", f)
	}
}
