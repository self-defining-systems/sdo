package gitlab_test

// Tests of snapshot.sh (README.md, "Snapshot") against a stub kubectl and curl: what a save keeps, that a
// restore recreates the generated Secrets as the chart's Job made them, and that an incomplete, corrupt or
// old snapshot is refused. Secret values must never reach the script's output.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// secretValue is the stub's only Secret value (base64 of "synthetic-test-value"); it must never be printed.
const secretValue = "c3ludGhldGljLXRlc3QtdmFsdWU="

const stubKubectl = `#!/usr/bin/env bash
# stub kubectl: logs each call, answers the few reads snapshot.sh makes
echo "kubectl $*" >> "$STUB_LOG"
args="$*"
case "$args" in
  *"get secrets -o json --show-managed-fields"*) cat "$STUB_DIR/secrets.json" ;;
  *"get pvc"*) cat "$STUB_DIR/pvcs.json" ;;
  *"gitlab-objectstore-0 -- wget"*) if [ -f "$STUB_DIR/bucket-full" ]; then echo '{"EmptyFolder":false}'; else echo '{"EmptyFolder":true}'; fi ;;
  *"-- tar -cf - -C /home/git/repositories ."*) printf 'repositories' ;;
  *pg_basebackup*) printf 'basebackup' ;;
  *"stat -c"*) echo "999:0" ;;
  *"exec -i "*"cat > /tmp/in.tar"*)
    if [ -f "$STUB_DIR/garble" ]; then cat >/dev/null; echo "0000  /tmp/in.tar"; else sha256sum | sed 's|-$|/tmp/in.tar|'; fi ;;
  *" create "*"-f "*)
    f=${args##*-f }; f=${f%% *}
    { echo "--- create $args"; cat "$f"; echo; } >> "$STUB_DIR/created" ;;
  *" get ns "*) exit 0 ;;
  *) [ -t 0 ] || cat >/dev/null ;;
esac
`

const stubCurl = `#!/usr/bin/env bash
echo '{"queues":{},"processes":[{"busy":0}],"jobs":{"enqueued":0}}'
`

const secretsFixture = `{"items":[
 {"type":"Opaque","data":{"secret":"` + secretValue + `"},"metadata":{"name":"gitlab-rails-secret",
  "labels":{"app":"shared-secrets"},"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{}"},
  "managedFields":[{"manager":"kubectl-client-side-apply","operation":"Update"},{"manager":"kubectl-label","operation":"Update"}]}},
 {"type":"Opaque","data":{"token":"` + secretValue + `"},"metadata":{"name":"gitlab-gitaly-secret","labels":{"app":"shared-secrets"},
  "managedFields":[{"manager":"kubectl-create","operation":"Update","fieldsV1":{"f:data":{}}},
   {"manager":"kubectl-label","operation":"Update","fieldsV1":{"f:metadata":{"f:labels":{"f:app":{}}}}}]}},
 {"type":"Opaque","data":{"password":"` + secretValue + `"},"metadata":{"name":"gitlab-postgres-password",
  "annotations":{"meta.helm.sh/release-name":"gitlab"}}},
 {"type":"helm.sh/release.v1","data":{"release":"` + secretValue + `"},"metadata":{"name":"sh.helm.release.v1.gitlab.v1"}}
]}`

const pvcsFixture = `{"items":[{"metadata":{"name":"data-gitlab-postgresql-0","labels":{"app.kubernetes.io/name":"gitlab-postgresql"},
  "annotations":{"volume.kubernetes.io/selected-node":"other-cluster-worker"}},
  "spec":{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"4Gi"}},"storageClassName":"standard",
  "volumeMode":"Filesystem","volumeName":"pvc-123"}}]}`

type stub struct {
	t        *testing.T
	dir, log string
	env      []string
}

func newStub(t *testing.T) *stub {
	for _, tool := range []string{"bash", "python3", "flock", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	must(t, os.MkdirAll(bin, 0o755))
	must(t, os.WriteFile(filepath.Join(bin, "kubectl"), []byte(stubKubectl), 0o755))
	must(t, os.WriteFile(filepath.Join(bin, "curl"), []byte(stubCurl), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "secrets.json"), []byte(secretsFixture), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "pvcs.json"), []byte(pvcsFixture), 0o644))
	s := &stub{t: t, dir: dir, log: filepath.Join(dir, "calls.log")}
	s.env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "STUB_DIR="+dir, "STUB_LOG="+s.log,
		"NAMESPACE=snaptest", "KUBE_CONTEXT=kind-stub", "BASE=http://stub", "TOKEN=stub-token", "SNAPSHOT_IDLE_TIMEOUT=600", "SNAPSHOT_IDLE_INTERVAL=0")
	return s
}

func (s *stub) run(args ...string) (string, error) {
	cmd := exec.Command("./snapshot.sh", args...)
	cmd.Env = s.env
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), secretValue) || strings.Contains(string(out), "synthetic-test-value") {
		s.t.Fatalf("snapshot.sh %v printed a Secret value:\n%s", args, out)
	}
	return string(out), err
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func save(t *testing.T, s *stub) string {
	t.Helper()
	snap := filepath.Join(s.dir, "cache", "snapshots", "key1")
	if out, err := s.run("save", snap); err != nil {
		t.Fatalf("save: %v\n%s", err, out)
	}
	return snap
}

