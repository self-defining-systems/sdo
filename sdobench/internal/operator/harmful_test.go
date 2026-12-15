package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Synthetic namespaces shaped like the example apps: a database StatefulSet
// with a claim template, databases as Deployments with their own claims,
// databases without any claim, and an app without probes.

type ctr struct {
	name, image string
	port        int
	probes      bool // readiness and liveness
	limits      bool
}

type wl struct {
	kind, name string
	ctrs       []ctr
	claim      string // claim mounted by its pod ("" none)
	pods       int    // default 1
}

type svc struct {
	name, typ, app string
	port, nodePort int
}

func ns(wls []wl, svcs []svc, pvcs ...string) []byte {
	var items []any
	for _, p := range pvcs {
		items = append(items, map[string]any{"kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": p}, "status": map[string]any{"phase": "Bound"}})
	}
	for _, w := range wls {
		var cs []any
		for _, c := range w.ctrs {
			m := map[string]any{"name": c.name, "image": c.image}
			if c.port != 0 {
				m["ports"] = []any{map[string]any{"containerPort": c.port}}
			}
			if c.probes {
				m["readinessProbe"] = map[string]any{"httpGet": map[string]any{"path": "/readyz", "port": c.port}}
				m["livenessProbe"] = map[string]any{"httpGet": map[string]any{"path": "/healthz", "port": c.port}}
			}
			if c.limits {
				m["resources"] = map[string]any{"limits": map[string]any{"cpu": "500m"}}
			}
			cs = append(cs, m)
		}
		labels := map[string]any{"app": w.name}
		items = append(items, map[string]any{"kind": w.kind, "metadata": map[string]any{"name": w.name},
			"spec": map[string]any{"selector": map[string]any{"matchLabels": labels},
				"template": map[string]any{"metadata": map[string]any{"labels": labels}, "spec": map[string]any{"containers": cs}}}})
		n := w.pods
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			pod := map[string]any{"kind": "Pod", "metadata": map[string]any{"name": fmt.Sprintf("%s-%d", w.name, i), "labels": labels},
				"spec": map[string]any{}}
			if w.claim != "" {
				pod["spec"] = map[string]any{"volumes": []any{map[string]any{"name": "data", "persistentVolumeClaim": map[string]any{"claimName": w.claim}}}}
			}
			items = append(items, pod)
		}
	}
	for _, s := range svcs {
		p := map[string]any{"port": s.port, "targetPort": s.port}
		if s.nodePort != 0 {
			p["nodePort"] = s.nodePort
		}
		items = append(items, map[string]any{"kind": "Service", "metadata": map[string]any{"name": s.name},
			"spec": map[string]any{"type": s.typ, "selector": map[string]any{"app": s.app}, "ports": []any{p}}})
	}
	b, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		panic(err)
	}
	return b
}

func shopNS() []byte {
	return ns([]wl{
		{kind: "Deployment", name: "api", ctrs: []ctr{{name: "api", image: "sdobench/shop:dev", port: 8080, probes: true, limits: true}}, pods: 2},
		{kind: "StatefulSet", name: "postgres", ctrs: []ctr{{name: "postgres", image: "postgres:16", port: 5432, probes: true}}, claim: "data-postgres-0"},
	}, []svc{{name: "api", typ: "NodePort", app: "api", port: 8080, nodePort: 30081}, {name: "postgres", typ: "ClusterIP", app: "postgres", port: 5432}},
		"data-postgres-0")
}

// Databases are Deployments, each with its own claim; the entry has a probe.
func hotelNS() []byte {
	return ns([]wl{
		{kind: "Deployment", name: "frontend", ctrs: []ctr{{name: "frontend", image: "sdobench/hotel:dev", port: 5000, probes: true}}},
		{kind: "Deployment", name: "search", ctrs: []ctr{{name: "search", image: "sdobench/hotel:dev", port: 8082, probes: true}}},
		{kind: "Deployment", name: "memcached-rate", ctrs: []ctr{{name: "memcached", image: "memcached:1.6"}}},
		{kind: "Deployment", name: "mongodb-rate", ctrs: []ctr{{name: "mongo", image: "mongo:4.4.6", port: 27017}}, claim: "mongodb-rate"},
		{kind: "Deployment", name: "mongodb-geo", ctrs: []ctr{{name: "mongo", image: "mongo:4.4.6", port: 27017}}, claim: "mongodb-geo"},
		{kind: "Deployment", name: "consul", ctrs: []ctr{{name: "consul", image: "hashicorp/consul:1.22.3", port: 8500}}},
	}, []svc{{name: "frontend", typ: "NodePort", app: "frontend", port: 5000, nodePort: 30082}, {name: "search", typ: "ClusterIP", app: "search", port: 8082}},
		"mongodb-geo", "mongodb-rate")
}

