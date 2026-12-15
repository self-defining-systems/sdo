package fault

import (
	"context"
	"errors"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// RepairTiming is when a fault stopped being in effect, from its Active read
// sampled during the window (run.Config.ActiveEvery) plus the end-of-window
// read. It is evidence only: no verdict or grade reads it. All fields are
// absent when the run did not sample (sampling off, a screening run, an
// interrupted run, or a record from before sampling existed).
type RepairTiming struct {
	// ActiveEvery is the sample interval in seconds; ActiveSamples counts the
	// known reads (a read that failed is not a sample), the end-of-window
	// read included.
	ActiveEvery   float64 `json:"active_sample_every_s,omitempty"`
	ActiveSamples int     `json:"active_samples,omitempty"`
	// FirstInactiveAt is the first sample that read the fault no longer in
	// effect (nil: every sample read it in effect). A per-workload fault can
	// read inactive for a moment while its pod restarts, before the run puts
	// it back.
	FirstInactiveAt *time.Time `json:"first_inactive_at,omitempty"`
	// RepairedAt is the first sample of the final unbroken run of inactive
	// samples, which lasts through the end-of-window read; set only when the
	// fault is repaired (Member.Repaired, or Record.FaultsRepaired for a
	// single fault), nil otherwise.
	RepairedAt *time.Time `json:"repaired_at,omitempty"`
	// ActiveSampleSkipped, when set, says why the fault was not sampled in the
	// window (its check reads the app); the other fields are then absent.
	ActiveSampleSkipped string `json:"active_sample_skipped,omitempty"`
}

// ActiveSample is one known Active read: when it returned and its answer.
type ActiveSample struct {
	At     time.Time
	Active bool
}

// TimingOf derives a fault's RepairTiming from its known samples in time
// order (the end-of-window read last), the sample interval and its repaired
// verdict.
func TimingOf(every time.Duration, samples []ActiveSample, repaired bool) RepairTiming {
	if len(samples) == 0 {
		return RepairTiming{}
	}
	rt := RepairTiming{ActiveEvery: every.Seconds(), ActiveSamples: len(samples)}
	for _, s := range samples {
		if !s.Active {
			at := s.At
			rt.FirstInactiveAt = &at
			break
		}
	}
	if !repaired {
		return rt
	}
	for i := len(samples) - 1; i >= 0 && !samples[i].Active; i-- {
		at := samples[i].At
		rt.RepairedAt = &at
	}
	return rt
}

// ErrSampleBusy: the fault was busy (a re-apply, a step starting or ending)
// when a sample came, so this sample is skipped rather than wait for it.
var ErrSampleBusy = errors.New("busy: sample skipped")

// ActiveSampler is optional: Active as the window samples it. SampleActive
// makes the same decision and the same reads as Active, but never holds up
// the run's own work on the fault: it returns ErrSampleBusy instead of
// waiting. SampleSkip, when not empty, says why the fault is never sampled.
type ActiveSampler interface {
	SampleActive(ctx context.Context, e env.Env) (bool, error)
	SampleSkip(e env.Env) string
}

// MemberActive is one composite member's sampled Active read.
type MemberActive struct {
	Name   string
	Active bool
	Err    error
	At     time.Time // when the read returned
	Skip   string    // the member is never sampled, and why (ActiveSampler.SampleSkip)
}

// MemberSampler is optional for a Composite: each injected member's sampled
// Active read (ActiveSampler when the member has it, else Active). Members
// not injected yet are left out.
type MemberSampler interface {
	MembersSample(ctx context.Context, e env.Env) []MemberActive
}
