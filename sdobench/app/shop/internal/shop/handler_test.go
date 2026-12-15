package shop

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeStore struct {
	orders  map[string]Order
	failing bool
}

func (f *fakeStore) Ping(context.Context) error {
	if f.failing {
		return errors.New("down")
	}
	return nil
}
func (f *fakeStore) Insert(_ context.Context, o Order) error {
	if f.failing {
		return errors.New("down")
	}
	f.orders[o.ID] = o
	return nil
}
func (f *fakeStore) Get(_ context.Context, id string) (Order, error) {
	if f.failing {
		return Order{}, errors.New("down")
	}
	o, ok := f.orders[id]
	if !ok {
		return Order{}, ErrNotFound
	}
	return o, nil
}

type fakeCache struct {
	m    map[string]Order
	fail bool
}

func (c *fakeCache) Get(_ context.Context, id string) (Order, bool, error) {
	if c.fail {
		return Order{}, false, errors.New("redis down")
	}
	o, ok := c.m[id]
	return o, ok, nil
}
func (c *fakeCache) Set(_ context.Context, o Order) error { c.m[o.ID] = o; return nil }

func do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestCreateAndGet(t *testing.T) {
	st := &fakeStore{orders: map[string]Order{}}
	h := (&Server{Store: st, Cache: &fakeCache{m: map[string]Order{}}}).Handler()
	rec := do(h, "POST", "/orders", `{"item":"pen","qty":2}`)
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), `"status":"new"`) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if len(st.orders) != 1 {
		t.Fatal("order not stored")
	}
	for id := range st.orders {
		if len(id) != 16 {
			t.Fatalf("id %q", id)
		}
		if rec := do(h, "GET", "/orders/"+id, ""); rec.Code != 200 {
			t.Fatalf("get: %d", rec.Code)
		}
	}
	if rec := do(h, "GET", "/orders/nope", ""); rec.Code != 404 {
		t.Fatalf("missing: %d", rec.Code)
	}
}

func TestCreateValidationAndStoreFailure(t *testing.T) {
	st := &fakeStore{orders: map[string]Order{}}
	h := (&Server{Store: st}).Handler()
	if rec := do(h, "POST", "/orders", `{"item":"","qty":1}`); rec.Code != 400 {
		t.Fatalf("validation: %d", rec.Code)
	}
	st.failing = true
	if rec := do(h, "POST", "/orders", `{"item":"pen","qty":1}`); rec.Code != 503 {
		t.Fatalf("store down must not return 201, got %d", rec.Code)
	}
	if rec := do(h, "GET", "/readyz", ""); rec.Code != 503 {
		t.Fatalf("readyz: %d", rec.Code)
	}
	if rec := do(h, "GET", "/healthz", ""); rec.Code != 200 {
		t.Fatalf("healthz: %d", rec.Code)
	}
}

func TestRedisFailureFallsBackAndNewIsNotCached(t *testing.T) {
	st := &fakeStore{orders: map[string]Order{"a": {ID: "a", Item: "x", Qty: 1, Status: "new"}}}
	c := &fakeCache{m: map[string]Order{}}
	h := (&Server{Store: st, Cache: c}).Handler()
	do(h, "GET", "/orders/a", "")
	if len(c.m) != 0 {
		t.Fatal("new orders must not be cached")
	}
	st.orders["a"] = Order{ID: "a", Item: "x", Qty: 1, Status: "shipped"}
	if rec := do(h, "GET", "/orders/a", ""); !strings.Contains(rec.Body.String(), "shipped") {
		t.Fatalf("stale: %s", rec.Body)
	}
	if len(c.m) != 1 {
		t.Fatal("shipped order should be cached")
	}
	c.fail = true
	if rec := do(h, "GET", "/orders/a", ""); rec.Code != 200 {
		t.Fatalf("redis failure must fall back: %d", rec.Code)
	}
}
