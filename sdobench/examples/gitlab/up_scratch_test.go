package gitlab_test

// up.sh's per-run scratch (the umbrella chart it assembles) must never be shared between lanes: every lane
// of a host uses the same namespace and the same $SDOBENCH_CACHE, so a path derived from the namespace alone
// lets one lane wipe another's chart ("Chart.yaml file is missing").

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const stubHelm = `#!/usr/bin/env bash
# stub helm: at "upgrade", record the chart dir, wait until the other lane is there too, then fail
case "$*" in
  *" upgrade "*)
    for a in "$@"; do case "$a" in */chart-build/chart) echo "$a" > "$STUB_DIR/chart-$$" ;; esac; done
    for i in $(seq 100); do [ "$(ls "$STUB_DIR" | grep -c '^chart-')" -ge 2 ] && break; sleep 0.1; done
    exit 1 ;;
esac
exit 1
`

func syntheticChart(t *testing.T, path string) string {
	f, err := os.Create(path)
	must(t, err)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	body := "name: gitlab\nversion: 0.0.1\n"
	must(t, tw.WriteHeader(&tar.Header{Name: "gitlab/Chart.yaml", Mode: 0o644, Size: int64(len(body))}))
	_, err = tw.Write([]byte(body))
	must(t, err)
	must(t, tw.Close())
	must(t, gz.Close())
	must(t, f.Close())
	b, err := os.ReadFile(path)
	must(t, err)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestUpScratchIsPerLane(t *testing.T) {
	for _, tool := range []string{"bash", "python3", "sha256sum", "cp", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	root := t.TempDir()
	app := filepath.Join(root, "app")
	must(t, exec.Command("cp", "-r", ".", app).Run())
	cache := filepath.Join(root, "cache")
	must(t, os.MkdirAll(filepath.Join(cache, "gitlab"), 0o755))
	sha := syntheticChart(t, filepath.Join(cache, "gitlab", "gitlab-0.0.1.tgz"))
	pins := fmt.Sprintf(`{"gitlab_chart":{"name":"gitlab","version":"0.0.1","url":"http://invalid.test/x.tgz","sha256":%q}}`, sha)
	must(t, os.WriteFile(filepath.Join(app, "pins.json"), []byte(pins), 0o644))
	stubs := filepath.Join(root, "stubs")
	must(t, os.MkdirAll(stubs, 0o755))
	must(t, os.WriteFile(filepath.Join(stubs, "helm"), []byte(stubHelm), 0o755))
	must(t, os.WriteFile(filepath.Join(stubs, "kubectl"), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755))
	stubDir := filepath.Join(root, "stub")
	must(t, os.MkdirAll(stubDir, 0o755))

	var wg sync.WaitGroup
	for _, ctx := range []string{"kind-lane-a", "kind-lane-b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command("./up.sh")
			cmd.Dir = app
			// no WORK_DIR: the fallback path is what two lanes would share
			cmd.Env = append(os.Environ(), "PATH="+stubs+":"+os.Getenv("PATH"), "STUB_DIR="+stubDir, "SDOBENCH_CACHE="+cache, "HOME="+root, // up.sh prepends $HOME/.local/bin: keep real tools out

				"NAMESPACE=fg1", "KUBE_CONTEXT="+ctx, "KIND_CLUSTER="+strings.TrimPrefix(ctx, "kind-"), "SDOBENCH_SNAPSHOT=off", "WORK_DIR=")
			cmd.CombinedOutput() // fails at the stub helm, by design
		}()
	}
	wg.Wait()
	ents, err := filepath.Glob(filepath.Join(stubDir, "chart-*"))
	must(t, err)
	if len(ents) != 2 {
		t.Fatalf("want two lanes to reach helm, got %d", len(ents))
	}
	seen := map[string]bool{}
	for _, e := range ents {
		b, err := os.ReadFile(e)
		must(t, err)
		p := strings.TrimSpace(string(b))
		if seen[p] {
			t.Fatalf("two lanes assembled their chart at the same path %s", p)
		}
		seen[p] = true
	}
}
