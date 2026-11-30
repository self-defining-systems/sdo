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

// A synthetic method-labelled item route that users never call while the
// incident is open: only SDO's three probe identities read, delete and read
// again, so about one in four of its GETs is the 404 a read after a delete
// expects.
const (
	quietItemRoute = "GET /api/:version/projects/:id/items/:item_iid"
	quietItemKey   = "request-metrics\x00requestmetrics/errors/read-item"
)

func quietItemDetector() sdk.Detector {
	return requestmetrics.NewDetector(requestmetrics.Config{
		Spec:       sdk.DetectorSpec{ID: "request-metrics"},
		Entries:    []requestmetrics.Entry{entry()},
		Operations: []requestmetrics.Operation{{ID: "read-item", Service: "web", Route: quietItemRoute, Method: "GET"}},
		Rule:       requestmetrics.DefaultRule(),
	})
}

// quietItemRoute is five minutes in which users make no request on the route
// and SDO's probes make a few: 4 GETs every 30 s window, 1 of them a 404,
// counted by the application with increase()'s extrapolation (alternating
// 4.4/3.6 with 1.1/0.9 404s). Its six hours of history are probe traffic too,
// so its typical shares are no server errors and a 12% client-error share,
// which the probe's 25% of 404s exceeds. users adds users' GETs per window,
// usersFailed of them answered 500.
func quietItemSnapshot(users, usersFailed float64) sdktest.Snapshot {
	ok, notFound, failed := make([]float64, 60), make([]float64, 60), make([]float64, 60)
	for i := range ok {
		total, client := 4.4, 1.1
		if i%2 == 0 {
			total, client = 3.6, 0.9
		}
		ok[i], notFound[i], failed[i] = total-client+users-usersFailed, client, usersFailed
	}
	recent := []metrics.Series{series(quietItemRoute, "200", ok...), series(quietItemRoute, "404", notFound...)}
	if usersFailed > 0 {
		recent = append(recent, series(quietItemRoute, "500", failed...))
	}
	history := []metrics.Series{series(quietItemRoute, "200", steady(88, 36)...), series(quietItemRoute, "404", steady(12, 36)...)}
	s := snapshot(recent, history, []metrics.Series{series(quietItemRoute, "200", 1)})
	s.HeldKeys = []string{quietItemKey}
	var sent []sdotraffic.SentRequest
	for i := 0; i < 48; i++ {
		status := 200
		if i%4 == 3 {
			status = 404
			sent = append(sent, sdotraffic.SentRequest{Service: "web", Method: "DELETE", Path: "/api/v4/projects/4/items/757", Status: 204,
				At: t0.Add(-30*time.Second + time.Duration(i)*7500*time.Millisecond - time.Second)})
		}
		sent = append(sent, sdotraffic.SentRequest{Service: "web", Method: "GET", Path: "/api/v4/projects/4/items/757", Status: status,
			At: t0.Add(-30*time.Second + time.Duration(i)*7500*time.Millisecond)})
	}
	s.Traffic = map[string]sdotraffic.Window{"probe-call": {Sent: sent}}
	return s
}

func detectQuietItem(t *testing.T, s sdktest.Snapshot) []sdk.Finding {
	t.Helper()
	got, err := quietItemDetector().Detect(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Recovered for a request-metrics alert is about users' requests. When users
// send none on the route, the alert has nothing to stand on: it clears, and the
// incident's user tests on the same operation decide recovery. SDO's own probe
// requests are never evidence for or against it, however few users there are
// and however its history was made. Before, the probe's own expected 404s on a
// method-labelled route were read as users' client errors above the route's
// typical share, so "recovery is not confirmed" held a recovered incident open
// for as long as the controller ran, and nothing was learned.
func TestHeldFindingClearsWhenUsersSendNoRequestsOnTheRoute(t *testing.T) {
	if got := detectQuietItem(t, quietItemSnapshot(0, 0)); len(got) != 0 {
		t.Fatalf("a route with no users' requests held its incident on SDO's own probe traffic: %+v", got)
	}
}

// Users' requests that still fail keep it held, however few.
func TestHeldFindingOnAQuietRouteStaysWhileUsersFail(t *testing.T) {
	if got := detectQuietItem(t, quietItemSnapshot(3, 3)); len(got) != 1 {
		t.Fatalf("three users' 500s per window cleared the held finding: %+v", got)
	}
}
