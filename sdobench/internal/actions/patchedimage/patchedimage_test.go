package patchedimage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/api", map[string]string{"app": "api"}, map[string]any{"name": "side", "image": "side:1"}, map[string]any{"name": "api", "image": "reg/shop:aaaa"})
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		switch {
		case name == "bash" && args[1] == buildScript:
			return []byte("patching\n" + args[4] + ":bbbb\n"), nil, true
		case name == "docker" && args[0] == "image":
			return nil, nil, true
		case name == "kubectl" && strings.Contains(line, "get nodes"):
			return []byte("node1"), nil, true
		case name == "docker" && strings.Contains(line, "crictl inspecti"):
			return nil, nil, true
		}
		return nil, nil, false
	})
	return s
}

func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: patchedImage{}, World: world,
		Args: action.Args{"workload": "deploy/api", "container": "api", "source": "/src", "patch": "/src/x.patch"},
		Tamper: func(s *conformance.Sim) {
			cs := s.Objects["deploy/api"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
			cs[1].(map[string]any)["image"] = "reg/shop:fixed"
		}})
}

// The build runs the app's tests in a copy of the source without .git: Go must not stamp VCS data
// (`error obtaining VCS status`), so a family's test and build need no -buildvcs=false of their own.
func TestBuildScriptDisablesGoVCSStamping(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"docker", "kind"} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(dir, "src")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\n"), 0o644)
	patch := filepath.Join(dir, "p.patch")
	os.WriteFile(patch, []byte("--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-one\n+two\n"), 0o644)
	out := filepath.Join(dir, "goflags")
	for name, pre := range map[string]string{"unset": "", "set": "GOFLAGS=-mod=mod"} {
		cmd := exec.Command("bash", "-c", buildScript, src, patch, "repo/x", `printf %s "$GOFLAGS" > `+out, "lane", "build")
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		if pre != "" {
			cmd.Env = append(cmd.Env, pre)
		} else {
			cmd.Env = append(cmd.Env, "GOFLAGS=")
		}
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, b)
		}
		got, _ := os.ReadFile(out)
		if !strings.Contains(string(got), "-buildvcs=false") {
			t.Errorf("%s: the test runs with GOFLAGS=%q, want -buildvcs=false in it", name, got)
		}
		if name == "set" && !strings.Contains(string(got), "-mod=mod") {
			t.Errorf("the caller's GOFLAGS were dropped: %q", got)
		}
	}
}

// With $SDOBENCH_IMAGE_PUBLISH the built image goes to that command and nothing is loaded into a kind node.
func TestBuildScriptPublishesInsteadOfLoadingWhenAskedTo(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	log := filepath.Join(dir, "calls")
	for _, tool := range []string{"docker", "kind", "publish"} {
		body := "#!/bin/sh\necho " + tool + " \"$@\" >> " + log + "\n"
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(dir, "src")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\n"), 0o644)
	patch := filepath.Join(dir, "p.patch")
	os.WriteFile(patch, []byte("--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-one\n+two\n"), 0o644)
	cmd := exec.Command("bash", "-c", buildScript, src, patch, "repo/x", "true", "lane", "build")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "SDOBENCH_IMAGE_PUBLISH=publish --as-declared")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	img := strings.TrimSpace(string(out))
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "publish --as-declared "+img) || strings.Contains(string(calls), "kind ") {
		t.Fatalf("image %s, calls:\n%s", img, calls)
	}
}
