package run

import (
	"context"
	"sync"
	"time"
)

// A paired run is an operator run with a noop "control" run of the same
// fault on another lane of the same host, injected at the same moment. Both
// see the same host: a CI job that slows the host down slows both, so the
// operator run is graded against its control instead of against baselines
// measured at another time (grade.go). The control's record has Kind
// "control" and the operator run's PairID; it is not a baseline (not cached,
// not part of the noise band).

// KindControl is the Record.Kind of the noop side of a pair.
const KindControl = "control"

// InvalidUnpaired marks a control run whose operator run never reached its
// inject (it failed first, or the wait ran out): a control alone is no use.
const InvalidUnpaired = "control without its run"

// Rendezvous lines up the injects of the two runs of a pair.
type Rendezvous interface {
	// Arrive waits until the other run arrives too (true), or it left, the
	// wait ran out or ctx ended (false).
	Arrive(ctx context.Context) bool
	// Leave says this run will not arrive (it failed before its inject).
	// Calling it after Arrive does nothing.
	Leave()
}

// pairWaitMax bounds the wait at the rendezvous: the other lane may be
// deploying (a slot wait, a slow start, a warm-up run).
var pairWaitMax = 20 * time.Minute

// pairing is the rendezvous of one pair, and where the control's record is
// handed to the operator run's lane.
type pairing struct {
	id      string
	mu      sync.Mutex
	arrived int
	gone    bool          // one side left or gave up
	both    chan struct{} // closed when both arrived, or one is gone
	sides   [2]side

	ctrlDone chan struct{} // closed when the control's record is in
	ctrl     Record
}

// side is one run's end of a pairing.
type side struct {
	p    *pairing
	once sync.Once
	done bool
}

func newPairing(id string) *pairing {
	p := &pairing{id: id, both: make(chan struct{}), ctrlDone: make(chan struct{})}
	p.sides[0].p, p.sides[1].p = p, p
	return p
}

// operator and control are the two sides.
func (p *pairing) operator() *side { return &p.sides[0] }
func (p *pairing) control() *side  { return &p.sides[1] }

func (s *side) Arrive(ctx context.Context) bool {
	p := s.p
	first := false
	s.once.Do(func() {
		first = true
		p.mu.Lock()
		s.done = true
		if !p.gone {
			p.arrived++
			if p.arrived == 2 {
				close(p.both)
			}
		}
		p.mu.Unlock()
	})
	if !first {
		return false
	}
	t := time.NewTimer(pairWaitMax)
	defer t.Stop()
	select {
	case <-p.both:
	case <-t.C:
		s.giveUp()
	case <-ctx.Done():
		s.giveUp()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.arrived == 2 && !p.gone
}

// giveUp ends the wait for both sides when the pair did not form.
func (s *side) giveUp() {
	p := s.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.arrived < 2 && !p.gone {
		p.gone = true
		close(p.both)
	}
}

func (s *side) Leave() {
	s.once.Do(func() {
		p := s.p
		p.mu.Lock()
		defer p.mu.Unlock()
		s.done = true
		if p.arrived < 2 && !p.gone {
			p.gone = true
			close(p.both)
		}
	})
}

// setControl hands the control's record over (once).
func (p *pairing) setControl(r Record) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.ctrlDone:
	default:
		p.ctrl = r
		close(p.ctrlDone)
	}
}

// controlRecord waits for the control's record (at most d).
func (p *pairing) controlRecord(ctx context.Context, d time.Duration) (Record, bool) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-p.ctrlDone:
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.ctrl, true
	case <-t.C:
	case <-ctx.Done():
	}
	return Record{}, false
}
