package requestmetrics_test

import (
	"context"
	"testing"
	"time"

	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/metrics"
	"sdo.dev/operator/sdk/requestmetrics"
	"sdo.dev/operator/sdk/sdktest"
	sdotraffic "sdo.dev/operator/sdk/traffic"
)

// Some applications label the route with its method, as Grape endpoint labels
// do: "GET /api/:version/projects/:id/repository/files/:file_path".
const (
	methodFileRoute = "GET /api/:version/projects/:id/repository/files/:file_path"
	methodWebRoute  = "GET /api/:version/projects/:id"
	fileErrorsKey   = "request-metrics\x00requestmetrics/errors/read-file"
)

func methodRouteDetector() sdk.Detector {
	return requestmetrics.NewDetector(requestmetrics.Config{
		Spec:    sdk.DetectorSpec{ID: "request-metrics"},
		Entries: []requestmetrics.Entry{entry()},
		Operations: []requestmetrics.Operation{
			{ID: "read-file", Service: "web", Route: methodFileRoute, Method: "GET"},
			{ID: "project-show", Service: "web", Route: methodWebRoute, Method: "GET"},
		},
		Rule: requestmetrics.DefaultRule(),
	})
}

// probeOnlyMethodRoute is five minutes of a method-labelled route only SDO's
// prober calls, held by the open incident: 25 requests every 30 s window, 2 of
// them the 404s a probe expects when it reads a file it just deleted. The
// application's increase() extrapolates, so it counts 2.4 of them, which
// rounds to the "2 client errors" an operator reads. extra adds users' 404s to
// every window.
func probeOnlyMethodRoute(extra float64) sdktest.Snapshot {
	recent := []metrics.Series{
		series(methodFileRoute, "200", steady(22.6, 60)...),
		series(methodFileRoute, "404", steady(2.4+extra, 60)...),
		series(methodWebRoute, "200", steady(40, 60)...),
	}
	baseline := []metrics.Series{instant(methodFileRoute, "200", 300), instant(methodFileRoute, "403", 120), instant(methodWebRoute, "200", 400)}
	s := snapshot(recent, baseline, []metrics.Series{series(methodFileRoute, "200", 1)})
	s.HeldKeys = []string{fileErrorsKey}
	var sent []sdotraffic.SentRequest
	for i := 0; i < 300; i++ {
		status := 200
		if i%25 == 12 || i%25 == 24 {
			status = 404
		}
		sent = append(sent, sdotraffic.SentRequest{Service: "web", Method: "GET",
			Path: "/api/v4/projects/7/repository/files/sdoprobe-20261130t041959-326665.txt", Status: status,
			At: t0.Add(-30*time.Second + time.Duration(i)*1200*time.Millisecond)})
	}
	s.Traffic = map[string]sdotraffic.Window{"probe-call": {Sent: sent}}
	return s
}

func detectMethodRoute(t *testing.T, s sdktest.Snapshot) []sdk.Finding {
	t.Helper()
	got, err := methodRouteDetector().Detect(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// SDO's own requests are subtracted on a route labelled with its method too:
// the 2 of 25 client errors its own probe answers are not users' failures, so
// the held finding clears once users stop failing. Before, a method-prefixed
// route matched none of SDO's requests and the probe's expected 404s held a
// recovered incident open ("newest 30s window: 25 requests, 0 server and 2
// client errors").
func TestHeldFindingOnAMethodLabelledProbeOnlyRouteClears(t *testing.T) {
	if got := detectMethodRoute(t, probeOnlyMethodRoute(0)); len(got) != 0 {
		t.Fatalf("SDO's own probe 404s on a method-labelled route held the incident: %+v", got)
	}
}

// Users' failures beside SDO's own still hold it.
func TestHeldFindingOnAMethodLabelledRouteStaysWhileUsersFail(t *testing.T) {
	if got := detectMethodRoute(t, probeOnlyMethodRoute(6)); len(got) != 1 {
		t.Fatalf("six users' 404s per window beside SDO's requests cleared the held finding: %+v", got)
	}
}

// The method in a route label is part of the route: SDO's requests with
// another method are not subtracted from it, also for an operation that
// declares no method of its own.
func TestOwnRequestsOfAnotherMethodAreNotSubtractedFromAMethodLabelledRoute(t *testing.T) {
	s := probeOnlyMethodRoute(0)
	window := s.Traffic["probe-call"]
	for i := range window.Sent {
		window.Sent[i].Method = "PUT"
	}
	s.Traffic["probe-call"] = window
	d := requestmetrics.NewDetector(requestmetrics.Config{
		Spec:       sdk.DetectorSpec{ID: "request-metrics"},
		Entries:    []requestmetrics.Entry{entry()},
		Operations: []requestmetrics.Operation{{ID: "read-file", Service: "web", Route: methodFileRoute}},
		Rule:       requestmetrics.DefaultRule(),
	})
	if got := detectWith(t, d, s); len(got) != 1 {
		t.Fatalf("SDO's PUTs were subtracted from a GET route: %+v", got)
	}
}
