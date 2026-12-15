package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestViewCheckAcceptsTheToyPlugin(t *testing.T) {
	out := t.TempDir()
	hook, _ := filepath.Abs("../../internal/benchview/testdata/toy-hook")
	cmd := exec.Command(hook, "collect")
	cmd.Env = append(os.Environ(), "BENCH_OUT="+out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	if code := runViewCheck([]string{out}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if err := os.WriteFile(filepath.Join(out, "view.json"), []byte(`{"schema":"sdobench.view/v1","panels":[{"type":"markdown"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runViewCheck([]string{out}); code != 1 {
		t.Fatalf("a broken view: exit %d", code)
	}
}
