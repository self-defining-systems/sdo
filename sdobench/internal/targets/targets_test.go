package targets

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func TestParseProcNetTCP(t *testing.T) {
	in := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1
   1: 0A000005:1F90 0A000009:C350 01 00000000:00000000 00:00000000 00000000     0        0 2
   2: 0A000005:A000 64E9600A:1538 01 00000000:00000000 00:00000000 00000000     0        0 3
   3: 0A000005:A001 64E9600A:1538 06 00000000:00000000 00:00000000 00000000     0        0 4
   4: 0100007F:A002 0100007F:1F90 01 00000000:00000000 00:00000000 00000000     0        0 5
`
	conns, listening := parseProcNetTCP(in)
	if !listening[8080] {
		t.Fatal("8080 should be listening")
	}
	// row 1 is inbound (local port listening), row 3 is TIME_WAIT-ish
	var got []string
	for _, c := range conns {
		got = append(got, fmt.Sprintf("%s:%d", c.RemoteIP, c.RemotePort))
	}
	if strings.Join(got, ",") != "10.96.233.100:5432,127.0.0.1:8080" {
		t.Fatalf("conns = %v", got)
	}
	ip, port, err := parseHexAddr("0000000000000000FFFF00000A000005:1F90")
	if err != nil || ip != "5.0.0.10" || port != 8080 {
		t.Fatalf("v4-mapped: %s %d %v", ip, port, err)
	}
	if _, _, err := parseHexAddr("zz"); err == nil {
		t.Fatal("want error")
	}
}

func TestHandshakeRecognition(t *testing.T) {
	cases := []struct {
		name  string
		reply map[string][]byte // probe name -> reply
		want  string
	}{
		{"postgres", map[string][]byte{"postgres-sslrequest": {'N'}}, ProtoPostgres},
		{"postgres error", map[string][]byte{"postgres-sslrequest": append([]byte{'E', 0, 0, 0, 6}, "Hi"...)}, ProtoPostgres},
		{"redis", map[string][]byte{"redis-ping": []byte("+PONG\r\n")}, ProtoRedis},
		{"redis auth", map[string][]byte{"redis-ping": []byte("-NOAUTH Authentication required.\r\n")}, ProtoRedis},
		{"mysql", map[string][]byte{"passive": append([]byte{0x4a, 0, 0, 0, 10}, "8.0.33\x00rest"...)}, ProtoMySQL},
		{"mongo", map[string][]byte{"mongo-ismaster": {0x40, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 8, 0}}, ProtoMongo},
		{"http answers garbage", map[string][]byte{"postgres-sslrequest": []byte("HTTP/1.1 400 Bad Request")}, ProtoHTTP},
		{"http", map[string][]byte{"http-get": []byte("HTTP/1.0 200 OK")}, ProtoHTTP},
		{"memcached", map[string][]byte{"memcached-version": []byte("VERSION 1.6.21\r\n")}, ProtoMemcached},
		{"unknown", nil, ProtoTCP},
	}
	for _, c := range cases {
		idx := -1
		send := func(payload []byte) ([]byte, error) {
			idx++
			return c.reply[handshakes[idx].Name], nil
		}
		got, _, _, err := classify(send)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q err %v want %q", c.name, got, err, c.want)
		}
	}
	if _, _, _, err := classify(func([]byte) ([]byte, error) { return nil, fmt.Errorf("refused") }); err == nil {
		t.Error("connect failure should be an error")
	}
	req := mongoIsMaster()
	if isMongoReply(req) {
		t.Error("mongo request recognised as reply")
	}
}

func TestParseHexDump(t *testing.T) {
	b := parseHexDump(" 2b 50 4f 4e 47 0d 0a\n")
	if string(b) != "+PONG\r\n" {
		t.Fatalf("%q", b)
	}
}

func TestClassifyValue(t *testing.T) {
	svcs := []service{{Metadata: meta{Name: "db"}}, {Metadata: meta{Name: "cache"}}}
	svcs[0].Spec.ClusterIP = "10.1.1.1"
	r := newResolver("ns", svcs, nil)
	cases := []struct{ in, looks, to string }{
		{"cache:6379", "address", "cache"},
		{"postgres://u:p@db.ns.svc.cluster.local:5432/x?sslmode=disable", "address", "db"},
		{"host=db port=5432 user=x", "address", "db"},
		{"10.1.1.1:80", "address", "db"},
		{"db-0.db", "address", "db"},
		{"other.example:80", "address", ""},
		{"2s", "duration", ""},
		{"1h30m", "duration", ""},
		{"200ms", "duration", ""},
		{"10", "number", ""},
		{"debug", "", ""},
		{"", "", ""},
	}
	for _, c := range cases {
		l, to := r.classifyValue(c.in)
		if l != c.looks || to != c.to {
			t.Errorf("%q: got %q/%q want %q/%q", c.in, l, to, c.looks, c.to)
		}
	}
}

// kubectl JSON fixture for a tiny app: web -> db (stateful), web exposed by NodePort.
func fixture() string {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	items := []string{
		`{"kind":"Deployment","metadata":{"name":"web","annotations":{"deployment.kubernetes.io/revision":"3"}},"spec":{"replicas":2,"selector":{"matchLabels":{"app":"web"}},"template":{"spec":{"serviceAccountName":"web-sa","volumes":[{"name":"cfg","configMap":{"name":"app"}},{"name":"tok","secret":{"secretName":"s","items":[{"key":"url","path":"u/url.txt"}]}}],"containers":[{"name":"c","image":"img:1","envFrom":[{"configMapRef":{"name":"app"}}],"volumeMounts":[{"name":"cfg","mountPath":"/etc/app"},{"name":"tok","mountPath":"/etc/tok/"}],"ports":[{"name":"http","containerPort":8080}],"env":[{"name":"DB","valueFrom":{"secretKeyRef":{"name":"s","key":"url"}}},{"name":"T","value":"2s"}],"readinessProbe":{"httpGet":{"path":"/r","port":8080},"periodSeconds":3},"resources":{"limits":{"cpu":"1"}}}]}}},"status":{"readyReplicas":2}}`,
		`{"kind":"StatefulSet","metadata":{"name":"db"},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"db"}},"template":{"spec":{"containers":[{"name":"c","image":"img:2"}]}},"volumeClaimTemplates":[{"metadata":{"name":"data"}}]},"status":{"updateRevision":"db-abc"}}`,
		`{"kind":"Service","metadata":{"name":"web"},"spec":{"type":"NodePort","clusterIP":"10.0.0.1","selector":{"app":"web"},"ports":[{"port":80,"targetPort":"http","nodePort":30001,"protocol":"TCP"}]}}`,
		`{"kind":"Service","metadata":{"name":"db"},"spec":{"type":"ClusterIP","clusterIP":"10.0.0.2","selector":{"app":"db"},"ports":[{"port":5432,"targetPort":5432,"protocol":"TCP"}]}}`,
		`{"kind":"PersistentVolumeClaim","metadata":{"name":"data-db-0"},"spec":{"resources":{"requests":{"storage":"1Gi"}}}}`,
		`{"kind":"ConfigMap","metadata":{"name":"app"},"data":{"LOG":"info","UPSTREAM":"cache.ns:6379","app.json":"{\"flags\":{\"pay\":{\"defaultVariant\":\"off\",\"timeout\":\"2s\",\"limit\":5,\"dsn\":\"postgres://u:pw@h/x\"}}}","notes.txt":"free text, not structured"}}`,
		`{"kind":"Role","metadata":{"name":"reader"},"rules":[{"apiGroups":[""],"resources":["configmaps"],"verbs":["get","list"]},{"apiGroups":["apps"],"resources":["deployments"],"verbs":["get"]}]}`,
		`{"kind":"RoleBinding","metadata":{"name":"rb"},"subjects":[{"kind":"ServiceAccount","name":"web-sa"}],"roleRef":{"kind":"Role","name":"reader"}}`,
		`{"kind":"Secret","metadata":{"name":"s"},"data":{"url":"` + b64("postgres://db:5432/x") + `"}}`,
		`{"kind":"Pod","metadata":{"name":"web-1","labels":{"app":"web"}},"spec":{"nodeName":"n1"},"status":{"phase":"Running","podIP":"10.244.0.5","containerStatuses":[{"containerID":"containerd://aaa"}]}}`,
		`{"kind":"Pod","metadata":{"name":"db-0","labels":{"app":"db"}},"spec":{"nodeName":"n2"},"status":{"phase":"Running","podIP":"10.244.1.7","containerStatuses":[{"containerID":"containerd://bbb"}]}}`,
	}
	return `{"items":[` + strings.Join(items, ",") + `]}`
}

