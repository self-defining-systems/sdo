package requestmetrics_test

import (
	"strings"
	"testing"
	"time"

	"sdo.dev/operator/sdk/metrics"
	"sdo.dev/operator/sdk/sdktest"
	sdotraffic "sdo.dev/operator/sdk/traffic"
)

// probeOnlyRoute is five minutes of a route only SDO's prober calls: one
// request every 1.25 s, every eighth a routine 404, so 24 requests (3 of them
// 404) in every 30 s window. The application counts them with Prometheus'
// increase(), which extrapolates over the window, so its counts alternate
// around SDO's exact ones (26.4 and 21.6, with 3.6 and 2.4 404s) and never
// equal them. extraClient adds users' 404s to every window.
func probeOnlyRoute(extraClient float64) sdktest.Snapshot {
	ok, notFound := make([]float64, 60), make([]float64, 60)
	for i := range ok {
		total, client := 26.4, 3.6
		if i%2 == 0 {
			total, client = 21.6, 2.4
		}
		ok[i], notFound[i] = total-client, client+extraClient
	}
	recent := []metrics.Series{series(pkgRoute, "200", ok...), series(pkgRoute, "404", notFound...), series(webRoute, "200", steady(40, 60)...)}
	s := snapshot(recent, outageBaseline(), presence())
	s.HeldKeys = []string{pkgErrorsKey}
	var sent []sdotraffic.SentRequest
	for i := 0; i < 260; i++ {
		status := 200
		if i%8 == 7 {
			status = 404
		}
		sent = append(sent, sdotraffic.SentRequest{Service: "web", Method: "GET",
			Path: "/api/v4/projects/7/packages/generic/sdoprobe/1.0.0/sdoprobe-x.txt", Status: status,
			At: t0.Add(-30*time.Second + time.Duration(i)*1250*time.Millisecond)})
	}
	s.Traffic = map[string]sdotraffic.Window{"probe-call": {Sent: sent}}
	return s
}

// A held finding on a route only SDO's prober calls recovers once users stop
// failing: what the application counted beyond SDO's own requests within the
// window's extrapolation is not users' traffic, so the route is quiet and its
// user tests vouch for it. Before, the residue of extrapolation was never
// zero, never enough to confirm recovery, and read as routine 404s far above
// the fixed allowance, so the incident it held stayed open for as long as the
// route had no typical history.
func TestHeldFindingOnAProbeOnlyRouteClearsDespiteExtrapolatedCounts(t *testing.T) {
	if got := detect(t, probeOnlyRoute(0)); len(got) != 0 {
		t.Fatalf("extrapolation residue of SDO's own requests held the incident: %+v", got)
	}
}

// Users' failures beyond that residue still hold it.
func TestHeldFindingOnAProbeOnlyRouteStaysWhileUsersFail(t *testing.T) {
	if got := detect(t, probeOnlyRoute(6)); len(got) != 1 {
		t.Fatalf("six users' 404s per window beside SDO's requests cleared the held finding: %+v", got)
	}
}

// A held finding whose recovery is not confirmed says so; it never reports a
// made-up "0 of 0 requests failed" as if that were what the route answered.
func TestHeldUnconfirmedFindingNamesUnconfirmedRecoveryNotZeroRequests(t *testing.T) {
	got := detect(t, heldSnapshot(routineClientErrors(2), pkgErrorsKey))
	if len(got) != 1 {
		t.Fatalf("findings = %+v", got)
	}
	f := got[0]
	if strings.Contains(f.Summary, "0 of 0") || strings.Contains(f.Evidence, "0 failed of 0") {
		t.Fatalf("held finding reports zero requests: %q / %q", f.Summary, f.Evidence)
	}
	if !strings.Contains(f.Summary, "recovery not confirmed") {
		t.Fatalf("summary does not say recovery is unconfirmed: %q", f.Summary)
	}
}