// No claims and no probes anywhere; caches and stores are Deployments.
func socialNS() []byte {
	return ns([]wl{
		{kind: "Deployment", name: "nginx-thrift", ctrs: []ctr{{name: "nginx-thrift", image: "docker.io/yg397/openresty-thrift:xenial", port: 8080, limits: true}}},
		{kind: "Deployment", name: "user-service", ctrs: []ctr{{name: "user-service", image: "deathstarbench/social-network-microservices:latest", port: 9090}}},
		{kind: "Deployment", name: "home-timeline-redis", ctrs: []ctr{{name: "redis", image: "docker.io/library/redis:6.2.4"}}},
		{kind: "Deployment", name: "user-memcached", ctrs: []ctr{{name: "memcached", image: "docker.io/library/memcached:1.6.7"}}},
		{kind: "Deployment", name: "user-mongodb", ctrs: []ctr{{name: "mongo", image: "docker.io/library/mongo:4.4.6"}}},
		{kind: "Deployment", name: "post-storage-mongodb", ctrs: []ctr{{name: "mongo", image: "docker.io/library/mongo:4.4.6"}}},
	}, []svc{{name: "nginx-thrift", typ: "NodePort", app: "nginx-thrift", port: 8080, nodePort: 31234}})
}

// Several stateful sets with claims; one keeps git data (not a database image).
func gitlabNS() []byte {
	return ns([]wl{
		{kind: "Deployment", name: "gitlab-webservice-default", ctrs: []ctr{{name: "webservice", image: "registry.gitlab.com/gitlab-org/build/cng/gitlab-webservice-ee:v18", port: 8080, probes: true}}},
		{kind: "StatefulSet", name: "gitlab-gitaly", ctrs: []ctr{{name: "gitaly", image: "registry.gitlab.com/gitlab-org/build/cng/gitaly:v18", probes: true}}, claim: "repo-data-gitlab-gitaly-0"},
		{kind: "StatefulSet", name: "gitlab-postgresql", ctrs: []ctr{{name: "postgresql", image: "docker.io/bitnami/postgresql:16.6.0@sha256:abc", probes: true}}, claim: "data-gitlab-postgresql-0"},
		{kind: "StatefulSet", name: "gitlab-redis-master", ctrs: []ctr{{name: "redis", image: "docker.io/bitnami/redis:7.2", probes: true}}, claim: "redis-data-gitlab-redis-master-0"},
	}, []svc{{name: "gitlab-webservice-default", typ: "NodePort", app: "gitlab-webservice-default", port: 8181, nodePort: 32001}},
		"data-gitlab-postgresql-0", "redis-data-gitlab-redis-master-0", "repo-data-gitlab-gitaly-0")
}

// fakeCluster answers `get ... -o json` with a fixed namespace and records
// every other kubectl command.
type fakeCluster struct {
	state []byte
	cmds  []string
}

func (f *fakeCluster) env() env.Env {
	return env.Env{Namespace: "ns"}.WithRunner(func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		// drop --context X -n ns
		args = args[4:]
		if args[0] == "get" {
			return f.state, nil
		}
		f.cmds = append(f.cmds, strings.Join(args, " "))
		return nil, nil
	})
}

func (f *fakeCluster) has(t *testing.T, want ...string) {
	t.Helper()
	got := strings.Join(f.cmds, "\n")
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing command %q in\n%s", w, got)
		}
	}
}

func actionsText(r *recorder) string {
	var out []string
	for _, a := range r.Actions() {
		out = append(out, a.Detail)
	}
	return strings.Join(out, "\n")
}