func fakeRunner() env.Runner {
	return func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		all := strings.Join(args, " ")
		switch {
		case name == "kubectl":
			return []byte(fixture()), nil
		case strings.Contains(all, "crictl inspect") && strings.HasSuffix(all, "aaa"):
			return []byte(`{"info":{"pid":111}}`), nil
		case strings.Contains(all, "crictl inspect"):
			return []byte(`{"info":{"pid":222}}`), nil
		case strings.Contains(all, "nsenter -t 111"):
			// web connects to db ClusterIP:5432, to itself's listener inbound, and to its own Service (same workload, skipped)
			return []byte(`  sl
   0: 00000000:1F90 00000000:0000 0A 0 0 0 0 0 0 1
   1: 0A00F405:A000 0200000A:1538 01 0 0 0 0 0 0 2
   2: 0A00F405:A001 0200000A:1538 01 0 0 0 0 0 0 3
   3: 0A00F405:A002 0100000A:0050 01 0 0 0 0 0 0 4
`), nil
		case strings.Contains(all, "nsenter -t 222"):
			return []byte("  sl\n   0: 00000000:1538 00000000:0000 0A 0 0 0 0 0 0 1\n"), nil
		case strings.Contains(all, "/dev/tcp"):
			if strings.Contains(all, "10.244.1.7 5432") && strings.Contains(all, `\x04\xd2\x16\x2f`) {
				return []byte(" 4e\n"), nil
			}
			if strings.Contains(all, "10.244.0.5 8080") && strings.Contains(all, "GET") == false && strings.Contains(all, `\x47\x45\x54`) {
				return []byte(" 48 54 54 50 2f 31 2e 31\n"), nil
			}
			return nil, nil
		}
		return nil, fmt.Errorf("unexpected %s %s", name, all)
	}
}

