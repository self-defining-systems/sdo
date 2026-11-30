package runtime

import (
	"context"
	"testing"
	"time"

	"sdo.dev/operator/notify"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/sdktest"
	"sdo.dev/operator/sdk/traffic"
)

// windowSetView is a snapshot carrying fixed traffic windows.
type windowSetView struct {
	sdk.DetectionContext
	windows map[string]traffic.Window
}

func (v windowSetView) TrafficWindow(id string) (traffic.Window, bool) {
	w, ok := v.windows[id]
	return w, ok
}
func (v windowSetView) TrafficWindows() map[string]traffic.Window { return v.windows }

func limitWindow(at time.Time, outcomes ...traffic.Sample) traffic.Window {
	workload := traffic.Workload{Name: "probe-hooks", Purpose: traffic.PurposeHealthProbe, Scenarios: []traffic.WorkloadScenario{{ID: "webhooks"}}}.WithDefaults()
	for i := range outcomes {
		outcomes[i].At, outcomes[i].Iteration = at.Add(time.Duration(i)*time.Second), uint64(i)
	}
	return traffic.Window{Workload: workload, ObservedAt: at.Add(time.Duration(len(outcomes)) * time.Second), Scenarios: []traffic.ScenarioObservations{
		{Scenario: traffic.Descriptor{ID: "webhooks", Target: traffic.Target{Service: "web", Port: 80}}, Samples: outcomes, Qualified: true},
	}}
}

// A probe that fails only because its own leftovers filled an application
// limit (the SDK's DefectProbeLimit sample) is the monitor's failure: its user
// test reports no finding, so it can neither open nor hold an incident, and
// the operator hears of it once on the monitor channel (monitor_degraded,
// status monitor, never firing), then once more when the probe measures
// again (monitor_restored). The same answers as application errors would
// fail the user test.
func TestALeakedResourceLimitIsMonitorDegradedNotAHeldIncident(t *testing.T) {
	at := time.Unix(1000, 0).UTC()
	limited := traffic.Sample{Outcome: traffic.OutcomeInvalid, Defect: traffic.DefectProbeLimit, Step: "create", Status: 422,
		Error: "HTTP 422: Maximum number of project hooks (100) exceeded"}
	samples := func(sample traffic.Sample) []traffic.Sample {
		out := make([]traffic.Sample, 12)
		for i := range out {
			out[i] = sample
		}
		return out
	}
	detector := traffic.NewDetector(sdk.DetectorSpec{ID: "traffic-probe-hooks", Class: sdk.DetectorClassHealth}, "probe-hooks")
	base := sdktest.Snapshot{NamespaceName: "demo", ObservedAtTime: &at}
	monitorSide := windowSetView{DetectionContext: base, windows: map[string]traffic.Window{"probe-hooks": limitWindow(at, samples(limited)...)}}
	if findings, err := detector.Detect(context.Background(), monitorSide); err != nil || len(findings) != 0 {
		t.Fatalf("a monitor-side failure must not fail the user test: %v %v", findings, err)
	}
	asErrors := limited
	asErrors.Outcome, asErrors.Defect = traffic.OutcomeError, ""
	userSide := windowSetView{DetectionContext: base, windows: map[string]traffic.Window{"probe-hooks": limitWindow(at, samples(asErrors)...)}}
	if findings, _ := detector.Detect(context.Background(), userSide); len(findings) != 1 {
		t.Fatalf("the same answers as application errors must fail the user test: %v", findings)
	}

	c, _ := alertSetController(t, at, &switchedProbe{id: "traffic-probe-opening", scenario: "ssh"})
	sent := &notifications{}
	c.SetNotifier(sent, "demo-sdo/sdo-controller-state")
	c.pageMonitor(monitorSide, at)
	c.pageMonitor(monitorSide, at.Add(time.Second))
	degraded := sent.of(notify.MonitorDegraded)
	if len(degraded) != 1 || degraded[0].Status != notify.StatusMonitor || degraded[0].Alerts[0].Journey != "webhooks" ||
		degraded[0].Alerts[0].Rule != traffic.DefectProbeLimit || len(sent.of(notify.Firing)) != 0 {
		t.Fatalf("monitor notifications = %+v", sent.events)
	}
	measuring := limitWindow(at, append(samples(limited), traffic.Sample{Outcome: traffic.OutcomeOK, Status: 201})...)
	c.pageMonitor(windowSetView{DetectionContext: base, windows: map[string]traffic.Window{"probe-hooks": measuring}}, at.Add(20*time.Second))
	if restored := sent.of(notify.MonitorRestored); len(restored) != 1 || restored[0].ID == degraded[0].ID {
		t.Fatalf("restored notifications = %+v", restored)
	}
}
