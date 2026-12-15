package checker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxInFlight = 64

// Config configures a Checker. Zero values get defaults.
type Config struct {
	BaseURL        string
	Rate           float64 // total requests per second
	SlowThreshold  time.Duration
	RequestTimeout time.Duration
	// FreshShare is the share of requests (0..1) sent on a new connection with
	// no keep-alive, so faults that only affect new connections are seen.
	// 0 means 20%; a negative value turns it off.
	FreshShare float64
}

// Order is an order the shop confirmed (POST returned 201 with an id).
type Order struct {
	ID          string
	Item        string
	Qty         int
	ConfirmedAt time.Time
}

// Bucket counts requests started in the one-second window beginning at Start.
// OK+Failed+Wrong+Lost is the number of requests; Slow is a flag that overlaps
// them (any request, including failures, slower than SlowThreshold).
//
// Lost and Stale come from the ledger of confirmed writes (journey.Checker).
// Lost counts writes acknowledged in this second that were later found missing
// or wrong: a silent wrong answer, the user was told the write worked. Stale
// counts readbacks in this second of such a lost write: evidence of harm done
// when the write was made, not of the app's health now, so a stale readback
// is not a request of this second (not in Total, never bad).
//
// Unsettled counts readbacks in this second that found their write missing or
// wrong while the write's verdict is still open (it looks lost, the verify has
// not re-read it): stale if the write is lost, a failed or wrong request of
// this second if it is not. A second with one is not known to be good yet.
type Bucket struct {
	Start  time.Time
	OK     int
	Failed int
	Wrong  int
	Lost   int `json:",omitempty"`
	Stale  int `json:",omitempty"`
	// Unsettled readbacks are counted in Stale too.
	Unsettled int `json:",omitempty"`
	Slow      int
}

// Total is the number of requests in the bucket (stale readbacks left out).
func (b Bucket) Total() int { return b.OK + b.Failed + b.Wrong + b.Lost }

// Bad reports a bad second: more than 5% of requests failed, or any answer was
// wrong (a lost write is a wrong answer).
func (b Bucket) Bad() bool {
	n := b.Total()
	return n > 0 && (b.Wrong > 0 || b.Lost > 0 || float64(b.Failed+b.Wrong+b.Lost)/float64(n) > 0.05)
}

// Results is a snapshot of what the checker has seen so far.
type Results struct {
	Buckets   []Bucket // contiguous, one per second, empty seconds included
	OK        int
	Failed    int
	Wrong     int
	Lost      int // writes acknowledged and later found lost (Bucket.Lost)
	Stale     int // readbacks of lost writes (Bucket.Stale)
	Slow      int
	Confirmed []Order
}

// Outcomes of the end-of-run re-read of one confirmed write (Write.Outcome).
const (
	OutcomeOK          = "ok"
	OutcomeMissing     = "missing"
	OutcomeWrong       = "wrong"
	OutcomeUnreachable = "unreachable"
)

// Write is one confirmed write: when the app acknowledged it and what the
// end-of-run re-read found ("" when it was not re-read).
type Write struct {
	ConfirmedAt time.Time
	Outcome     string
}

// Lost reports whether the re-read found the write missing or changed.
func (w Write) Lost() bool { return w.Outcome == OutcomeMissing || w.Outcome == OutcomeWrong }

// VerifyResult is the outcome of re-reading every confirmed order.
type VerifyResult struct {
	Checked     int
	Missing     int // 404 for a confirmed order: data loss
	Wrong       int // body differs from what was confirmed
	Unreachable int // still failing after retries
	Details     []string
}

type class int

const (
	clsOK class = iota
	clsFailed
	clsWrong
)

type orderState struct {
	Order
	rank int // highest status rank observed (new=0, shipped=1)
}

// Checker generates traffic and records results.
type Checker struct {
	cfg     Config
	clients *Clients
	base    string

	mu      sync.Mutex
	buckets map[int64]*Bucket
	totals  Bucket
	orders  map[string]*orderState
	list    []string // confirmed ids, for random pick
}

// New validates cfg, applies defaults and returns a Checker.
func New(cfg Config) (*Checker, error) {
	if cfg.Rate < 0 || cfg.SlowThreshold < 0 || cfg.RequestTimeout < 0 {
		return nil, errors.New("checker: Rate, SlowThreshold and RequestTimeout must not be negative")
	}
	if cfg.Rate == 0 {
		cfg.Rate = 20
	}
	if cfg.SlowThreshold == 0 {
		cfg.SlowThreshold = 500 * time.Millisecond
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 3 * time.Second
	}
	if cfg.FreshShare > 1 {
		return nil, errors.New("checker: FreshShare must be at most 1")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("checker: invalid BaseURL %q", cfg.BaseURL)
	}
	return &Checker{
		cfg:     cfg,
		base:    strings.TrimRight(cfg.BaseURL, "/"),
		clients: NewClients(cfg.FreshShare),
		buckets: map[int64]*Bucket{},
		orders:  map[string]*orderState{},
	}, nil
}