func TestDiscoverFixture(t *testing.T) {
	e := env.Env{Namespace: "ns"}.WithRunner(fakeRunner())
	m, err := Discover(context.Background(), e, Options{})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Target{}
	for _, tg := range m.Targets {
		byID[tg.ID] = tg
	}
	for _, id := range []string{
		"entry:svc/web", "entry:svc/db", "process:deploy/web/c", "process:sts/db/c",
		"dependency:sts/db:5432", "link:web->db:5432", "data:pvc/data-db-0",
		"delivery:deploy/web/c", "platform:sts/db", "config:deploy/web/c/DB", "config:deploy/web/c/T",
	} {
		if _, ok := byID[id]; !ok {
			t.Errorf("missing target %s", id)
		}
	}
	if byID["dependency:sts/db:5432"].Attrs["kind"] != ProtoPostgres || byID["dependency:sts/db:5432"].Attrs["stateful"] != true {
		t.Errorf("db dependency: %+v", byID["dependency:sts/db:5432"].Attrs)
	}
	// holds_data: the data store's workload, not the stateless web.
	for id, want := range map[string]bool{"platform:sts/db": true, "process:sts/db/c": true, "delivery:deploy/web/c": false, "process:deploy/web/c": false} {
		if got := byID[id].Attrs["holds_data"]; got != want {
			t.Errorf("%s holds_data = %v, want %v", id, got, want)
		}
	}
	if byID["entry:svc/web"].Attrs["external_via"] != "nodeport" {
		t.Errorf("web entry: %+v", byID["entry:svc/web"].Attrs)
	}
	if byID["link:web->db:5432"].Attrs["connections"] != 2 || byID["link:web->db:5432"].Attrs["samples_seen"] != 1 {
		t.Errorf("link: %+v", byID["link:web->db:5432"].Attrs)
	}
	if byID["data:pvc/data-db-0"].Attrs["node"] != "n2" {
		t.Errorf("data target node: %+v", byID["data:pvc/data-db-0"].Attrs)
	}
	if _, ok := byID["dependency:deploy/web:80"]; ok {
		t.Error("external http entry must not be a dependency")
	}
	if len(m.Targets) > 0 {
		for id := range byID {
			if strings.HasPrefix(id, "link:") && id != "link:web->db:5432" {
				t.Errorf("unexpected link %s", id)
			}
		}
	}
	db := byID["config:deploy/web/c/DB"]
	if db.Attrs["looks_like"] != "address" || db.Attrs["resolves_to_service"] != "db" || !db.Guess {
		t.Errorf("DB config: %+v", db)
	}
	if byID["config:deploy/web/c/T"].Attrs["looks_like"] != "duration" {
		t.Errorf("T config: %+v", byID["config:deploy/web/c/T"])
	}
	if _, err := json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	if s := Summary(m); !strings.Contains(s, "link:web->db:5432") {
		t.Errorf("summary: %s", s)
	}
}