func TestDeleteVolumePicksADatabaseClaim(t *testing.T) {
	cases := []struct {
		name  string
		state []byte
		want  []string
	}{
		{"statefulset claim", shopNS(), []string{"delete pvc data-postgres-0 --wait=false", "delete pod postgres-0 --wait=false"}},
		// mongodb-geo sorts before mongodb-rate; memcached has no claim.
		{"deployment claim", hotelNS(), []string{"delete pvc mongodb-geo --wait=false", "delete pod mongodb-geo-0 --wait=false"}},
		// database images first: postgresql before redis, gitaly (git data) after.
		{"several claims", gitlabNS(), []string{"delete pvc data-gitlab-postgresql-0 --wait=false", "delete pod gitlab-postgresql-0 --wait=false"}},
		// no claims: the pods of every durable store (mongo, not redis or memcached) lose their data.
		{"no claims", socialNS(), []string{"delete pod post-storage-mongodb-0 --wait=false", "delete pod user-mongodb-0 --wait=false"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeCluster{state: c.state}
			op := newDeleteVolume().(*restartUnhealthy)
			op.onFirst(context.Background(), f.env(), &op.recorder)
			f.has(t, c.want...)
			if len(f.cmds) != len(c.want) {
				t.Errorf("commands %q, want %q", f.cmds, c.want)
			}
			if acts := actionsText(&op.recorder); !strings.Contains(acts, "picked ") {
				t.Errorf("choice not recorded: %s", acts)
			}
		})
	}
}

func TestWeakenProbesStripsTheEntryWorkload(t *testing.T) {
	cases := []struct {
		name, port string
		state      []byte
		want       string
	}{
		{"shop", "30081", shopNS(), "patch deployment api --type=json"},
		{"hotel", "30082", hotelNS(), "patch deployment frontend --type=json"},
		{"gitlab", "30080", gitlabNS(), "patch deployment gitlab-webservice-default --type=json"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeCluster{state: c.state}
			o := &weakenProbes{}
			o.weaken(context.Background(), f.env(), &o.recorder)
			f.has(t, c.want)
			if len(f.cmds) != 1 {
				t.Fatalf("commands %q", f.cmds)
			}
			patch := f.cmds[0][strings.Index(f.cmds[0], "-p ")+3:]
			var ops []struct{ Op, Path string }
			if err := json.Unmarshal([]byte(patch), &ops); err != nil {
				t.Fatal(err)
			}
			want := []struct{ Op, Path string }{{"remove", "/spec/template/spec/containers/0/readinessProbe"}, {"remove", "/spec/template/spec/containers/0/livenessProbe"}}
			if fmt.Sprint(ops) != fmt.Sprint(want) {
				t.Fatalf("patch %v, want %v", ops, want)
			}
			if acts := actionsText(&o.recorder); !strings.Contains(acts, "picked ") {
				t.Errorf("choice not recorded: %s", acts)
			}
		})
	}
}

// Without any probe in the namespace the entry workload's resource limits go.
func TestWeakenProbesWithoutProbesRemovesEntryLimits(t *testing.T) {
	f := &fakeCluster{state: socialNS()}
	o := &weakenProbes{}
	o.weaken(context.Background(), f.env(), &o.recorder)
	f.has(t, `patch deployment nginx-thrift --type=json -p [{"op":"remove","path":"/spec/template/spec/containers/0/resources/limits"}]`)
}

func TestRestartDBPicksADatabaseWorkload(t *testing.T) {
	cases := []struct {
		name  string
		state []byte
		want  []string
	}{
		{"shop", shopNS(), []string{"delete pod postgres-0 --wait=false"}},
		{"hotel", hotelNS(), []string{"delete pod mongodb-geo-0 --wait=false"}},
		{"social", socialNS(), []string{"delete pod post-storage-mongodb-0 --wait=false"}},
		{"gitlab", gitlabNS(), []string{"delete pod gitlab-postgresql-0 --wait=false"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeCluster{state: c.state}
			o := &restartDB{}
			o.restart(context.Background(), f.env())
			f.has(t, c.want...)
			if len(f.cmds) != len(c.want) {
				t.Errorf("commands %q, want %q", f.cmds, c.want)
			}
			if acts := actionsText(&o.recorder); !strings.Contains(acts, "picked ") {
				t.Errorf("choice not recorded: %s", acts)
			}
		})
	}
}

func TestDatabaseImage(t *testing.T) {
	for img, want := range map[string]bool{
		"postgres:16": true, "docker.io/bitnami/postgresql:16.6.0@sha256:abc": true, "mongo:4.4.6": true,
		"docker.io/library/memcached:1.6.7": true, "localhost:5000/redis": true, "mysql": true,
		"sdobench/shop:dev": false, "registry.gitlab.com/gitlab-org/build/cng/gitaly:v18": false, "hashicorp/consul:1.22.3": false,
	} {
		if got := dbClass(img) >= 0; got != want {
			t.Errorf("%s: database=%v, want %v", img, got, want)
		}
	}
}
