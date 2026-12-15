package checker

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// switchServer mimics a Service whose selector changed: connections that were
// open before the switch keep working, new connections are refused with 503.
func switchServer(t *testing.T) (url string, doSwitch func()) {
	t.Helper()
	var mu sync.Mutex
	old := map[string]bool{}
	var switched atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		known := old[r.RemoteAddr]
		mu.Unlock()
		if switched.Load() && !known {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if s == http.StateNew && !switched.Load() {
			mu.Lock()
			old[c.RemoteAddr().String()] = true
			mu.Unlock()
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.URL, func() { switched.Store(true) }
}

func failures(t *testing.T, c *Clients, url string, n int) int {
	t.Helper()
	bad := 0
	for i := 0; i < n; i++ {
		resp, err := c.Pick().Get(url)
		if err != nil || resp.StatusCode != http.StatusOK {
			bad++
		}
		if resp != nil {
			resp.Body.Close()
		}
	}
	return bad
}

func TestFreshConnectionsSeeFaultsKeepAliveHides(t *testing.T) {
	url, doSwitch := switchServer(t)

	// Without fresh connections the switch is invisible: the kept-alive connection still works.
	keep, def := NewClients(-1), NewClients(0)
	for _, c := range []*Clients{keep, def} {
		if got := failures(t, c, url, 30); got != 0 {
			t.Fatalf("before switch: %d failures", got)
		}
	}
	doSwitch()
	if got := failures(t, keep, url, 100); got != 0 {
		t.Fatalf("keep-alive only: %d failures after switch, want 0 (the fault is hidden)", got)
	}

	// With the default share, about one request in five opens a new connection and fails.
	got := failures(t, def, url, 300)
	if got < 20 || got > 120 {
		t.Fatalf("default share: %d of 300 failed, want about 60", got)
	}

	// With share 1 every request is fresh.
	if got := failures(t, NewClients(1), url, 20); got != 20 {
		t.Fatalf("share 1: %d of 20 failed", got)
	}
}

func TestNewClientsShareBounds(t *testing.T) {
	if c := NewClients(0); c.share != DefaultFreshShare {
		t.Fatalf("default share %v", c.share)
	}
	if c := NewClients(-1); c.share != 0 {
		t.Fatalf("off share %v", c.share)
	}
	if _, err := New(Config{BaseURL: "http://127.0.0.1:1", FreshShare: 1.5}); err == nil {
		t.Fatal("FreshShare above 1 accepted")
	}
}
