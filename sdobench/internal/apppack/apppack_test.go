package apppack

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func TestDecodeYAMLSubset(t *testing.T) {
	src := `
# comment
rate: 20   # trailing
name: "a: b"
flag: true
list:
  - one
  - name: x
    request: {method: POST, path: "/p?a=1&b={{uuid}}", headers: {X-A: "1"}, body: '{"u":"{{pick a,b}}"}'}
    status: [200, 201]
  -
    deep:
      k: v
empty:
tail:
- a
- 'it''s # not a comment'
`
	var got map[string]any
	if err := Decode([]byte(src), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"rate": float64(20), "name": "a: b", "flag": true, "empty": nil,
		"list": []any{
			"one",
			map[string]any{"name": "x", "status": []any{float64(200), float64(201)},
				"request": map[string]any{"method": "POST", "path": "/p?a=1&b={{uuid}}", "headers": map[string]any{"X-A": "1"}, "body": `{"u":"{{pick a,b}}"}`}},
			map[string]any{"deep": map[string]any{"k": "v"}},
		},
		"tail": []any{"a", "it's # not a comment"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}

func TestDecodeJSONAndErrors(t *testing.T) {
	var m manifest
	if err := Decode([]byte(`{"name":"x","entry":{"service":"s","port":1}}`), &m); err != nil || m.Name != "x" {
		t.Fatalf("json: %v %+v", err, m)
	}
	for _, bad := range []string{"name: x\n  y: z\n", "name x\n", "a: [1, 2\n", "a: 'x\n", "a: 1\na: 2\n", "bogus: 1\n"} {
		if err := Decode([]byte(bad), &m); err == nil {
			t.Errorf("expected an error for %q", bad)
		}
	}
}

func writePack(t *testing.T, app string) string {
	t.Helper()
	dir := t.TempDir()
	for name, mode := range map[string]os.FileMode{"up.sh": 0o755, "down.sh": 0o755, "journeys.yaml": 0o644} {
		body := "#!/bin/sh\necho \"$0 ns=$NAMESPACE\"\n"
		if name == "down.sh" {
			body += "exit 3\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(app), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const goodApp = "name: demo\nup: ./up.sh\ndown: ./down.sh\nentry:\n  service: web\n  port: 80\n"

func TestLoadAndScripts(t *testing.T) {
	p, err := Load(writePack(t, goodApp))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "demo" || p.Entry.Service != "web" || filepath.Base(p.JourneysPath) != "journeys.yaml" {
		t.Fatalf("%+v", p)
	}
	var out bytes.Buffer
	e := env.Env{Namespace: "ns9"}
	if err := p.Deploy(context.Background(), e, &out); err != nil || !strings.Contains(out.String(), "ns=ns9") {
		t.Fatalf("up: %v %q", err, out.String())
	}
	out.Reset()
	err = p.Remove(context.Background(), e, &out)
	if err == nil || !strings.Contains(err.Error(), "down.sh") || !strings.Contains(out.String(), "ns=ns9") {
		t.Fatalf("down: %v %q", err, out.String())
	}
}

func TestReseedRunsTheOptionalSeedScript(t *testing.T) {
	dir := writePack(t, goodApp+"seed: ./seed.sh\n")
	if err := os.WriteFile(filepath.Join(dir, "seed.sh"), []byte("#!/bin/sh\necho \"seeded ns=$NAMESPACE\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := p.Reseed(context.Background(), env.Env{Namespace: "ns4"}, &out); err != nil || !strings.Contains(out.String(), "seeded ns=ns4") {
		t.Fatalf("reseed: %v %q", err, out.String())
	}
	none, err := Load(writePack(t, goodApp))
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := none.Reseed(context.Background(), env.Env{Namespace: "ns4"}, &out); err != nil || out.Len() != 0 {
		t.Fatalf("a pack without a seed script does nothing: %v %q", err, out.String())
	}
	if _, err := Load(writePack(t, goodApp+"seed: ./missing.sh\n")); err == nil {
		t.Error("a missing seed script is an error")
	}
}

func TestLoadRejects(t *testing.T) {
	cases := map[string]string{
		"no name":       "up: ./up.sh\ndown: ./down.sh\nentry: {service: web, port: 80}\n",
		"no entry port": "name: d\nup: ./up.sh\ndown: ./down.sh\nentry: {service: web}\n",
		"missing up":    "name: d\nup: ./nope.sh\ndown: ./down.sh\nentry: {service: web, port: 80}\n",
		"no down":       "name: d\nup: ./up.sh\nentry: {service: web, port: 80}\n",
		"typo":          "name: d\nupp: x\nup: ./up.sh\ndown: ./down.sh\nentry: {service: web, port: 80}\n",
	}
	for name, app := range cases {
		if _, err := Load(writePack(t, app)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if _, err := Load(t.TempDir()); err == nil {
		t.Error("empty dir: expected error")
	}
}

func fakeRunner(svc, ip string) env.Runner {
	return func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		if name == "kubectl" {
			return []byte(svc), nil
		}
		return []byte(ip), nil
	}
}

func TestBaseURL(t *testing.T) {
	p := &Pack{Entry: Entry{Service: "web", Port: 80}}
	svc := `{"spec":{"type":"NodePort","ports":[{"port":9,"nodePort":31000},{"port":80,"nodePort":30123}]}}`
	e := env.Env{Namespace: "n"}.WithRunner(fakeRunner(svc, "fe80::1 172.18.0.2 "))
	got, err := p.BaseURL(context.Background(), e)
	if err != nil || got != "http://172.18.0.2:30123" {
		t.Fatalf("%q %v", got, err)
	}
	e = env.Env{Namespace: "n"}.WithRunner(fakeRunner(`{"spec":{"type":"ClusterIP","ports":[{"port":80}]}}`, "172.18.0.2"))
	if _, err := p.BaseURL(context.Background(), e); err == nil {
		t.Fatal("ClusterIP must be an error")
	}
	e = env.Env{Namespace: "n"}.WithRunner(fakeRunner(`{"spec":{"type":"NodePort","ports":[{"port":81,"nodePort":30000}]}}`, "172.18.0.2"))
	if _, err := p.BaseURL(context.Background(), e); err == nil {
		t.Fatal("missing port must be an error")
	}
}

// A lane with an entry host (provider vcluster) reaches the NodePort there and never asks docker for a node.
func TestBaseURLUsesTheEntryHost(t *testing.T) {
	p := &Pack{Entry: Entry{Service: "web", Port: 80}}
	svc := `{"spec":{"type":"NodePort","ports":[{"port":80,"nodePort":30123}]}}`
	e := env.Env{Namespace: "n", EntryHost: "192.0.2.10"}.WithRunner(func(_ context.Context, _ []byte, name string, _ ...string) ([]byte, error) {
		if name != "kubectl" {
			t.Fatalf("ran %s; only kubectl may run with an entry host", name)
		}
		return []byte(svc), nil
	})
	got, err := p.BaseURL(context.Background(), e)
	if err != nil || got != "http://192.0.2.10:30123" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestLoadRejectsBadName(t *testing.T) {
	for _, n := range []string{"My_App", "1app", "a-", "has space"} {
		app := strings.Replace(goodApp, "name: demo", "name: \""+n+"\"", 1)
		if _, err := Load(writePack(t, app)); err == nil {
			t.Errorf("name %q accepted", n)
		}
	}
}

func TestLoadSpeedFields(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"up.sh", "down.sh"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "journeys.yaml"), []byte("rate: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base := "name: x\nup: ./up.sh\ndown: ./down.sh\nentry: {service: s, port: 80}\n"
	write(base + `defaults:
  min-window: 30s
  lane-pods: 14
  reuse: true
volatile:
  - configmap/x-upgrade-check
  - job/*-migrations-*
stores:
  - {driver: postgres, pod: db-0, database: app, user: app}
  - {name: cache, driver: redis, pod: redis-0, password_env: REDIS_PASSWORD, restart: [deploy/web], checksum_keys: ['c:*:set'], ignore_keys: ['c:probe-*:set']}
`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Defaults["min-window"] != "30s" || p.Defaults["lane-pods"] != "14" || p.Defaults["reuse"] != "true" {
		t.Errorf("defaults: %v", p.Defaults)
	}
	if !p.IsVolatile("ConfigMap", "x-upgrade-check") || !p.IsVolatile("job", "app-migrations-1a2b") || p.IsVolatile("configmap", "other") {
		t.Error("volatile globs do not match as declared")
	}
	if len(p.Stores) != 2 || p.Stores[0].Name != "db-0" || p.Stores[0].Dir != "/tmp" || p.Stores[1].Restart[0] != "deploy/web" {
		t.Errorf("stores: %+v", p.Stores)
	}
	if got := p.Stores[1].IgnoreKeys; len(got) != 1 || got[0] != "c:probe-*:set" {
		t.Errorf("ignore_keys: %v", got)
	}
	for _, bad := range []string{
		"stores:\n  - {driver: oracle, pod: p}\n",
		"stores:\n  - {driver: postgres, pod: p, database: d, ignore_keys: ['a']}\n",
		"stores:\n  - {driver: redis, pod: p, ignore_keys: ['a']}\n",
		"stores:\n  - {driver: postgres, pod: p}\n",
		"stores:\n  - {driver: redis}\n",
		"volatile:\n  - noslash\n",
		"defaults:\n  x: [1]\n",
	} {
		write(base + bad)
		if _, err := Load(dir); err == nil {
			t.Errorf("expected an error for %q", bad)
		}
	}
}
