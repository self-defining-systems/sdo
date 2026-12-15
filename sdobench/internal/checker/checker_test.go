package checker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeOrder struct {
	Item  string
	Qty   int
	Reads int
}

// fakeShop is an in-memory shop with fault knobs.
type fakeShop struct {
	mu        sync.Mutex
	orders    map[string]*fakeOrder
	next      int
	Fail500   bool          // every request returns 500
	FailFirst int           // first N GETs return 500
	Latency   time.Duration // added to every request
	Drop      bool          // reads of any order return 404
	WrongQty  bool          // reads return qty+1
	Backwards bool          // reads alternate shipped/new after the first
	Create200 bool          // POST returns 200 instead of 201
}

func newShop() (*fakeShop, *httptest.Server) {
	f := &fakeShop{orders: map[string]*fakeOrder{}}
	return f, httptest.NewServer(f)
}

func (f *fakeShop) set(fn func(*fakeShop)) { f.mu.Lock(); fn(f); f.mu.Unlock() }

func (f *fakeShop) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	lat, fail := f.Latency, f.Fail500
	if r.Method == http.MethodGet && f.FailFirst > 0 {
		f.FailFirst--
		fail = true
	}
	f.mu.Unlock()
	if lat > 0 {
		time.Sleep(lat)
	}
	if fail {
		http.Error(w, "boom", 500)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/orders":
		var in struct {
			Item string `json:"item"`
			Qty  int    `json:"qty"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(w, "bad", 400)
			return
		}
		f.next++
		id := fmt.Sprintf("o%d", f.next)
		f.orders[id] = &fakeOrder{Item: in.Item, Qty: in.Qty}
		code := 201
		if f.Create200 {
			code = 200
		}
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]any{"id": id, "item": in.Item, "qty": in.Qty, "status": "new"})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/orders/"):
		o := f.orders[strings.TrimPrefix(r.URL.Path, "/orders/")]
		if o == nil || f.Drop {
			http.NotFound(w, r)
			return
		}
		o.Reads++
		status := "new"
		if o.Reads > 1 {
			status = "shipped"
			if f.Backwards && o.Reads%2 == 1 {
				status = "new"
			}
		}
		qty := o.Qty
		if f.WrongQty {
			qty++
		}
		json.NewEncoder(w).Encode(map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/orders/"), "item": o.Item, "qty": qty, "status": status})
	default:
		http.NotFound(w, r)
	}
}

func runFor(t *testing.T, cfg Config, d time.Duration) *Checker {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewValidates(t *testing.T) {
	for _, cfg := range []Config{
		{BaseURL: "http://x", Rate: -1},
		{BaseURL: "http://x", SlowThreshold: -1},
		{BaseURL: "http://x", RequestTimeout: -1},
		{BaseURL: ""},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("New(%+v) should fail", cfg)
		}
	}
	c, err := New(Config{BaseURL: "http://x"})
	if err != nil || c.cfg.Rate != 20 || c.cfg.SlowThreshold != 500*time.Millisecond || c.cfg.RequestTimeout != 3*time.Second {
		t.Errorf("defaults: %+v %v", c.cfg, err)
	}
}

func TestHealthyAllOK(t *testing.T) {
	_, srv := newShop()
	defer srv.Close()
	c := runFor(t, Config{BaseURL: srv.URL, Rate: 50}, time.Second)
	r := c.Results()
	n := r.OK + r.Failed + r.Wrong
	if r.Failed != 0 || r.Wrong != 0 || r.Slow != 0 {
		t.Errorf("unexpected %+v", r)
	}
	if n < 30 || n > 60 {
		t.Errorf("rate not honored: %d requests in 1s at 50/s", n)
	}
	if len(r.Confirmed) == 0 || len(r.Confirmed) >= n {
		t.Errorf("expected a mix of creates and reads: confirmed=%d total=%d", len(r.Confirmed), n)
	}
	if len(r.Buckets) == 0 || r.Buckets[0].Start != r.Buckets[0].Start.Truncate(time.Second) {
		t.Errorf("buckets not second aligned: %v", r.Buckets)
	}
	if v := c.Verify(context.Background()); v.Checked != len(r.Confirmed) || v.Missing+v.Wrong+v.Unreachable != 0 {
		t.Errorf("verify: %+v", v)
	}
}

func TestRateHonoredWithSlowServer(t *testing.T) {
	f, srv := newShop()
	defer srv.Close()
	f.set(func(f *fakeShop) { f.Latency = 300 * time.Millisecond })
	c := runFor(t, Config{BaseURL: srv.URL, Rate: 40, SlowThreshold: 100 * time.Millisecond}, time.Second)
	r := c.Results()
	if n := r.OK + r.Failed + r.Wrong; n < 28 {
		t.Errorf("slow responses reduced attempted rate: %d", n)
	}
	if r.Slow == 0 {
		t.Error("expected Slow > 0")
	}
}

func TestSlowIsStillOK(t *testing.T) {
	f, srv := newShop()
	defer srv.Close()
	f.set(func(f *fakeShop) { f.Latency = 60 * time.Millisecond })
	r := runFor(t, Config{BaseURL: srv.URL, Rate: 30, SlowThreshold: 20 * time.Millisecond}, 700*time.Millisecond).Results()
	if r.Slow == 0 || r.OK == 0 || r.Failed != 0 || r.Wrong != 0 {
		t.Errorf("%+v", r)
	}
}

func TestServerErrorsFailed(t *testing.T) {
	f, srv := newShop()
	defer srv.Close()
	f.set(func(f *fakeShop) { f.Fail500 = true })
	c := runFor(t, Config{BaseURL: srv.URL, Rate: 40}, 500*time.Millisecond)
	r := c.Results()
	if r.Failed == 0 || r.OK != 0 || r.Wrong != 0 || len(r.Confirmed) != 0 {
		t.Errorf("%+v", r)
	}
}

func TestTimeoutFailed(t *testing.T) {
	f, srv := newShop()
	defer srv.Close()
	f.set(func(f *fakeShop) { f.Latency = 300 * time.Millisecond })
	r := runFor(t, Config{BaseURL: srv.URL, Rate: 20, RequestTimeout: 50 * time.Millisecond}, 500*time.Millisecond).Results()
	if r.Failed == 0 || r.OK != 0 {
		t.Errorf("%+v", r)
	}
}

func TestConnectionRefusedFailed(t *testing.T) {
	_, srv := newShop()
	url := srv.URL
	srv.Close()
	r := runFor(t, Config{BaseURL: url, Rate: 20}, 300*time.Millisecond).Results()
	if r.Failed == 0 || r.OK != 0 {
		t.Errorf("%+v", r)
	}
}

func TestWrongBodiesAndStatusBackwards(t *testing.T) {
	for name, knob := range map[string]func(*fakeShop){
		"qty":       func(f *fakeShop) { f.WrongQty = true },
		"backwards": func(f *fakeShop) { f.Backwards = true },
		"create200": func(f *fakeShop) { f.Create200 = true },
	} {
		t.Run(name, func(t *testing.T) {
			f, srv := newShop()
			defer srv.Close()
			f.set(knob)
			c := runFor(t, Config{BaseURL: srv.URL, Rate: 80}, 400*time.Millisecond)
			if name == "backwards" {
				// Random traffic rarely reads one order three times (new, shipped,
				// new again), so drive that sequence directly.
				c, _ = New(Config{BaseURL: srv.URL})
				c.doCreate()
				for i := 0; i < 3; i++ {
					c.doRead(c.pick())
				}
			}
			r := c.Results()
			if r.Wrong == 0 || r.Failed != 0 {
				t.Errorf("%+v", r)
			}
			if s := Impact(r.Buckets, time.Time{}, time.Now().Add(time.Hour)); s.BadSeconds == 0 {
				t.Errorf("wrong must make a bad second: %+v", s)
			}
		})
	}
}

// seed runs healthy traffic until some orders are confirmed.
func seed(t *testing.T, f *fakeShop, srv *httptest.Server) *Checker {
	t.Helper()
	c := runFor(t, Config{BaseURL: srv.URL, Rate: 60}, 500*time.Millisecond)
	if len(c.Results().Confirmed) < 5 {
		t.Fatalf("too few confirmed: %d", len(c.Results().Confirmed))
	}
	return c
}

func TestVerifyMissing(t *testing.T) {
	f, srv := newShop()
	defer srv.Close()
	c := seed(t, f, srv)
	f.set(func(f *fakeShop) { f.Drop = true })
	v := c.Verify(context.Background())
	if v.Missing != v.Checked || v.Checked == 0 || len(v.Details) == 0 || len(v.Details) > 20 {
		t.Errorf("%+v", v)
	}
}

func TestVerifyWrong(t *testing.T) {
	f, srv := newShop()
	defer srv.Close()
	c := seed(t, f, srv)
	f.set(func(f *fakeShop) { f.WrongQty = true })
	v := c.Verify(context.Background())
	if v.Wrong != v.Checked || v.Missing != 0 {
		t.Errorf("%+v", v)
	}
}

func TestVerifyRetriesThenUnreachable(t *testing.T) {
	f, srv := newShop()
	defer srv.Close()
	c := seed(t, f, srv)
	n := len(c.Results().Confirmed)
	// A few transient errors are absorbed by retries.
	f.set(func(f *fakeShop) { f.FailFirst = 2 })
	if v := c.Verify(context.Background()); v.Unreachable != 0 || v.Checked != n {
		t.Errorf("transient: %+v", v)
	}
	f.set(func(f *fakeShop) { f.Fail500 = true })
	if v := c.Verify(context.Background()); v.Unreachable != n {
		t.Errorf("persistent: %+v", v)
	}
}

func TestResultsConcurrentWithRun(t *testing.T) {
	_, srv := newShop()
	defer srv.Close()
	c, _ := New(Config{BaseURL: srv.URL, Rate: 100})
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	for {
		select {
		case <-done:
			return
		default:
			r := c.Results()
			_ = r.Buckets
			_ = Impact(r.Buckets, time.Time{}, time.Now())
		}
	}
}

func TestImpact(t *testing.T) {
	t0 := time.Unix(1000, 0)
	bs := []Bucket{
		{Start: t0, OK: 20},
		{Start: t0.Add(time.Second), OK: 18, Failed: 2, Slow: 1}, // 10%: bad
		{Start: t0.Add(2 * time.Second), OK: 99, Failed: 1},      // 1%: fine
		{Start: t0.Add(3 * time.Second), OK: 19, Wrong: 1},       // bad
		{Start: t0.Add(4 * time.Second), OK: 20},                 // outside window
	}
	s := Impact(bs, t0, t0.Add(4*time.Second))
	if s.Requests != 160 || s.Failed != 3 || s.Wrong != 1 || s.Slow != 1 || s.BadSeconds != 2 || s.Seconds != 4 {
		t.Errorf("%+v", s)
	}
	if s.ErrorRate != 4.0/160 {
		t.Errorf("rate %v", s.ErrorRate)
	}
}
