package gitlab_test

// A release variant (releases/<version>/, README.md "Other releases") is the same pack with another pinned upstream
// chart and, for chart 9.x, a values overlay. The default pack (pins.json, values-sdobench.yaml alone) is unchanged.

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
)

type pinsFile struct {
	Chart struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		URL     string `json:"url"`
		SHA256  string `json:"sha256"`
	} `json:"gitlab_chart"`
}

func readPins(t *testing.T, path string) pinsFile {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	var p pinsFile
	must(t, json.Unmarshal(b, &p))
	return p
}

func TestReleaseVariantsArePacksOfTheirPinnedChart(t *testing.T) {
	var dirs []string
	ents, err := os.ReadDir("releases")
	must(t, err)
	for _, e := range ents {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join("releases", e.Name()))
		}
	}
	if len(dirs) == 0 {
		t.Fatal("no release variants under releases/")
	}
	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, d := range dirs {
		version := filepath.Base(d)
		p, err := apppack.Load(d)
		if err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		if p.Name != "gitlab" {
			t.Errorf("%s: pack name %q, want gitlab (the fault entries are the pack's)", d, p.Name)
		}
		if _, err := os.Stat(filepath.Join(d, "faults")); err != nil {
			t.Errorf("%s: no faults directory: %v", d, err)
		}
		pins := readPins(t, filepath.Join(d, "pins.json"))
		if pins.Chart.Name != "gitlab" || pins.Chart.Version != version ||
			!strings.HasSuffix(pins.Chart.URL, "/gitlab-"+version+".tgz") || !sha.MatchString(pins.Chart.SHA256) {
			t.Errorf("%s: pins %+v do not pin chart %s", d, pins.Chart, version)
		}
		_, hasOverlay := os.Stat(filepath.Join(d, "values.yaml"))
		if strings.HasPrefix(version, "9.") && hasOverlay != nil {
			t.Errorf("%s: chart 9.x needs the values overlay that turns off its bundled PostgreSQL and Redis", d)
		}
	}
}

// stubHelmUpgrade records what `helm upgrade` would install (the subchart's version and the values files), then fails.
const stubHelmUpgrade = `#!/usr/bin/env bash
case "$*" in
  *" upgrade "*)
    prev=""
    for a in "$@"; do
      case "$a" in */chart-build/chart) sed -n 's/^version: //p' "$a/charts/gitlab/Chart.yaml" > "$STUB_DIR/version" ;; esac
      [ "$prev" = -f ] && echo "$a" >> "$STUB_DIR/values"
      prev=$a
    done
    exit 1 ;;
esac
exit 1
`

func chartArchive(t *testing.T, path, version string) string {
	t.Helper()
	f, err := os.Create(path)
	must(t, err)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	body := "name: gitlab\nversion: " + version + "\n"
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

func TestReleaseVariantUpInstallsItsChartWithItsOverlay(t *testing.T) {
	for _, tool := range []string{"bash", "python3", "sha256sum", "cp", "tar", "sed"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	cases := []struct {
		dir     string // the pack directory sdobench runs up.sh in
		overlay bool   // values.yaml of the variant after values-sdobench.yaml
	}{{".", false}, {"releases/9.11.4", true}, {"releases/10.1.1", false}}
	for i, c := range cases {
		t.Run(c.dir, func(t *testing.T) {
			root := t.TempDir()
			app := filepath.Join(root, "app")
			must(t, exec.Command("cp", "-a", ".", app).Run()) // keeps the variants' symlinks
			cache := filepath.Join(root, "cache")
			must(t, os.MkdirAll(filepath.Join(cache, "gitlab"), 0o755))
			version := fmt.Sprintf("0.0.%d", i+1)
			sha := chartArchive(t, filepath.Join(cache, "gitlab", "gitlab-"+version+".tgz"), version)
			pins := fmt.Sprintf(`{"gitlab_chart":{"name":"gitlab","version":%q,"url":"http://invalid.test/x.tgz","sha256":%q}}`, version, sha)
			pack := filepath.Join(app, c.dir)
			must(t, os.WriteFile(filepath.Join(pack, "pins.json"), []byte(pins), 0o644))
			stubs := filepath.Join(root, "stubs")
			must(t, os.MkdirAll(stubs, 0o755))
			must(t, os.WriteFile(filepath.Join(stubs, "helm"), []byte(stubHelmUpgrade), 0o755))
			must(t, os.WriteFile(filepath.Join(stubs, "kubectl"), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755))
			stubDir := filepath.Join(root, "stub")
			must(t, os.MkdirAll(stubDir, 0o755))
			cmd := exec.Command("./up.sh")
			cmd.Dir = pack // as sdobench runs a pack's script
			cmd.Env = append(os.Environ(), "PATH="+stubs+":"+os.Getenv("PATH"), "STUB_DIR="+stubDir, "SDOBENCH_CACHE="+cache,
				"HOME="+root, "NAMESPACE=fg1", "KUBE_CONTEXT=kind-x", "KIND_CLUSTER=x", "SDOBENCH_SNAPSHOT=off", "WORK_DIR=",
				"GITLAB_PINS=", "GITLAB_VALUES=")
			out, _ := cmd.CombinedOutput() // fails at the stub helm, by design
			got, err := os.ReadFile(filepath.Join(stubDir, "version"))
			if err != nil {
				t.Fatalf("helm upgrade never ran: %v\n%s", err, out)
			}
			if v := strings.TrimSpace(string(got)); v != version {
				t.Errorf("installed chart %s, want the pack directory's pin %s", v, version)
			}
			vb, err := os.ReadFile(filepath.Join(stubDir, "values"))
			must(t, err)
			values := strings.Fields(string(vb))
			want := []string{"values-sdobench.yaml"}
			if c.overlay {
				want = append(want, filepath.Join(pack, "values.yaml"))
			}
			if !slices.Equal(values, want) {
				t.Errorf("values files %v, want %v", values, want)
			}
		})
	}
}
