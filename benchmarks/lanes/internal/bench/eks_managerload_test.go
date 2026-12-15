//go:build integration

package bench

import (
	"context"
	"os"
	"strings"
	"testing"
)

// Provider eks runs every step (build, run, release, kubectl, aws, the harness) on the manager's machine, so that
// machine's load is the load of the steps. The load gate applies to it per core: "overloaded" below is far above any
// core count, "calm" is zero.
const (
	overloaded = 1e6
	calmLoad   = 0
)

// eksLoadFlab is a manager on one local eks host with one lane (c1); eksExtra is added to the host's eks: block.
func eksLoadFlab(t *testing.T, eksExtra string) *flab {
	t.Helper()
	l := newFlab(t, "h1=c1")
	l.extra["h1"] = `, provider: eks, eks: {region: us-west-2, account: "123456789012", budget_per_hour: 50, vcpu_quota: 500, max_lanes: 1` + eksExtra + `}`
	l.writeInventory()
	dir := t.TempDir()
	fakeTools(t, dir, "aws", "eksctl") // the eks platform tools, as stubs
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+dir)
	l.m.EksCheck = func(context.Context, string, string) error { return nil }
	return l
}

func startedKinds(l *flab) []string {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()
	var out []string
	for _, s := range l.w.started {
		out = append(out, s.Kind)
	}
	return out
}

// A machine over the limit takes no new build: the lane says why (the load per core and the limit), and the build
// starts on the first pass after the machine calms down.
func TestEksStartsNoBuildWhileTheManagersMachineIsOverloaded(t *testing.T) {
	l := eksLoadFlab(t, "")
	l.add("e1", []string{"h1"}, "a@x", 1)
	l.w.load["h1"] = overloaded
	for i := 0; i < 3; i++ {
		l.pass()
	}
	if got := startedKinds(l); len(got) != 0 {
		t.Fatalf("steps started on an overloaded manager machine: %v\n%s", got, readString(l.root.path("bench.log")))
	}
	if why := l.lane("c1").Idle; !strings.Contains(why, "the manager's machine has load5") || !strings.Contains(why, "/core over max_load5_per_core 4") {
		t.Errorf("the lane does not say why it waits: %q", why)
	}
	l.w.load["h1"] = calmLoad
	l.pass()
	if l.w.last("c1", StepBuild) == nil {
		t.Fatalf("no build after the machine calmed down: %s", readString(l.root.path("bench.log")))
	}
}

// The gate stops a lane's next run, not its release or recover: those undo or finish what is already there.
func TestEksStartsNoRunWhileTheManagersMachineIsOverloadedButStillReleases(t *testing.T) {
	l := eksLoadFlab(t, "")
	l.add("e1", []string{"h1"}, "a@x", 1)
	l.runningStep("c1", StepBuild)
	l.buildOK("c1")
	l.w.load["h1"] = overloaded
	for i := 0; i < 3; i++ {
		l.pass()
	}
	if l.w.last("c1", StepRun) != nil {
		t.Fatalf("a run started on an overloaded manager machine\n%s", readString(l.root.path("bench.log")))
	}
	lf := l.m.lanes["c1"]
	for _, kind := range []string{StepRelease, StepRecover} {
		if lf.Step != nil {
			t.Fatalf("lane busy: %+v", lf.Step)
		}
		if !l.m.start(context.Background(), lf, Step{Kind: kind}) {
			t.Fatalf("a %s step was refused on an overloaded manager machine", kind)
		}
		lf.Step = nil
	}
	l.w.load["h1"] = calmLoad
	l.runningStep("c1", StepRun)
}

// max_load5_per_core: 0 turns the gate off.
func TestEksLoadGateCanBeSwitchedOff(t *testing.T) {
	l := eksLoadFlab(t, ", max_load5_per_core: 0")
	l.add("e1", []string{"h1"}, "a@x", 1)
	l.w.load["h1"] = overloaded
	l.runningStep("c1", StepBuild)
}

const timeoutReason = "SREGym fault description failed (timeout)"

