package bench

import (
	"context"
	"strings"
	"testing"
)

// nopOps starts nothing: enough for the manager's own bookkeeping around a step.
type nopOps struct{ HostOps }

func (nopOps) Start(context.Context, Step) error { return nil }

// The disk floor counts the build's own footprint: a host with 119G free and a floor of 100G takes a light app's
// build but not a GitLab one's (30G), and gc is asked for; the spec's build_disk and a larger measured footprint win.
func TestDiskFloorCountsTheBuildsFootprint(t *testing.T) {
	m := buildLab(map[string]Host{"h1": {MaxBuilds: 2, MaxLoad5: 100, MinFree: "100G"}})
	m.Root = Root(t.TempDir())
	m.footprints = map[string]map[string]int64{}
	m.freeOn("a", "h1")
	m.hosts["h1"] = HostStatus{Free: 119 << 30}
	reach := map[string]bool{"h1": true}
	light := Spec{Name: "light", App: "examples/shop", SDOBench: "0b528ac", Hosts: []string{"h1"}, Lanes: 1}
	gitlab := light
	gitlab.Name, gitlab.App = "gl", "examples/gitlab"

	if why, _ := m.freshBlock("h1", light); why != "" {
		t.Fatalf("a light build (10G) above the floor is blocked: %s", why)
	}
	why, floor := m.freshBlock("h1", gitlab)
	if !floor || !strings.Contains(why, "host h1 has 119G free: a build of examples/gitlab (30G, the app's default) would leave it below its floor 100G") {
		t.Fatalf("a GitLab build that would cross the floor: %q (floor %v)", why, floor)
	}
	if l := m.freeLane("gl", gitlab, reach); l != nil || !m.gcWanted["h1"] {
		t.Fatalf("freeLane took %v; gc wanted %v", l, m.gcWanted["h1"])
	}

	small := gitlab
	small.BuildDisk = "5G"
	if why, _ := m.freshBlock("h1", small); why != "" {
		t.Fatalf("the spec's build_disk is not used: %s", why)
	}
	m.footprints["h1"] = map[string]int64{"examples/shop": 25 << 30}
	if why, _ := m.freshBlock("h1", light); !strings.Contains(why, "25G, measured on h1") {
		t.Fatalf("a larger measured footprint is not used: %q", why)
	}
}

// A fresh build's footprint is measured only when it ran alone on its host; the largest is kept and persisted.
func TestBuildFootprintIsMeasuredOnlyAlone(t *testing.T) {
	m := buildLab(map[string]Host{"h1": {MaxBuilds: 2, MaxLoad5: 100}})
	m.Root = Root(t.TempDir())
	m.footprints = map[string]map[string]int64{}
	m.Ops = func(string, Host) HostOps { return nopOps{} }
	m.freeOn("a", "h1")
	m.freeOn("b", "h1")
	x := m.exps["run"]
	if !m.start(context.Background(), m.lanes["a"], Step{Kind: StepBuild}) || m.lanes["a"].Step.Overlap {
		t.Fatalf("a build alone on its host is marked overlapped: %+v", m.lanes["a"].Step)
	}
	m.start(context.Background(), m.lanes["b"], Step{Kind: StepRelease})
	if !m.lanes["a"].Step.Overlap || !m.lanes["b"].Step.Overlap {
		t.Fatal("a release beside a build does not mark both overlapped")
	}
	m.measureFootprint(m.lanes["a"], m.lanes["a"].Step, x, Result{FreeBefore: 100 << 30, FreeAfter: 60 << 30})
	if len(m.footprints) != 0 {
		t.Fatalf("an overlapped build was measured: %v", m.footprints)
	}
	alone := &StepRef{Kind: StepBuild}
	m.measureFootprint(m.lanes["a"], alone, x, Result{FreeBefore: 100 << 30, FreeAfter: 70 << 30})
	m.measureFootprint(m.lanes["a"], alone, x, Result{FreeBefore: 100 << 30, FreeAfter: 80 << 30})
	if got := m.footprints["h1"]["a"]; got != 30<<30 {
		t.Fatalf("footprint %d, want the largest (30G)", got)
	}
	var disk map[string]map[string]int64
	if err := readJSON(m.Root.path(footprintsFile), &disk); err != nil || disk["h1"]["a"] != 30<<30 {
		t.Fatalf("not persisted: %v %v", disk, err)
	}
}

func TestSpecBuildDisk(t *testing.T) {
	if DefaultBuildDisk("examples/gitlab/") != "30G" || DefaultBuildDisk("examples/shop") != "10G" {
		t.Fatal("defaults")
	}
	s := Spec{BuildDisk: "lots"}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "build_disk") {
		t.Fatalf("a bad build_disk: %v", err)
	}
}
