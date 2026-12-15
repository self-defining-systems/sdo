package run

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Every driver's scripts are valid shell, name the golden file in the store's
// directory and pass names as arguments, not inside the script text.
func TestStoreScripts(t *testing.T) {
	for _, d := range apppack.Drivers {
		if !(apppack.Store{Driver: d}).Copyable() {
			continue // fingerprinted only
		}
		st := apppack.Store{Name: "db 1", Driver: d, Pod: "p-0", Database: "mydbname", User: "u", Dir: "/data/"}
		for what, f := range map[string]func(apppack.Store) (storeScript, error){"snapshot": snapshotScript, "restore": restoreScript} {
			s, err := f(st)
			if err != nil {
				t.Fatalf("%s %s: %v", d, what, err)
			}
			script := s.script
			if d == "redis" {
				script = redisCLI + script
			}
			if out, err := exec.Command("sh", "-n", "-c", script).CombinedOutput(); err != nil {
				t.Errorf("%s %s: not valid shell: %v %s", d, what, err, out)
			}
			if !strings.Contains(strings.Join(s.args, " "), "/data/sdobench-golden-db_1") {
				t.Errorf("%s %s: args %v lack the golden file", d, what, s.args)
			}
			if strings.Contains(script, "mydbname") {
				t.Errorf("%s %s: the database name is in the script text", d, what)
			}
		}
	}
	if _, err := snapshotScript(apppack.Store{Driver: "oracle"}); err == nil {
		t.Fatal("unknown driver")
	}
}

// The redis scripts run against a stand-in redis-cli: snapshot copies the
// dump file, restore puts it back, removes the append-only log and stops
// the server without saving. The password is read from the named variable.
func TestRedisScriptsWithStandIn(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	data := filepath.Join(dir, "data")
	for _, d := range []string{bin, data, filepath.Join(data, "appendonlydir")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cli := `#!/bin/sh
echo "$REDISCLI_AUTH $*" >> ` + dir + `/calls
case "$*" in
"CONFIG GET dir") printf 'dir\n` + data + `\n';;
"CONFIG GET dbfilename") printf 'dbfilename\ndump.rdb\n';;
"CONFIG GET appenddirname") printf 'appenddirname\nappendonlydir\n';;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "redis-cli"), []byte(cli), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "dump.rdb"), []byte("golden"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := apppack.Store{Name: "r", Driver: "redis", Pod: "r-0", Dir: data, PasswordEnv: "RPW"}
	run := func(s storeScript) {
		t.Helper()
		cmd := exec.Command("sh", append([]string{"-c", redisCLI + s.script, "sh"}, s.args...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "RPW=secret")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	s, _ := snapshotScript(st)
	run(s)
	if err := os.WriteFile(filepath.Join(data, "dump.rdb"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, _ := restoreScript(st)
	run(r)
	if b, _ := os.ReadFile(filepath.Join(data, "dump.rdb")); string(b) != "golden" {
		t.Fatalf("dump.rdb = %q after the restore", b)
	}
	if _, err := os.Stat(filepath.Join(data, "appendonlydir")); !os.IsNotExist(err) {
		t.Fatal("the append-only log must go, or it is loaded instead of the golden RDB")
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	for _, want := range []string{"secret SAVE", "secret CONFIG SET appendonly no", "secret CONFIG SET appendonly no"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("calls lack %q:\n%s", want, calls)
		}
	}
}

// restoreStores runs each store's restore in its pod and restarts the
// workloads the pack names, waiting for each.
func TestRestoreStoresRestartsDependents(t *testing.T) {
	var calls []string
	e := env.Env{Namespace: "ns", KindCluster: "c"}.WithRunner(func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return nil, nil
	})
	stores := []apppack.Store{{Name: "db", Driver: "postgres", Pod: "db-0", Container: "pg", Database: "app", Dir: "/tmp", Restart: []string{"deploy/web"}}}
	if err := restoreStores(context.Background(), e, stores); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(calls, "\n")
	for _, want := range []string{"exec db-0 -c pg -- sh -c", "rollout restart deploy/web", "rollout status deploy/web"} {
		if !strings.Contains(all, want) {
			t.Errorf("calls lack %q:\n%s", want, all)
		}
	}
}