// A run that fails with a timeout while the machine was over the limit is not the item's failure: no run is recorded
// (so the item stays queued with its attempts and retries intact) and the lane's cluster is made anew. The same
// failure on a calm machine is the item's.
func TestEksTimeoutOnAnOverloadedMachineIsNotCountedAsAFailureOfItsItem(t *testing.T) {
	for _, tc := range []struct {
		name    string
		load    float64
		psi     float64 // -1: the machine has no PSI
		counted bool
	}{{"overloaded", overloaded, -1, false}, {"calm", calmLoad, -1, true},
		{"cpu-saturated", calmLoad, 99, false}, {"high load, idle cpu", overloaded, 2, true}} {
		t.Run(tc.name, func(t *testing.T) {
			l := eksLoadFlab(t, "")
			l.add("e1", []string{"h1"}, "a@x", 1)
			run := l.toRun("c1")
			l.w.load["h1"] = tc.load
			if tc.psi >= 0 {
				l.w.cpuPSI["h1"] = tc.psi
			}
			l.w.finish(run.ID, Result{OK: false, Status: StatusInvalid, Reason: timeoutReason})
			l.pass()
			runs := l.exp("e1").Runs
			if tc.counted {
				if r := runs[RunID("a@x", 1, 1, 1)]; r.Status != StatusInvalid {
					t.Fatalf("a timeout on a calm machine must count: %+v", runs)
				}
				return
			}
			if len(runs) != 0 {
				t.Fatalf("a timeout on an overloaded machine was recorded as the item's run: %+v", runs)
			}
			if p := l.exp("e1").Progress(Seq{"a@x", 1}); p.Ended() || p.Attempt != 1 {
				t.Fatalf("the item did not stay queued: %+v", p)
			}
			if !strings.Contains(readString(l.root.path("bench.log")), "not counted as a failure of its item") {
				t.Errorf("the log does not say the failure was not counted\n%s", readString(l.root.path("bench.log")))
			}
		})
	}
}

// Another failure on the overloaded machine (not a timeout) is still the item's.
func TestEksNonTimeoutFailureOnAnOverloadedMachineStillCounts(t *testing.T) {
	l := eksLoadFlab(t, "")
	l.add("e1", []string{"h1"}, "a@x", 1)
	run := l.toRun("c1")
	l.w.load["h1"] = overloaded
	l.w.finish(run.ID, Result{OK: false, Status: StatusInvalid, Reason: "the fault was injected and the app crashed"})
	l.pass()
	if r := l.exp("e1").Runs[RunID("a@x", 1, 1, 1)]; r.Status != StatusInvalid {
		t.Fatalf("a failure that is no timeout must count: %+v", l.exp("e1").Runs)
	}
}

// A build that times out while the machine was over the limit does not count toward the lane's build failures (three
// in a row take a lane down until a human looks).
func TestEksBuildTimeoutOnAnOverloadedMachineIsNotABuildFailureOfTheLane(t *testing.T) {
	for _, tc := range []struct {
		name string
		load float64
		want int
	}{{"overloaded", overloaded, 0}, {"calm", calmLoad, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			l := eksLoadFlab(t, "")
			l.add("e1", []string{"h1"}, "a@x", 1)
			build := l.runningStep("c1", StepBuild)
			l.w.load["h1"] = tc.load
			l.w.finish(build.ID, Result{OK: false, Reason: "go run install-existing: TimeoutExpired"})
			l.pass()
			if got := l.lane("c1").BuildFailures; got != tc.want {
				t.Fatalf("build failures = %d, want %d\n%s", got, tc.want, readString(l.root.path("bench.log")))
			}
		})
	}
}

