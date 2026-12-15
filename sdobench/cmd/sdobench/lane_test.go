package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/lanelock"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// `sdobench version` names the measure version, so a tool can refuse to mix
// runs measured differently.
func TestVersionPrintsTheMeasureVersion(t *testing.T) {
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	code := runVersion(nil)
	w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	var v struct {
		Revision       string `json:"revision"`
		MeasureVersion int    `json:"measure_version"`
	}
	if code != 0 || json.Unmarshal(buf.Bytes(), &v) != nil || v.MeasureVersion != run.MeasureVersion || v.Revision == "" {
		t.Fatalf("code %d output %q", code, buf.String())
	}
}

// recover refuses a lane another process holds.
func TestRecoverRefusesABusyLane(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	e := env.Env{KindCluster: "c9", Namespace: "ns9", RepoRoot: repoRoot()}.WithDefaults()
	release, err := lanelock.Take(e, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if code := runRecover([]string{"--namespace", "ns9", "--cluster", "c9"}); code != 2 {
		t.Fatalf("exit %d", code)
	}
}

// recover on a pack that cannot load (no app.yaml, or a line that does not parse) exits with the code of a
// permanent error, not the busy-lane code the bench step waits on: a step that retried it would loop to its bound.
func TestRecoverOfAnUnloadablePackExitsPermanent(t *testing.T) {
	t.Chdir(t.TempDir())
	empty := t.TempDir()
	mangled := t.TempDir()
	if err := os.WriteFile(filepath.Join(mangled, "app.yaml"), []byte("name: x\nchurn: {exclude: [a], &, b}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, pack := range map[string]string{"no app.yaml": empty, "mangled": mangled, "missing dir": filepath.Join(empty, "nope")} {
		if code := runRecover([]string{"--namespace", "ns9", "--cluster", "c9", "--pack", pack}); code != lanelock.ExitInvalid {
			t.Errorf("%s: exit %d, want %d", name, code, lanelock.ExitInvalid)
		}
	}
	if code := runRecover([]string{"--cluster", "c9"}); code != lanelock.ExitInvalid {
		t.Errorf("no namespace: exit %d, want %d", code, lanelock.ExitInvalid)
	}
}

// `sdobench pack load` loads a pack exactly as run and recover do and nothing more (no lint): 0 when it loads, the
// permanent-error code with the reason on stderr when not.
func TestPackLoadSaysWhetherAPackLoads(t *testing.T) {
	if code := runPack([]string{"load", "--pack", filepath.Join("..", "..", "examples", "shop")}); code != 0 {
		t.Errorf("a shipped pack: exit %d", code)
	}
	if code := runPack([]string{"load", "--pack", t.TempDir()}); code != lanelock.ExitInvalid {
		t.Errorf("an empty directory: exit %d, want %d", code, lanelock.ExitInvalid)
	}
}

// A revision given at build time wins (a worktree build has no VCS stamp).
func TestVersionPrintsTheBuildRevision(t *testing.T) {
	old := revision
	revision = "0123456789abcdef"
	defer func() { revision = old }()
	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	runVersion(nil)
	w.Close()
	os.Stdout = stdout
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	if !bytes.Contains(buf.Bytes(), []byte(`"revision":"0123456789abcdef"`)) {
		t.Fatalf("%s", buf.String())
	}
}