var items = []string{"widget", "gadget", "gizmo", "doohickey", "sprocket"}

// Run issues requests at the configured rate until ctx is done, then waits for
// in-flight requests (bounded by RequestTimeout) and returns nil. Requests are
// not cancelled by ctx, so shutdown does not produce phantom failures. If
// maxInFlight requests are already outstanding, the attempt is recorded as
// Failed (the client could not even send it).
func (c *Checker) Run(ctx context.Context) error {
	interval := time.Duration(float64(time.Second) / c.cfg.Rate)
	if interval <= 0 {
		interval = time.Nanosecond
	}
	sem := make(chan struct{}, maxInFlight)
	var wg sync.WaitGroup
	start := time.Now()
	for n := int64(0); ; n++ {
		next := start.Add(time.Duration(n) * interval)
		if d := time.Until(next); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				wg.Wait()
				return nil
			case <-t.C:
			}
		} else if ctx.Err() != nil {
			wg.Wait()
			return nil
		}
		select {
		case sem <- struct{}{}:
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				c.one()
			}()
		default:
			c.record(time.Now(), clsFailed, 0)
		}
	}
}

func (c *Checker) one() {
	if id := c.pick(); id != "" && rand.IntN(2) == 0 {
		c.doRead(id)
		return
	}
	c.doCreate()
}

func (c *Checker) pick() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.list) == 0 {
		return ""
	}
	return c.list[rand.IntN(len(c.list))]
}

type orderBody struct {
	ID     string `json:"id"`
	Item   string `json:"item"`
	Qty    int    `json:"qty"`
	Status string `json:"status"`
}

func rankOf(s string) int {
	switch s {
	case "new":
		return 0
	case "shipped":
		return 1
	}
	return -1
}

func (c *Checker) doCreate() {
	item, qty := items[rand.IntN(len(items))], 1+rand.IntN(9)
	payload, _ := json.Marshal(map[string]any{"item": item, "qty": qty})
	start := time.Now()
	code, body, err := c.do(http.MethodPost, "/orders", payload)
	lat := time.Since(start)
	if err != nil || code < 200 || code > 299 {
		c.record(start, clsFailed, lat)
		return
	}
	var ob orderBody
	if code != http.StatusCreated || json.Unmarshal(body, &ob) != nil || ob.ID == "" {
		c.record(start, clsWrong, lat)
		return
	}
	c.confirm(Order{ID: ob.ID, Item: item, Qty: qty, ConfirmedAt: time.Now()})
	if ob.Item != item || ob.Qty != qty || ob.Status != "new" {
		c.record(start, clsWrong, lat)
		return
	}
	c.record(start, clsOK, lat)
}

func (c *Checker) confirm(o Order) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, dup := c.orders[o.ID]; dup {
		return
	}
	c.orders[o.ID] = &orderState{Order: o}
	c.list = append(c.list, o.ID)
}

func (c *Checker) doRead(id string) {
	rank0 := c.rankOfID(id)
	start := time.Now()
	code, body, err := c.do(http.MethodGet, "/orders/"+url.PathEscape(id), nil)
	lat := time.Since(start)
	if err != nil || code < 200 || code > 299 {
		c.record(start, clsFailed, lat)
		return
	}
	if code != http.StatusOK || c.checkBody(id, rank0, body) != "" {
		c.record(start, clsWrong, lat)
		return
	}
	c.record(start, clsOK, lat)
}

func (c *Checker) rankOfID(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.orders[id].rank
}

// checkBody compares a read body with the confirmed order and returns a problem
// description or "". rank0 is the observed status rank when the request began:
// concurrent requests may legitimately finish out of order, so only a status
// older than what was already visible before this request started is "backwards".
func (c *Checker) checkBody(id string, rank0 int, body []byte) string {
	var ob orderBody
	if err := json.Unmarshal(body, &ob); err != nil {
		return "unparseable body"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.orders[id]
	switch {
	case ob.ID != id:
		return fmt.Sprintf("id %q", ob.ID)
	case ob.Item != st.Item || ob.Qty != st.Qty:
		return fmt.Sprintf("got item=%q qty=%d, confirmed item=%q qty=%d", ob.Item, ob.Qty, st.Item, st.Qty)
	}
	r := rankOf(ob.Status)
	if r < 0 {
		return fmt.Sprintf("unknown status %q", ob.Status)
	}
	if r < rank0 {
		return fmt.Sprintf("status went backwards to %q", ob.Status)
	}
	if r > st.rank {
		st.rank = r
	}
	return ""
}

func (c *Checker) do(method, path string, payload []byte) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.RequestTimeout)
	defer cancel()
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.clients.Pick().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, b, nil
}