// The gate reads the CPU pressure (max_cpu_pressure, default DefaultEksMaxCPUPressure) and, only where the machine has
// no PSI, the load per core (max_load5_per_core, default DefaultEksMaxLoad5PerCore). 0 switches a measure off;
// max_load5_per_core: 0 alone keeps the whole gate off, as it did before the CPU pressure gate; a bad value is refused.
func TestEksManagerGateDefaultsAndCanBeSetOrSwitchedOff(t *testing.T) {
	for _, tc := range []struct {
		set  string
		want ManagerGate
	}{
		{"", ManagerGate{CPUPressure: DefaultEksMaxCPUPressure, Load5PerCore: DefaultEksMaxLoad5PerCore}},
		{", max_load5_per_core: 2.5", ManagerGate{CPUPressure: DefaultEksMaxCPUPressure, Load5PerCore: 2.5}},
		{", max_load5_per_core: 0", ManagerGate{}},
		{", max_cpu_pressure: 50", ManagerGate{CPUPressure: 50, Load5PerCore: DefaultEksMaxLoad5PerCore}},
		{", max_cpu_pressure: 0", ManagerGate{Load5PerCore: DefaultEksMaxLoad5PerCore}},
		{", max_cpu_pressure: 50, max_load5_per_core: 0", ManagerGate{CPUPressure: 50}},
	} {
		inv, err := loadInv(t, strings.Replace(eksHost, "idle_timeout: 5m", "idle_timeout: 5m"+tc.set, 1))
		if err != nil {
			t.Fatalf("%q: %v", tc.set, err)
		}
		h := inv.Hosts["e"]
		if got := h.ManagerGate(); got != tc.want {
			t.Errorf("%q: gate %+v, want %+v", tc.set, got, tc.want)
		}
		// Without a CPU pressure reading the load budget is the per-core limit times the cores; with one the load is
		// not what is gated, so there is no load budget.
		if got, want := h.LoadBudget(HostStatus{Cores: 16}), tc.want.Load5PerCore*16; got != want {
			t.Errorf("%q: budget on 16 cores without PSI %v, want %v", tc.set, got, want)
		}
		psi := 1.0
		if got := h.LoadBudget(HostStatus{Cores: 16, CPUPressure: &psi}); got != 0 {
			t.Errorf("%q: budget with a CPU pressure reading %v, want 0", tc.set, got)
		}
	}
	for _, bad := range []string{"max_load5_per_core: -1", "max_cpu_pressure: -1", "max_cpu_pressure: 101"} {
		key := strings.SplitN(bad, ":", 2)[0]
		if _, err := loadInv(t, strings.Replace(eksHost, "idle_timeout: 5m", "idle_timeout: 5m, "+bad, 1)); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

// A load average far over the limit made of tasks that wait on I/O (NFS) is no reason to stop: with a CPU pressure
// reading the gate follows the CPU pressure, and builds and runs start while the CPU is free.
func TestEksHighLoadWithLowCPUPressureDoesNotBlock(t *testing.T) {
	l := eksLoadFlab(t, "")
	l.add("e1", []string{"h1"}, "a@x", 1)
	l.w.load["h1"] = overloaded
	l.w.cpuPSI["h1"] = 3
	build := l.runningStep("c1", StepBuild)
	l.w.finish(build.ID, Result{OK: true})
	l.pass()
	if l.w.last("c1", StepRun) == nil {
		t.Fatalf("no run under a high load with an idle CPU: lane %q\n%s", l.lane("c1").Idle, readString(l.root.path("bench.log")))
	}
}

// A saturated CPU stops new builds even under a low load average, and the lane names the reading and the limit.
func TestEksHighCPUPressureBlocksAndNamesTheReading(t *testing.T) {
	l := eksLoadFlab(t, "")
	l.add("e1", []string{"h1"}, "a@x", 1)
	l.w.load["h1"] = calmLoad
	l.w.cpuPSI["h1"] = 95.5
	for i := 0; i < 3; i++ {
		l.pass()
	}
	if got := startedKinds(l); len(got) != 0 {
		t.Fatalf("steps started on a CPU-saturated manager machine: %v", got)
	}
	if why := l.lane("c1").Idle; !strings.Contains(why, "CPU pressure (some avg300) 95.5%") || !strings.Contains(why, "over max_cpu_pressure 80") {
		t.Errorf("the lane does not name the reading: %q", why)
	}
	l.w.cpuPSI["h1"] = 10
	l.pass()
	if l.w.last("c1", StepBuild) == nil {
		t.Fatalf("no build after the CPU calmed down: %s", readString(l.root.path("bench.log")))
	}
}

// max_load5_per_core: 0 (without max_cpu_pressure) still switches the whole gate off, CPU pressure included.
func TestEksLoadGateSwitchedOffIgnoresCPUPressure(t *testing.T) {
	l := eksLoadFlab(t, ", max_load5_per_core: 0")
	l.add("e1", []string{"h1"}, "a@x", 1)
	l.w.load["h1"] = overloaded
	l.w.cpuPSI["h1"] = 100
	l.runningStep("c1", StepBuild)
}

// The probe reads the CPU pressure (some avg300) next to the load, and reports none where the kernel has no PSI.
func TestProbeReadsCPUPressureAndReportsNoneWithoutPSI(t *testing.T) {
	proc := t.TempDir()
	old := procDir
	procDir = proc
	t.Cleanup(func() { procDir = old })
	must(t, os.WriteFile(proc+"/loadavg", []byte("900.10 950.25 700.00 3/4000 12345\n"), 0o644))
	p := ProbeStaging(t.TempDir(), nil, nil)
	if p.Load5 != 950.25 || p.CPUPressure != nil {
		t.Fatalf("without PSI: load5 %v, cpu pressure %v", p.Load5, p.CPUPressure)
	}
	must(t, os.MkdirAll(proc+"/pressure", 0o755))
	must(t, os.WriteFile(proc+"/pressure/cpu", []byte("some avg10=1.50 avg60=2.25 avg300=3.75 total=123\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n"), 0o644))
	p = ProbeStaging(t.TempDir(), nil, nil)
	if p.CPUPressure == nil || *p.CPUPressure != 3.75 {
		t.Fatalf("cpu pressure %v, want 3.75", p.CPUPressure)
	}
}

// `lanes preflight` reports the manager machine's load, cores and free memory for an eks host and fails it over the limit,
// so a plan is not added to a machine that cannot run it.
func TestPreflightFailsAnEksHostWhoseManagerMachineIsOverloaded(t *testing.T) {
	inv, err := loadInv(t, eksHost+"checkouts:\n  sdobench: {abc: {e: /fz}}\n")
	must(t, err)
	spec := Spec{Name: "x", SDOBench: "abc", Hosts: []string{"e"}}
	for _, tc := range []struct {
		load   string
		psi    string // "": the machine has no PSI
		wantOK bool
		detail string
	}{{"36", "", true, "load5 36.0 on 16 cores = 2.25/core"}, {"9000", "", false, "over max_load5_per_core 4"},
		{"9000", "4.5", true, "CPU pressure (some avg300) 4.5%, under max_cpu_pressure 80"},
		{"10", "97", false, "CPU pressure (some avg300) 97.0% is over max_cpu_pressure 80"}} {
		run := func(_ context.Context, _, script string) (string, error) {
			if strings.Contains(script, "memavail_kb") {
				out := "load5 " + tc.load + "\ncores 16\nmemavail_kb 33554432\ndisk_staging_kb 1073741824\n"
				if tc.psi != "" {
					out += "cpu_psi_some_avg300 " + tc.psi + "\n"
				}
				return out, nil
			}
			return "", nil
		}
		var got *PreflightResult
		for _, r := range runPreflight(context.Background(), inv, []specFile{{Spec: spec}}, PreflightOptions{}, run) {
			if r.Check == "manager-machine" {
				r := r
				got = &r
			}
		}
		if got == nil {
			t.Fatalf("load %s: no manager-machine check", tc.load)
		}
		if got.OK != tc.wantOK || !strings.Contains(got.Detail, tc.detail) || !strings.Contains(got.Detail, "MemAvailable 32 GB") {
			t.Errorf("load %s: %v %q", tc.load, got.OK, got.Detail)
		}
	}
}
