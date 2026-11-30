package journeycheck

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"sdo.dev/operator/sdk/traffic"
)

// ItemSoak is the healthy run of a scenario at its scheduled cadence.
const ItemSoak = "healthy-run"

// SoakWorkloads keeps the scenarios that passed this run's one-shot checks.
// Drop their peers' share of the rate so a retry does not drive the selected
// probes at the full workload's rate.
func SoakWorkloads(workloads []traffic.Workload, report Report) []traffic.Workload {
	if report.PlannedRate > report.Cap {
		return nil
	}
	var out []traffic.Workload
	for _, w := range workloads {
		if w.Purpose != traffic.PurposeHealthProbe {
			continue
		}
		var scenarios []traffic.WorkloadScenario
		keep := map[string]bool{}
		for _, scenario := range w.Scenarios {
			if scenario.KnownBroken == nil && report.judged(scenario.ID) && report.redOf(scenario.ID) == "" {
				scenarios = append(scenarios, scenario)
				keep[scenario.ID] = true
			}
		}
		if len(scenarios) == 0 {
			continue
		}
		if len(scenarios) != len(w.Scenarios) {
			plan := w.WithDefaults().SamplingPlan()
			slots := 0
			for _, id := range plan.Schedule {
				if keep[id] {
					slots++
				}
			}
			w.RatePerSecond = plan.Rate * float64(slots) / float64(len(plan.Schedule))
			w.Scenarios = scenarios
		}
		out = append(out, w)
	}
	return out
}

// Soaked judges the windows a prober recorded over a healthy run: a scenario
// with a failed sample, or that never qualified, is red. A sample that waited
// for SDO's own setup (awaitsSetup) is not judged; a scenario with only
// such samples is skipped, never red.
func Soaked(windows map[string]traffic.Window) []Result {
	var out []Result
	limiter := rateLimitedProbe(windows)
	for name, window := range windows {
		for _, o := range window.Scenarios {
			id := o.Scenario.ID
			failed, worst := 0, ""
			var limited, paused, failures []traffic.Sample
			// An unset bound is calibrated from the soak, not judged by the default.
			budget := time.Duration(0)
			if window.Workload.LatencyBoundAuthored(id) {
				budget = window.Workload.ScenarioSLO(id).MaxLatency.Duration()
			}
			scheduled, waited := ran(o.Samples)
			confirming, _ := ran(o.Confirming)
			samples := slices.Concat(scheduled, confirming)
			if len(samples) == 0 && waited != nil {
				out = append(out, Result{ItemSoak, name + "/" + id, Skipped, "never ran: SDO was still provisioning its probe user (" + waited.Error + "), so nothing was sent; SDO's setup, not the probe's to fix"})
				continue
			}
			for _, s := range samples {
				switch {
				case s.Outcome != traffic.OutcomeOK && s.Status == http.StatusTooManyRequests:
					limited = append(limited, s)
					worst = describe(s)
				case s.Defect == traffic.DefectRateLimited:
					paused = append(paused, s)
					worst = describe(s)
				case s.Outcome != traffic.OutcomeOK:
					failures = append(failures, s)
					worst = describe(s)
				case s.CleanupError != "":
					worst = "cleanup: " + s.CleanupError
				case budget > 0 && s.Latency > budget:
					worst = fmt.Sprintf("iteration latency %s > %s", s.Latency.Round(time.Millisecond), budget)
				default:
					continue
				}
				failed++
			}
			r := Result{ItemSoak, name + "/" + id, Green, fmt.Sprintf("%d samples, none failed", len(scheduled))}
			first, last, listed := markedSpan(scheduled)
			switch {
			case len(limited) > 0:
				r.Status, r.Detail = Red, fmt.Sprintf("%d of %d samples failed while healthy: %s; %s", failed, len(samples), describe(limited[len(limited)-1]), rateLimitAdvice(window.Workload, id))
			case len(paused) > 0 && limiter != "":
				r.Status, r.Detail = Red, fmt.Sprintf("%d of %d samples failed while healthy: %d not sent while the application rate-limited %s (HTTP 429), so every probe of that target waited; fix that probe and this one passes", failed, len(samples), len(paused), limiter)
			case failed > 0:
				r.Status, r.Detail = Red, fmt.Sprintf("%d of %d samples failed while healthy: %s%s", failed, len(samples), worst, growing(samples, failures))
			case !o.Qualified:
				r.Status, r.Detail = Red, strings.TrimSpace("never qualified: too few usable samples in the run "+o.LastInvalid)
			case listed && last-first > maxMarkedGrowth:
				r.Status, r.Detail = Red, fmt.Sprintf("probe-marked records in the list users read rose from %d to %d over the run: the probes leave data behind (a delete the application only scheduled?) and it crowds users' records; make cleanup remove it for good and read it back gone", first, last)
			}
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Subject < out[j].Subject })
	return out
}

