package journey

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// bookingApp books rooms the way the hotel-reservation pack's app does: a
// booking of n rooms of a cell succeeds while the booked count plus n fits the
// capacity, and the capacity comes from a cache that a fault can poison (read
// as 0 rooms: every booking is refused, "Already reserved", status 200). The
// app has no read API, so the pack reads a booking back by asking for the
// whole cell: a refusal proves the booking took a room, and a booking that
// was never made lets that readback succeed and take the rooms itself.
type bookingApp struct {
	mu       sync.Mutex
	booked   map[string]int
	poisoned atomic.Bool
}

const bookingCap = 10

func (a *bookingApp) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cell := r.URL.Query().Get("cell")
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		capacity := bookingCap
		if a.poisoned.Load() {
			capacity = 0
		}
		a.mu.Lock()
		ok := a.booked[cell]+n <= capacity
		if ok {
			a.booked[cell] += n
		}
		a.mu.Unlock()
		if ok {
			fmt.Fprint(w, "Reserve successfully!")
			return
		}
		fmt.Fprint(w, "Failed. Already reserved.")
	})
}

var bookingSpec = fmt.Sprintf(`
rate: 200
readback_share: 0.5
journeys:
  - name: book
    weight: 1
    write: true
    vars: {cell: "{{uuid}}"}
    request: {method: GET, path: "/book?cell={{cell}}&n=1"}
    expect: {status: [200], body_contains: ["Reserve successfully!"]}
    readback:
      request: {method: GET, path: "/book?cell={{cell}}&n=%d"}
      expect: {status: [200], body_contains: ["Already reserved"]}
`, bookingCap)

// A write the app refused (a wrong answer while a fault was live) was never
// acknowledged: it counts once, as a wrong answer in its second, and is not
// read back. Before, its readback (ask for the whole cell) succeeded once the
// fault was undone and every such write made one later second bad: minutes of
// sporadic wrong answers after a complete undo, blamed on whatever ran then.
func TestRefusedWritesAreNotReadBackAfterTheFault(t *testing.T) {
	app := &bookingApp{booked: map[string]int{}}
	srv := httptest.NewServer(app.handler())
	defer srv.Close()
	spec, err := ParseSpec([]byte(bookingSpec))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(spec, Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	t0 := runPhases(t, c, 5*time.Second, map[time.Duration]func(){
		1 * time.Second: func() { app.poisoned.Store(true) },
		2 * time.Second: func() { app.poisoned.Store(false) },
	})
	sec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	check := func(when string) {
		t.Helper()
		r := c.Results()
		wrongDuring := 0
		for _, b := range bucketsIn(r, sec(1), sec(2)) {
			wrongDuring += b.Wrong
		}
		if wrongDuring == 0 {
			t.Fatalf("%s: the poisoned capacity refused no booking", when)
		}
		// Requests started in the second the fault ended may straddle it.
		for _, b := range bucketsIn(r, sec(3), sec(5)) {
			if b.Bad() || b.Lost > 0 || b.Stale > 0 {
				t.Errorf("%s: second after the undo is not clean: %+v", when, b)
			}
		}
	}
	check("live")
	if v := c.Verify(context.Background()); v.Missing+v.Wrong != 0 {
		t.Errorf("verify blames writes: %+v", v)
	}
	check("after verify")
	for _, w := range c.Writes() {
		if w.ConfirmedAt.After(sec(1).Add(200*time.Millisecond)) && w.ConfirmedAt.Before(sec(2).Add(-200*time.Millisecond)) {
			t.Fatalf("a booking refused while the fault was live is in the ledger: %+v", w)
		}
	}
}

// A ledger saved by an older sdobench may hold writes answered wrong; they are
// not loaded, so they are not read back on the next span either.
func TestLoadLedgerSkipsWritesAnsweredWrong(t *testing.T) {
	spec, err := ParseSpec([]byte(bookingSpec))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(spec, Config{BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	data := `{"version":1,"count":2,"entries":[
{"journey":"book","id":"/book?cell=a&n=10","confirmed_at":"2026-01-01T00:00:00Z","vars":{"cell":"a"},"sec":1,"write_ok":true},
{"journey":"book","id":"/book?cell=b&n=10","confirmed_at":"2026-01-01T00:00:01Z","vars":{"cell":"b"},"sec":2,"write_ok":false}]}`
	n, err := c.LoadLedger([]byte(data))
	if err != nil || n != 1 {
		t.Fatalf("loaded %d (%v), want 1", n, err)
	}
	saved, err := c.SaveLedger()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := LedgerCount(saved); got != 1 {
		t.Fatalf("saved %d writes, want 1", got)
	}
}
