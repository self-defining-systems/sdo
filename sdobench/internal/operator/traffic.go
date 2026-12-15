package operator

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// TrafficSample is one observation of the run's own traffic, through the
// stated exclusive cutoff. FirstBad and LastBad are the first and newest
// settled bad buckets since the inject (nil until one is bad), so a reader
// sees users hurt again after a clean stretch.
type TrafficSample struct {
	InjectAt   time.Time       `json:"inject_at"`
	ObservedAt time.Time       `json:"observed_at"`
	Through    time.Time       `json:"through"`
	Requests   int             `json:"requests"`
	FirstBad   *checker.Bucket `json:"first_bad"`
	LastBad    *checker.Bucket `json:"last_bad"`
}

// SetTrafficSampler binds the run's checker before Run. Standalone exec
// operators have no checker and do not publish traffic.
func (o *execOp) SetTrafficSampler(sample func(time.Time) TrafficSample) {
	o.sampleTraffic = sample
}

func publishTraffic(ctx context.Context, out io.Writer, sample func(time.Time) TrafficSample) error {
	encoder := json.NewEncoder(out)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		update := sample(time.Now().UTC())
		if err := encoder.Encode(update); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}
