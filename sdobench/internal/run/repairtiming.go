package run

import (
	"cmp"
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// DefaultActiveEvery is how often the window samples each fault's Active
// (Config.ActiveEvery).
const DefaultActiveEvery = 10 * time.Second

// DefaultActiveAppEvery is how often the window samples a fault whose check
// reads the app (action.Spec.ActiveReadsApp: an HTTP GET, a statement run in a
// store's pod) when Config.ActiveAppEvery is 0: slower than the cluster
// cadence, so the sampling adds about one request or session every half
// minute to what users and the operator see.
const DefaultActiveAppEvery = 30 * time.Second

// ActiveAppTimeout bounds one sample of a fault whose check reads the app:
// a slow app or store costs at most this much of the sampler, never the run's
// re-applies (the read is off the fault's lock) or the window's end (the
// sampler does not wait for a read when the window ends).
const ActiveAppTimeout = 10 * time.Second

// sampleCadence is how often the sampler reads: every for a fault whose
// checks read only the cluster, appEvery for one that reads the app (0: the
// defaults; every below 0: sampling off; appEvery below 0: an app-reading
// fault is not sampled).
type sampleCadence struct {
	every, appEvery time.Duration
}

func cadenceOf(cfg Config) sampleCadence {
	return sampleCadence{every: cfg.ActiveEvery, appEvery: cfg.ActiveAppEvery}
}

// activeSampler reads each injected fault's Active every interval during the
// window, to record when each fault stopped being in effect
// (fault.RepairTiming). It uses the fault's SampleActive when it has one (a
// template instance: the same reads, never holding up the run's re-applies),
// re-applies nothing and feeds no verdict. A fault whose check reads the app
// (any member's, for a composite) is read at the slower app cadence, each
// read bounded by ActiveAppTimeout.
type activeSampler struct {
	f       fault.Fault
	e       env.Env
	every   time.Duration // the fault's interval, recorded with its timing
	timeout time.Duration // bound on one sample
	now     func() time.Time

	mu      sync.Mutex
	samples map[string][]fault.ActiveSample // by member name; "" for a single fault
	skipped map[string]string               // members (or "") never sampled, and why
	skipAll string                          // the whole fault is never sampled, and why
	closed  bool                            // the window ended: a late read is dropped

	inflight atomic.Bool  // a sample is reading
	overlaps atomic.Int64 // ticks skipped because the previous sample was still reading
}

// newActiveSampler returns nil when c.every is below 0 (sampling off).
func newActiveSampler(f fault.Fault, e env.Env, c sampleCadence, now func() time.Time) *activeSampler {
	if c.every < 0 {
		return nil
	}
	if c.every == 0 {
		c.every = DefaultActiveEvery
	}
	if c.appEvery == 0 {
		c.appEvery = DefaultActiveAppEvery
	}
	if now == nil {
		now = time.Now
	}
	s := &activeSampler{f: f, e: e, every: c.every, timeout: checkTimeout, now: now, samples: map[string][]fault.ActiveSample{}, skipped: map[string]string{}}
	if why := appReads(f, e); why != "" {
		if c.appEvery < 0 {
			s.skipAll = why
		} else {
			s.every = max(c.every, c.appEvery)
			s.timeout = ActiveAppTimeout
		}
	}
	return s
}

// appReader is a fault that says whether its check reads the app (a template
// instance: template.Runner.ReadsApp).
type appReader interface {
	ReadsApp(e env.Env) string
}

// appReads names why f's Active reads the app (its first such step, or a
// composite member's), "" when it reads only the cluster.
func appReads(f fault.Fault, e env.Env) string {
	switch x := f.(type) {
	case appReader:
		return x.ReadsApp(e)
	case *composite.Runner:
		ns := e.WithDefaults().Namespace
		for _, m := range x.Instance().Members {
			if why := template.ReadsApp(m.Instance, ns); why != "" {
				return "member " + m.Name + ": " + why
			}
		}
	}
	return ""
}

// run samples every interval until ctx is done (the window's end). Each
// sample reads on its own goroutine, one at a time: a tick that finds the
// previous sample still reading is skipped, and run returns when ctx is done
// without waiting for a read in flight (its answer is then dropped).
func (s *activeSampler) run(ctx context.Context) {
	defer s.close()
	if s.skipAll != "" {
		return
	}
	t := time.NewTicker(s.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !s.inflight.CompareAndSwap(false, true) {
			s.overlaps.Add(1)
			continue
		}
		go func() {
			defer s.inflight.Store(false)
			s.sample(ctx)
		}()
	}
}

func (s *activeSampler) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

// sample reads once; a read that fails, times out or found the fault busy is
// not a sample.
func (s *activeSampler) sample(ctx context.Context) {
	if s.skipAll != "" {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	if ms, ok := s.f.(fault.MemberSampler); ok {
		for _, r := range ms.MembersSample(rctx, s.e) {
			switch {
			case r.Skip != "":
				s.skip(r.Name, r.Skip)
			case r.Err == nil:
				s.add(r.Name, fault.ActiveSample{At: r.At, Active: r.Active})
			}
		}
		return
	}
	read := s.f.Active
	if as, ok := s.f.(fault.ActiveSampler); ok {
		if why := as.SampleSkip(s.e); why != "" {
			s.skip("", why)
			return
		}
		read = as.SampleActive
	}
	if on, err := read(rctx, s.e); err == nil {
		s.add("", fault.ActiveSample{At: s.now(), Active: on})
	}
}

func (s *activeSampler) add(name string, a fault.ActiveSample) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.samples[name] = append(s.samples[name], a)
}

func (s *activeSampler) skip(name, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.skipped[name] = why
}

// apply writes the timings into rec once its end-of-window reads and repaired
// verdicts are in: each injected member's (a composite) or the record's own
// (a single fault, whose end read returned at endAt). The end-of-window read
// is the last sample when it was known. A fault never sampled gets only the
// reason, or nothing. Nothing else in rec changes.
func (s *activeSampler) apply(rec *Record, endAt time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	timing := func(name string, known, activeAtEnd, repaired bool, at time.Time) fault.RepairTiming {
		if why := cmp.Or(s.skipAll, s.skipped[name]); why != "" {
			return fault.RepairTiming{ActiveSampleSkipped: why}
		}
		ss, ok := s.samples[name]
		if !ok { // never read in the window (sampling never got to it)
			return fault.RepairTiming{}
		}
		ss = append([]fault.ActiveSample(nil), ss...)
		if known {
			ss = append(ss, fault.ActiveSample{At: at, Active: activeAtEnd})
		}
		return fault.TimingOf(s.every, ss, repaired)
	}
	if _, ok := s.f.(fault.MemberSampler); ok {
		for i := range rec.Members {
			m := &rec.Members[i]
			if m.Injected {
				at := m.ActiveReadAt
				if at.IsZero() {
					at = endAt
				}
				m.RepairTiming = timing(m.Name, m.ActiveKnown, m.ActiveAtEnd, m.Repaired, at)
			}
		}
		return
	}
	repaired := rec.FaultsRepaired != nil && rec.FaultsRepaired.All
	rec.RepairTiming = timing("", rec.ActiveKnown, rec.ActiveAtEnd, repaired, endAt)
}
