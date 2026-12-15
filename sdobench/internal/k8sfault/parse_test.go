package k8sfault

import (
	"errors"
	"testing"
)

const inspectJSON = `{"info":{"pid":4242,"runtimeSpec":{"mounts":[{"destination":"/var/lib/postgresql/data","source":"/var/local-path-provisioner/pvc-x"},{"destination":"/proc","source":"proc"}]}}}`

func TestParseCrictlInspect(t *testing.T) {
	pid, mounts, err := ParseCrictlInspect([]byte(inspectJSON))
	if err != nil || pid != 4242 || mounts["/var/lib/postgresql/data"] != "/var/local-path-provisioner/pvc-x" {
		t.Fatalf("pid=%d mounts=%v err=%v", pid, mounts, err)
	}
	if _, _, err := ParseCrictlInspect([]byte(`{"info":{"pid":0}}`)); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("pid 0 should mean no container, got %v", err)
	}
	if _, _, err := ParseCrictlInspect([]byte(`nope`)); err == nil {
		t.Fatal("want parse error")
	}
}

func TestParseContainerID(t *testing.T) {
	if id, err := ParseContainerID("containerd://abc\n"); err != nil || id != "abc" {
		t.Fatalf("%q %v", id, err)
	}
	for _, bad := range []string{"", "containerd://", "abc"} {
		if _, err := ParseContainerID(bad); !errors.Is(err, ErrNoTarget) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestParseCgroupPathAndCPULimit(t *testing.T) {
	p, err := ParseCgroupPath("0::/kubelet.slice/x.scope\n")
	if err != nil || p != "/sys/fs/cgroup/kubelet.slice/x.scope" {
		t.Fatalf("%q %v", p, err)
	}
	if _, err := ParseCgroupPath("12:cpu:/x\n"); err == nil {
		t.Fatal("cgroup v1 must be rejected")
	}
	for in, want := range map[string]string{"500m": "50000 100000", "250m": "25000 100000", "1": "100000 100000", "2": "200000 100000", "": "max 100000", "junk": "max 100000"} {
		if got := CPUMaxFromLimit(in); got != want {
			t.Errorf("CPUMaxFromLimit(%q)=%q want %q", in, got, want)
		}
	}
}
