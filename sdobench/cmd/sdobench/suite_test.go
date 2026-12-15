package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

func TestIDJobsScreenAtFullStrengthAndShareTheDisk(t *testing.T) {
	if err := loadEntries(nil); err != nil {
		t.Fatal(err)
	}
	jobs, err := idJobs([]run.Job{
		{Fault: "dependency-delay@dependency:sts/postgres:5432", Operator: "noop", Seed: 1},
		{Fault: "dependency-delay@dependency:sts/postgres:5432", Operator: "rollback", Seed: 1},
		{Fault: "dependency-disk-slow@data:pvc/data-postgres-0", Operator: "noop", Seed: 1},
	}, action.App{}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 5 || !jobs[0].Screen || !jobs[1].Screen || jobs[2].Screen {
		t.Fatalf("want two screening jobs first: %+v", jobs)
	}
	if jobs[0].ScreenedAs != "dependency-delay@dependency:sts/postgres:5432?delay_ms=5000" {
		t.Errorf("delay screened as %s", jobs[0].ScreenedAs)
	}
	if jobs[1].ScreenedAs != "dependency-disk-slow@data:pvc/data-postgres-0" {
		t.Errorf("disk screened as %s", jobs[1].ScreenedAs)
	}
	if len(jobs[4].Shared) != 1 || jobs[4].Shared[0] != "disk" || len(jobs[2].Shared) != 0 {
		t.Errorf("shared: %v %v", jobs[4].Shared, jobs[2].Shared)
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{"--window=2m30s": "--window=2m30s", "a b": "'a b'", "it's": `'it'\''s'`, "": "''"} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestLockLanesRefusesASecondSuiteOnTheSameNamespace(t *testing.T) {
	dir := t.TempDir()
	lanes := []run.Lane{{Host: "local", Env: env.Env{Namespace: "x1"}}}
	held, err := lockLanes(dir, lanes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockLanes(dir, lanes); err == nil {
		t.Fatal("a second suite got the same lane")
	}
	other, err := lockLanes(dir, []run.Lane{{Host: "local", Env: env.Env{Namespace: "x2"}}})
	if err != nil {
		t.Fatalf("another namespace: %v", err)
	}
	unlockLanes(other)
	unlockLanes(held)
	again, err := lockLanes(dir, lanes)
	if err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	unlockLanes(again)
}

// Adding a fault entry to a pack keeps every other fault's cached baselines;
// changing the app (or a fault's patch) does not.
func TestPackVersionLeavesOutFaultEntries(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, s string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("app.yaml", "name: x\n")
	write("faults/a.yaml", "name: a\n")
	p := &apppack.Pack{Dir: dir, Name: "x"}
	v1 := packVersion(p, dir)
	write("faults/b.yaml", "name: b\n")
	if v2 := packVersion(p, dir); v2 != v1 {
		t.Fatalf("a new fault entry changed the pack version: %s -> %s", v1, v2)
	}
	write("faults/b.patch", "diff\n")
	v3 := packVersion(p, dir)
	if v3 == v1 {
		t.Fatal("a fault's patch is content: it must change the version")
	}
	write("up.sh", "#!/bin/sh\n")
	if packVersion(p, dir) == v3 {
		t.Fatal("changing the app must change the version")
	}
}