// ran is the samples that ran, without those that waited for SDO's own setup
// (awaitsSetup), and the latest of those that waited, nil when none.
func ran(samples []traffic.Sample) ([]traffic.Sample, *traffic.Sample) {
	var out []traffic.Sample
	var waited *traffic.Sample
	for i, s := range samples {
		if awaitsSetup(s) {
			if waited == nil || !s.At.Before(waited.At) {
				waited = &samples[i]
			}
			continue
		}
		out = append(out, s)
	}
	return out, waited
}

// rateLimitedProbe names the latest probe request the application refused
// with HTTP 429 in the run, as "workload/scenario step S (REQUEST)"; "" when
// none was.
func rateLimitedProbe(windows map[string]traffic.Window) string {
	var latest traffic.Sample
	name := ""
	for workload, window := range windows {
		for _, o := range window.Scenarios {
			for _, s := range slices.Concat(o.Samples, o.Confirming) {
				if s.Defect == traffic.DefectRateLimited && s.Status == http.StatusTooManyRequests && (name == "" || s.At.After(latest.At)) {
					latest, name = s, fmt.Sprintf("%s/%s step %s (%s)", workload, o.Scenario.ID, s.Step, s.Request)
				}
			}
		}
	}
	return name
}

// rateLimitAdvice is what to do about a request the application refused with
// HTTP 429 at the probes' scheduled cadence.
func rateLimitAdvice(workload traffic.Workload, scenario string) string {
	return fmt.Sprintf("the application's rate limit refused this request at the probes' cadence (every %s), and while it waits every probe of that target pauses: "+
		"drop that request from the probe (admin, test and token endpoints are often limited per user per minute), "+
		"or sample it less often, then run `onboarding journeys --cadence` again", workload.ScenarioArrival(scenario).Round(time.Second))
}

// growing explains failures that began only after the first half of the run
// at the scheduled cadence and kept coming, as a request-rate or quota limit
// does; "" for failures spread over the run.
func growing(samples, failures []traffic.Sample) string {
	if len(failures) < 2 || len(samples) < 4 {
		return ""
	}
	first, last := samples[0].At, samples[0].At
	for _, s := range samples {
		if s.At.Before(first) {
			first = s.At
		}
		if s.At.After(last) {
			last = s.At
		}
	}
	middle := first.Add(last.Sub(first) / 2)
	onset := failures[0].At
	for _, s := range failures {
		if !s.At.After(middle) {
			return ""
		}
		if s.At.Before(onset) {
			onset = s.At
		}
	}
	return fmt.Sprintf("; failures began only %s into the run at the scheduled cadence and kept coming, as a request-rate or quota limit does: "+
		"find the application's limit and keep the probe under it (fewer requests per iteration, a less limited request, or a longer sampleInterval)", onset.Sub(first).Round(time.Second))
}

// maxMarkedGrowth is how many more probe-marked records a users' list may show
// at the end of a healthy run than at its start: the objects of iterations
// still in flight from two probers.
const maxMarkedGrowth = 2

// markedSpan is the probe-marked record count of the first and the last
// sample that read a users' list, in time order.
func markedSpan(samples []traffic.Sample) (first, last int, listed bool) {
	for _, s := range samples {
		if s.Outcome != traffic.OutcomeOK || s.ExistingRecords == "" {
			continue
		}
		if !listed {
			first, listed = s.ExistingMarked, true
		}
		last = s.ExistingMarked
	}
	return first, last, listed
}

// SoakGreens is how many samples in a row with none failed decide a scenario
// green, so the healthy run can stop before its time is up.
const SoakGreens = 10

// SoakSettled reports whether every scenario of the healthy run so far is
// decided: red (Soaked), or green with at least SoakGreens samples.
func SoakSettled(windows map[string]traffic.Window) bool {
	samples := map[string]int{}
	for name, window := range windows {
		for _, o := range window.Scenarios {
			scheduled, _ := ran(o.Samples)
			samples[name+"/"+o.Scenario.ID] = len(scheduled)
		}
	}
	results := Soaked(windows)
	for _, r := range results {
		if r.Status != Red && samples[r.Subject] < SoakGreens {
			return false
		}
	}
	return len(results) > 0
}

// awaitsSetup reports whether the iteration could not run because SDO's own
// setup (a probe user still being provisioned) was not ready: nothing was
// sent, so it is evidence neither against the probe nor the application.
func awaitsSetup(s traffic.Sample) bool { return s.IdentityWait > 0 }
