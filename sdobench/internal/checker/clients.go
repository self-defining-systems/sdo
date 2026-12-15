package checker

import (
	"math/rand"
	"net/http"
	"time"
)

// DefaultFreshShare is the share of requests that open a new connection.
const DefaultFreshShare = 0.2

// Clients hands out HTTP clients for the traffic generators. Most requests
// reuse kept-alive connections, like a real client. A share of them goes
// through a second client that never keeps a connection alive, so each of those
// requests opens a new connection. This matters because some faults only
// affect new connections: a Service selector change, for example, leaves
// established connections untouched, so a checker that only reused connections
// would not see it.
type Clients struct {
	keep  *http.Client
	fresh *http.Client
	share float64
}

// NewClients builds the two clients. share is the fraction of requests (0..1)
// that use a fresh connection: 0 means DefaultFreshShare, a negative value
// turns fresh connections off.
func NewClients(share float64) *Clients {
	if share == 0 {
		share = DefaultFreshShare
	}
	if share < 0 {
		share = 0
	}
	if share > 1 {
		share = 1
	}
	return &Clients{
		keep:  &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: maxInFlight, IdleConnTimeout: 30 * time.Second}},
		fresh: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}},
		share: share,
	}
}

// Pick returns the client for one request.
func (c *Clients) Pick() *http.Client {
	if c.share > 0 && rand.Float64() < c.share {
		return c.fresh
	}
	return c.keep
}
