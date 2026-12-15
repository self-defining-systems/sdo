// Package checker keeps creating and reading orders against the shop api and
// records what users would see and whether confirmed data survived.
//
// API:
//
//	type Config struct {
//		BaseURL        string
//		Rate           float64 // total requests per second (default 20)
//		SlowThreshold  time.Duration // default 500ms
//		RequestTimeout time.Duration // default 3s
//	}
//	func New(cfg Config) (*Checker, error) // rejects negative values and an empty/invalid BaseURL
//	// Run blocks until ctx is done; ~50% create-order, ~50% read-back of a
//	// random confirmed order. Returns nil after in-flight requests drain.
//	func (c *Checker) Run(ctx context.Context) error
//	// Results returns per-second buckets, totals and Confirmed []Order.
//	// Safe to call concurrently with Run.
//	func (c *Checker) Results() Results
//	// Verify re-reads every confirmed order and counts Missing and Wrong.
//	func (c *Checker) Verify(ctx context.Context) VerifyResult
//	// Impact summarizes buckets whose Start is in [from, to).
//	func Impact(buckets []Bucket, from, to time.Time) Summary
package checker