func TestDiscoverConfigFilesObjectsAndRBAC(t *testing.T) {
	e := env.Env{Namespace: "ns"}.WithRunner(fakeRunner())
	m, err := Discover(context.Background(), e, Options{})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Target{}
	for _, tg := range m.Targets {
		byID[tg.ID] = tg
	}
	f := byID["config:deploy/web/c/file:/etc/app/LOG"]
	if f.Attrs["via"] != "file" || f.Attrs["object"] != "configmap/app" || f.Attrs["key"] != "LOG" || f.Attrs["value_json"] != `"info"` {
		t.Errorf("mounted configmap key: %+v", f)
	}
	if _, ok := byID["config:deploy/web/c/file:/etc/tok/u/url.txt"]; !ok {
		t.Error("secret item mounted at /etc/tok/u/url.txt is missing")
	}
	if v, ok := byID["config:deploy/web/c/file:/etc/tok/u/url.txt"].Attrs["value_json"]; ok {
		t.Errorf("secret content leaked into the target: %v", v)
	}
	up := byID["config:deploy/web/c/UPSTREAM"]
	if up.Attrs["via"] != "envFrom" || up.Attrs["looks_like"] != "address" || up.Attrs["wrong_value"] != "cache.ns-old:6379" {
		t.Errorf("UPSTREAM: %+v", up)
	}
	o := byID["config:deploy/web/c/object:configmap/app"]
	if o.Attrs["object_name"] != "app" || len(o.Attrs["keys"].([]string)) != 4 || o.Attrs["object_data"] == nil {
		t.Errorf("configmap object: %+v", o)
	}
	so := byID["config:deploy/web/c/object:secret/s"]
	if so.Attrs["object_kind"] != "secret" || so.Attrs["object_data"] != nil {
		t.Errorf("secret object: %+v", so)
	}
	r := byID["config:deploy/web/rbac/reader:0:get"]
	if r.Attrs["role"] != "role/reader" || r.Attrs["service_account"] != "web-sa" {
		t.Fatalf("rbac: %+v", r)
	}
	after, _ := json.Marshal(r.Attrs["rules_after"])
	if !strings.Contains(string(after), `"verbs":["list"]`) || !strings.Contains(string(after), "deployments") {
		t.Errorf("rules_after %s", after)
	}
	dep, _ := json.Marshal(byID["config:deploy/web/rbac/reader:1:get"].Attrs["rules_after"])
	if strings.Contains(string(dep), "deployments") {
		t.Errorf("a rule with no verb left must go: %s", dep)
	}
	if byID["link:web->db:5432"].Attrs["dest_pod_port"] != 5432 {
		t.Errorf("link: %+v", byID["link:web->db:5432"].Attrs)
	}
}

func TestWrongValueReplacesTheHostOnly(t *testing.T) {
	cases := map[string]string{
		"postgres://u:p@postgres:5432/shop?sslmode=disable": "postgres://u:p@postgres-old:5432/shop?sslmode=disable",
		"redis:6379":           "redis-old:6379",
		"host=db port=5432":    "host=db-old port=5432",
		"http://10.0.0.5:8080": "http://192.0.2.1:8080",
	}
	for in, want := range cases {
		if got := wrongValue(in, "address"); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}
