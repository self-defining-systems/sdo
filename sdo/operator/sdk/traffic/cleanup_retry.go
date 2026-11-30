package traffic

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"
)

const (
	// MaxPendingCleanups caps the failed cleanups an engine, and every engine
	// that shares its setup, keeps for a later retry. When a new one would
	// exceed it, the oldest is dropped (Sample.CleanupDropped).
	MaxPendingCleanups = 64
	// MaxCleanupRetriesPerIteration caps the kept cleanups one iteration
	// retries, after its own cleanup.
	MaxCleanupRetriesPerIteration = 2
	// MaxCleanupAttempts drops a kept cleanup after this many failed retries:
	// one that never succeeds is a probe defect, not a fault to wait out.
	MaxCleanupAttempts = 48
	// CleanupRetryBackoff is the wait before the first retry of a failed
	// cleanup; each failed retry doubles it, up to CleanupRetryMaxBackoff.
	CleanupRetryBackoff = 30 * time.Second
	// CleanupRetryMaxBackoff caps the wait between retries.
	CleanupRetryMaxBackoff = 10 * time.Minute
)

// pendingCleanup is the failed rest of one iteration's cleanup: the scenario,
// the first cleanup step that failed (len(Cleanup) when only the deletion
// read-back failed), and the State the iteration had saved, without the probe
// users' credentials, which the retrying iteration supplies.
type pendingCleanup struct {
	scenario  string
	iteration uint64
	from      int
	state     State
	attempts  int
	due       time.Time
}

// cleanupDebt is the record of pending cleanups; engines that ShareSetup use
// one record, so a verify burst's failed cleanup is retried by the continuous
// probe.
type cleanupDebt struct {
	mu      sync.Mutex
	pending []pendingCleanup
	dropped map[string]int
}

func backoff(attempts int) time.Duration {
	wait := CleanupRetryBackoff
	for range attempts {
		wait *= 2
		if wait >= CleanupRetryMaxBackoff {
			return CleanupRetryMaxBackoff
		}
	}
	return wait
}

// keep records a failed cleanup for a retry after its backoff.
func (d *cleanupDebt) keep(entry pendingCleanup, now time.Time) {
	entry.due = now.Add(backoff(entry.attempts))
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.pending) >= MaxPendingCleanups {
		if d.dropped == nil {
			d.dropped = map[string]int{}
		}
		d.dropped[d.pending[0].scenario]++
		d.pending = append([]pendingCleanup(nil), d.pending[1:]...)
	}
	d.pending = append(d.pending, entry)
}

// take removes and returns at most limit of scenario's pending cleanups whose
// backoff has passed, oldest first.
func (d *cleanupDebt) take(scenario string, now time.Time, limit int) []pendingCleanup {
	d.mu.Lock()
	defer d.mu.Unlock()
	var taken []pendingCleanup
	kept := d.pending[:0]
	for _, entry := range d.pending {
		if len(taken) < limit && entry.scenario == scenario && !now.Before(entry.due) {
			taken = append(taken, entry)
			continue
		}
		kept = append(kept, entry)
	}
	d.pending = kept
	return taken
}

// counts reports scenario's pending and dropped cleanups.
func (d *cleanupDebt) counts(scenario string) (int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	pending := 0
	for _, entry := range d.pending {
		if entry.scenario == scenario {
			pending++
		}
	}
	return pending, d.dropped[scenario]
}

// drop counts a kept cleanup given up after MaxCleanupAttempts.
func (d *cleanupDebt) drop(scenario string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dropped == nil {
		d.dropped = map[string]int{}
	}
	d.dropped[scenario]++
}

// runCleanup runs scenario's cleanup steps from index from on, then, when
// they all succeeded, its deletion read-back. A failed step does not stop the
// later ones: they are usually independent deletes (a hook, then its parent),
// and one that depended on the failed step fails or finds nothing to delete,
// which a delete accepts. It returns the index of the first failed step
// (len(Cleanup) for the read-back) and its error, or -1.
func (e *Engine) runCleanup(ctx context.Context, scenario Scenario, from int, rng *rand.Rand, state State, passwords State, trace func(string)) (int, string) {
	failed, failure := -1, ""
	for index := from; index < len(scenario.Cleanup); index++ {
		step := scenario.Cleanup[index]
		if trace != nil {
			trace(step.Name)
		}
		result := e.step(ctx, scenario, step, rng, state, passwords, phaseCleanup)
		if result.notSaved && from == 0 {
			// The write that would have saved its key never succeeded:
			// there is nothing for this step to remove.
			continue
		}
		if result.outcome != OutcomeOK && failed < 0 {
			failed, failure = index, step.Name+": "+result.err
		}
	}
	if failed >= 0 {
		return failed, failure
	}
	if gone, ok := scenario.DeleteReadBack(); ok {
		if trace != nil {
			trace(gone.Name)
		}
		if result := e.step(ctx, scenario, gone, rng, state, passwords, phaseCleanup); result.outcome != OutcomeOK && !result.notSaved {
			return len(scenario.Cleanup), gone.Name + ": still there after DELETE (SDO reads a deleted path back and expects 404 or 410; if the application answers it otherwise, end Cleanup with your own read): " + result.err
		}
	}
	return -1, ""
}

// cleanupState is state without the iteration time and the probe users'
// credentials: what a later retry of the cleanup needs.
func cleanupState(scenario Scenario, state State) State {
	kept := state.clone()
	for _, u := range scenario.Users {
		delete(kept, u.As)
		delete(kept, u.Token)
		delete(kept, u.SSHKey)
	}
	return kept
}

// cleanup runs the iteration's own cleanup when it sent a request, keeps a
// failed rest for a retry, retries the scenario's due kept cleanups with the
// iteration's credentials, and records the outcome on sample.
func (e *Engine) cleanup(ctx context.Context, scenario Scenario, iteration uint64, rng *rand.Rand, state State, credentials []State, sample *Sample, trace func(string)) {
	if scenario.SideEffect != SideEffectWriteWithCleanup {
		return
	}
	cleanupCtx, cancel := e.withTimeout(context.WithoutCancel(ctx), e.workload.IterationTimeout.Duration())
	defer cancel()
	passwords := credentials[0]
	if sample.Requests > 0 {
		if failed, failure := e.runCleanup(cleanupCtx, scenario, 0, rng, state, passwords, trace); failed >= 0 {
			sample.CleanupError = failure
			e.debt.keep(pendingCleanup{scenario: scenario.ID, iteration: iteration, from: failed, state: cleanupState(scenario, state)}, e.clock.Now())
		}
	}
	for _, entry := range e.debt.take(scenario.ID, e.clock.Now(), MaxCleanupRetriesPerIteration) {
		if cleanupCtx.Err() != nil {
			e.debt.keep(entry, e.clock.Now())
			continue
		}
		retry := entry.state.clone()
		for _, values := range credentials {
			for key, value := range values {
				retry[key] = value
			}
		}
		failed, _ := e.runCleanup(cleanupCtx, scenario, entry.from, e.Rand(entry.iteration), retry, passwords, trace)
		if failed < 0 {
			continue
		}
		entry.from, entry.attempts = failed, entry.attempts+1
		if entry.attempts >= MaxCleanupAttempts {
			e.debt.drop(scenario.ID)
			continue
		}
		e.debt.keep(entry, e.clock.Now())
	}
	sample.CleanupPending, sample.CleanupDropped = e.debt.counts(scenario.ID)
	retry := state.clone()
	for _, values := range credentials {
		for key, value := range values {
			retry[key] = value
		}
	}
	e.sweep(cleanupCtx, scenario, iteration, retry, passwords, sample, trace)
}