func TestSaveKeepsGeneratedSecretsAndBareClaims(t *testing.T) {
	s := newStub(t)
	snap := save(t, s)
	if out, err := s.run("usable", snap); err != nil {
		t.Fatalf("a fresh save is not usable: %v\n%s", err, out)
	}
	st, err := os.Stat(filepath.Join(snap, "secrets.json"))
	must(t, err)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("secrets.json mode %v, want 0600", st.Mode().Perm())
	}
	var secrets []struct {
		Manager string `json:"manager"`
		Object  struct {
			Metadata struct {
				Name        string            `json:"name"`
				Labels      map[string]string `json:"labels"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		} `json:"object"`
	}
	b, err := os.ReadFile(filepath.Join(snap, "secrets.json"))
	must(t, err)
	must(t, json.Unmarshal(b, &secrets))
	got := map[string]string{}
	for _, x := range secrets {
		got[x.Object.Metadata.Name] = x.Manager
	}
	want := map[string]string{"gitlab-rails-secret": "kubectl-client-side-apply", "gitlab-gitaly-secret": "kubectl-create"}
	if len(got) != len(want) || got["gitlab-rails-secret"] != want["gitlab-rails-secret"] || got["gitlab-gitaly-secret"] != want["gitlab-gitaly-secret"] {
		t.Errorf("saved Secrets and managers %v, want only the Job's %v", got, want)
	}
	for _, x := range secrets {
		if x.Object.Metadata.Name == "gitlab-gitaly-secret" && len(x.Object.Metadata.Labels) != 0 {
			t.Errorf("gitaly secret keeps the labels the Job set later (%v): its relabel would leave no trace", x.Object.Metadata.Labels)
		}
		if x.Object.Metadata.Name == "gitlab-rails-secret" && x.Object.Metadata.Annotations["kubectl.kubernetes.io/last-applied-configuration"] == "" {
			t.Error("the rails secret lost its annotations")
		}
	}
	b, err = os.ReadFile(filepath.Join(snap, "pvcs.json"))
	must(t, err)
	for _, bad := range []string{"selected-node", "volumeName", "pvc-123"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("pvcs.json keeps %q: a restore would bind or place the claim like the old cluster", bad)
		}
	}
	calls, err := os.ReadFile(s.log)
	must(t, err)
	if g, p := strings.Index(string(calls), "/home/git/repositories"), strings.Index(string(calls), "pg_basebackup"); g < 0 || p < 0 || g > p {
		t.Error("the repositories must be copied before the database")
	}
}

func TestSaveRefusesAnObjectStoreWithObjects(t *testing.T) {
	s := newStub(t)
	must(t, os.WriteFile(filepath.Join(s.dir, "bucket-full"), nil, 0o644))
	snap := filepath.Join(s.dir, "cache", "snapshots", "key1")
	if out, err := s.run("save", snap); err == nil {
		t.Fatalf("save copied a lane whose object store holds objects:\n%s", out)
	}
	if _, err := os.Stat(snap); !os.IsNotExist(err) {
		t.Errorf("a refused save left %s", snap)
	}
}

func TestUsableRefusesIncompleteCorruptOrOld(t *testing.T) {
	for name, spoil := range map[string]func(string){
		"corrupt":  func(d string) { must(t, os.WriteFile(filepath.Join(d, "postgresql.tar"), []byte("other"), 0o644)) },
		"missing":  func(d string) { must(t, os.Remove(filepath.Join(d, "gitaly.tar"))) },
		"manifest": func(d string) { must(t, os.Remove(filepath.Join(d, "manifest.json"))) },
		"old": func(d string) {
			old := time.Now().Add(-25 * time.Hour)
			must(t, os.Chtimes(filepath.Join(d, "manifest.json"), old, old))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStub(t)
			snap := save(t, s)
			spoil(snap)
			if out, err := s.run("usable", snap); err == nil {
				t.Fatalf("a %s snapshot is usable:\n%s", name, out)
			}
			if out, err := s.run("restore", snap); err == nil {
				t.Fatalf("a %s snapshot was restored:\n%s", name, out)
			}
		})
	}
}

func TestRestoreRecreatesSecretsWithTheirManagers(t *testing.T) {
	s := newStub(t)
	snap := save(t, s)
	if out, err := s.run("restore", snap); err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(s.dir, "created"))
	must(t, err)
	created := string(b)
	for _, want := range []string{"--field-manager=kubectl-client-side-apply", "--field-manager=kubectl-create", `"gitlab-rails-secret"`, `"gitlab-gitaly-secret"`, `"data-gitlab-postgresql-0"`} {
		if !strings.Contains(created, want) {
			t.Errorf("restore did not create %s", want)
		}
	}
	if strings.Contains(created, "gitlab-postgres-password") || strings.Contains(created, "sh.helm.release") {
		t.Error("restore created a Secret Helm owns")
	}
	calls, err := os.ReadFile(s.log)
	must(t, err)
	if !strings.Contains(string(calls), "pg_ctl") || !strings.Contains(string(calls), "delete pod snapshot-restore-pg snapshot-restore-gitaly") {
		t.Error("restore must stop the copied database cleanly and remove its pods")
	}
}

func TestRestoreFailsWhenAnArchiveArrivesChanged(t *testing.T) {
	s := newStub(t)
	snap := save(t, s)
	must(t, os.WriteFile(filepath.Join(s.dir, "garble"), nil, 0o644))
	out, err := s.run("restore", snap)
	if err == nil || !strings.Contains(out, "different sha256") {
		t.Fatalf("restore accepted an archive that arrived changed (err %v):\n%s", err, out)
	}
}

func TestDropRemovesTheSnapshot(t *testing.T) {
	s := newStub(t)
	snap := save(t, s)
	if out, err := s.run("drop", snap); err != nil {
		t.Fatalf("drop: %v\n%s", err, out)
	}
	if _, err := os.Stat(snap); !os.IsNotExist(err) {
		t.Errorf("%s still exists", snap)
	}
}