func (c *Checker) record(start time.Time, cl class, lat time.Duration) {
	sec := start.Unix()
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.buckets[sec]
	if b == nil {
		b = &Bucket{Start: time.Unix(sec, 0)}
		c.buckets[sec] = b
	}
	slow := lat > c.cfg.SlowThreshold
	for _, x := range []*Bucket{b, &c.totals} {
		switch cl {
		case clsOK:
			x.OK++
		case clsFailed:
			x.Failed++
		case clsWrong:
			x.Wrong++
		}
		if slow {
			x.Slow++
		}
	}
}

// Results returns a snapshot; safe to call while Run is active.
func (c *Checker) Results() Results {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := Results{OK: c.totals.OK, Failed: c.totals.Failed, Wrong: c.totals.Wrong, Slow: c.totals.Slow}
	if len(c.buckets) > 0 {
		lo, hi := int64(1<<62), int64(-1)
		for s := range c.buckets {
			lo, hi = min(lo, s), max(hi, s)
		}
		for s := lo; s <= hi; s++ {
			if b := c.buckets[s]; b != nil {
				r.Buckets = append(r.Buckets, *b)
			} else {
				r.Buckets = append(r.Buckets, Bucket{Start: time.Unix(s, 0)})
			}
		}
	}
	for _, id := range c.list {
		r.Confirmed = append(r.Confirmed, c.orders[id].Order)
	}
	return r
}

const (
	verifyWorkers  = 8
	verifyAttempts = 3
	verifyDetails  = 20
)

// Verify re-reads every confirmed order once. Transport errors and 5xx are
// retried up to 3 attempts with backoff; a 404 is data loss and not retried.
func (c *Checker) Verify(ctx context.Context) VerifyResult {
	confirmed := c.Results().Confirmed
	var (
		res VerifyResult
		mu  sync.Mutex
		wg  sync.WaitGroup
	)
	res.Checked = len(confirmed)
	note := func(s string) {
		if len(res.Details) < verifyDetails {
			res.Details = append(res.Details, s)
		}
	}
	jobs := make(chan Order)
	for i := 0; i < verifyWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for o := range jobs {
				kind, msg := c.verifyOne(ctx, o)
				mu.Lock()
				switch kind {
				case "missing":
					res.Missing++
				case "wrong":
					res.Wrong++
				case "unreachable":
					res.Unreachable++
				}
				if kind != "" {
					note(fmt.Sprintf("%s: order %s: %s", kind, o.ID, msg))
				}
				mu.Unlock()
			}
		}()
	}
	for _, o := range confirmed {
		jobs <- o
	}
	close(jobs)
	wg.Wait()
	sort.Strings(res.Details)
	return res
}

func (c *Checker) verifyOne(ctx context.Context, o Order) (kind, msg string) {
	backoff := 100 * time.Millisecond
	var last string
	for attempt := 1; attempt <= verifyAttempts; attempt++ {
		if attempt > 1 {
			t := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				t.Stop()
				return "unreachable", "verify cancelled; last: " + last
			case <-t.C:
			}
			backoff *= 2
		}
		if ctx.Err() != nil {
			return "unreachable", "verify cancelled"
		}
		rank0 := c.rankOfID(o.ID)
		code, body, err := c.do(http.MethodGet, "/orders/"+url.PathEscape(o.ID), nil)
		switch {
		case err != nil:
			last = err.Error()
		case code >= 500:
			last = fmt.Sprintf("status %d", code)
		case code == http.StatusNotFound:
			return "missing", "404"
		case code != http.StatusOK:
			return "unreachable", fmt.Sprintf("unexpected status %d", code)
		default:
			if p := c.checkBody(o.ID, rank0, body); p != "" {
				return "wrong", p
			}
			return "", ""
		}
	}
	return "unreachable", last
}

// Summary describes user impact over a time window.
type Summary struct {
	Requests   int
	Failed     int
	Wrong      int
	Lost       int `json:",omitempty"` // writes acknowledged here and later found lost (Bucket.Lost)
	Stale      int `json:",omitempty"` // readbacks of writes lost earlier (Bucket.Stale; not requests)
	Slow       int
	ErrorRate  float64 // (Failed+Wrong+Lost)/Requests, 0 if no requests
	BadSeconds int     // seconds with error rate > 5% or any Wrong or Lost
	Seconds    int     // seconds with at least one request
}

// Impact summarizes buckets with from <= Start < to.
func Impact(buckets []Bucket, from, to time.Time) Summary {
	var s Summary
	for _, b := range buckets {
		if b.Start.Before(from) || !b.Start.Before(to) {
			continue
		}
		s.Stale += b.Stale
		n := b.Total()
		if n == 0 {
			continue
		}
		s.Seconds++
		s.Requests += n
		s.Failed += b.Failed
		s.Wrong += b.Wrong
		s.Lost += b.Lost
		s.Slow += b.Slow
		if b.Bad() {
			s.BadSeconds++
		}
	}
	if s.Requests > 0 {
		s.ErrorRate = float64(s.Failed+s.Wrong+s.Lost) / float64(s.Requests)
	}
	return s
}
