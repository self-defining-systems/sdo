package bench

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// buildLab is an in-memory manager over hosts h1, h2 with experiments pool (hold), run and their lanes.
func buildLab(hosts map[string]Host) *Manager {
	exp := func(name string, hold bool) *Experiment {
		s := Spec{Name: name, App: "a", SDOBench: "0b528ac", Hosts: []string{"h1", "h2"}, Hold: hold, Lanes: 4}
		return &Experiment{Name: name, Spec: &s, Lock: Lock{Spec: s}}
	}
	return &Manager{
		inv:      Inventory{Hosts: hosts, Checkouts: Checkouts{SDOBench: map[string]map[string]string{"0b528ac": {"h1": "/f", "h2": "/f"}}}},
		exps:     map[string]*Experiment{"pool": exp("pool", true), "run": exp("run", false)},
		lanes:    map[string]*LaneFile{},
		hosts:    map[string]HostStatus{"h1": {}, "h2": {}},
		gcWanted: map[string]bool{},
	}
}

func (m *Manager) building(lane, host, exp string) {
	m.lanes[lane] = &LaneFile{Lane: lane, Host: host, Experiment: exp, State: LaneBuilding, Step: &StepRef{Kind: StepBuild}}
}

func (m *Manager) freeOn(lane, host string) {
	m.lanes[lane] = &LaneFile{Lane: lane, Host: host, State: LaneFree}
}

// Without max_pool_builds, pool builds and run builds share max_builds (as before): a pool refill blocks a run build.
// With it, each kind has a budget of its own and neither starves the other.
func TestPoolBuildsHaveTheirOwnBudget(t *testing.T) {
	reach := map[string]bool{"h1": true}
	shared := buildLab(map[string]Host{"h1": {MaxBuilds: 1, MaxLoad5: 100}})
	shared.building("p1", "h1", "pool")
	shared.freeOn("f1", "h1")
	if l := shared.freeLane("run", shared.exps["run"].Measured(), reach); l != nil {
		t.Fatalf("shared budget: a run build started beside a pool build at max_builds 1 (%s)", l.Lane)
	}

	m := buildLab(map[string]Host{"h1": {MaxBuilds: 1, MaxPoolBuilds: 1, MaxLoad5: 100}})
	m.building("p1", "h1", "pool")
	m.freeOn("f1", "h1")
	if l := m.freeLane("run", m.exps["run"].Measured(), reach); l == nil || l.Lane != "f1" {
		t.Fatalf("a pool build took the run builds' budget: %v", l)
	}
	if l := m.freeLane("pool", m.exps["pool"].Measured(), reach); l != nil {
		t.Fatalf("a second pool build started at max_pool_builds 1 (%s)", l.Lane)
	}
	if why := m.buildBlock("h1", m.exps["pool"].Measured(), reach); why != "host h1 runs max_pool_builds (1) pool builds" {
		t.Fatalf("idle reason %q", why)
	}
	m.building("r1", "h1", "run")
	m.freeOn("f1", "h1")
	m.lanes["p1"].Step, m.lanes["p1"].State = nil, LaneReady
	if l := m.freeLane("pool", m.exps["pool"].Measured(), reach); l == nil {
		t.Fatal("a run build took the pool builds' budget")
	}
	if l := m.freeLane("run", m.exps["run"].Measured(), reach); l != nil {
		t.Fatalf("a second run build started at max_builds 1 (%s)", l.Lane)
	}
}

// A host with more threads in disk sleep than max_dstate starts no build; the next host in the spec's order does.
func TestDStateGateSkipsAStalledHost(t *testing.T) {
	m := buildLab(map[string]Host{"h1": {MaxBuilds: 2, MaxLoad5: 100, MaxDState: 10}, "h2": {MaxBuilds: 2, MaxLoad5: 100}})
	m.freeOn("a", "h1")
	m.freeOn("b", "h2")
	reach := map[string]bool{"h1": true, "h2": true}
	d := 11
	m.hosts["h1"] = HostStatus{DState: &d}
	if l := m.freeLane("run", m.exps["run"].Measured(), reach); l == nil || l.Host != "h2" {
		t.Fatalf("built on a host above max_dstate: %+v", l)
	}
	if why, _ := m.freshBlock("h1", m.exps["run"].Measured()); why != "host h1 has 11 threads in disk sleep, above max_dstate 10" {
		t.Fatalf("idle reason %q", why)
	}
	d = 10
	if l := m.freeLane("run", m.exps["run"].Measured(), reach); l == nil || l.Host != "h1" {
		t.Fatalf("at max_dstate the host may build: %+v", l)
	}
	m.hosts["h1"] = HostStatus{} // not measured: no gate
	if l := m.freeLane("run", m.exps["run"].Measured(), reach); l == nil || l.Host != "h1" {
		t.Fatalf("an unmeasured host is gated: %+v", l)
	}
}

func TestCountDState(t *testing.T) {
	proc := t.TempDir()
	for path, stat := range map[string]string{
		"1/task/1/stat":    "1 (init) S 0 1 1",
		"2/task/2/stat":    "2 (kworker) D 0 1 1",
		"2/task/3/stat":    "3 (a (b) c) D 0 1 1", // comm with spaces and parentheses
		"4/task/4/stat":    "4 (Dx) R 0 1 1",
		"self/task/9/stat": "9 (x) D 0 1 1", // not a pid directory
	} {
		p := filepath.Join(proc, path)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(stat), 0o644))
	}
	n, err := CountDState(proc)
	if err != nil || n != 2 {
		t.Fatalf("CountDState = %d, %v; want 2", n, err)
	}
	if _, err := CountDState(t.TempDir()); err == nil {
		t.Fatal("an empty proc reads as 0 threads, want an error (no gate rather than a false all-clear)")
	}
}

func TestInventoryPoolBuildsAndDStateValidation(t *testing.T) {
	inv, err := loadInv(t, strings.Replace(vcHost, "    max_builds: 1\n", "    max_builds: 1\n    max_pool_builds: 2\n    max_dstate: 16\n", 1))
	if err != nil || inv.Hosts["h"].MaxPoolBuilds != 2 || inv.Hosts["h"].MaxDState != 16 {
		t.Fatalf("%v %+v", err, inv.Hosts["h"])
	}
	if _, err := loadInv(t, strings.Replace(vcHost, "    max_builds: 1\n", "    max_builds: 1\n    max_dstate: -1\n", 1)); err == nil || !strings.Contains(err.Error(), "max_dstate") {
		t.Fatalf("negative max_dstate: %v", err)
	}
}

// Only a host with max_dstate pays for counting the threads in disk sleep.
func TestLocalProbeCountsDStateOnlyWhenGated(t *testing.T) {
	dir := t.TempDir()
	p, err := localHost{staging: dir}.Probe(t.Context(), nil, nil)
	if err != nil || p.DState != nil {
		t.Fatalf("ungated probe read D state: %v %v", p.DState, err)
	}
	p, err = localHost{staging: dir, dstate: true}.Probe(t.Context(), nil, nil)
	if err != nil || p.DState == nil {
		t.Fatalf("gated probe did not read D state: %v", err)
	}
}
