package traffic

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// SweepIDKey and SweepNameKey are the State keys a Sweep's Delete steps
	// template: the ID and name of the one leftover record they remove.
	SweepIDKey   = "sdo.sweep-id"
	SweepNameKey = "sdo.sweep-name"
	// MaxSweepDeletesPerIteration caps the leftovers one iteration's sweep
	// removes, oldest first.
	MaxSweepDeletesPerIteration = 2
	// SweepStaleIterations: a record is a leftover once it is older than this
	// many IterationTimeouts, longer than any iteration in flight (its steps
	// and its cleanup) of this prober or another running the same scenario.
	SweepStaleIterations = 3
	// sweepListKey is the State key the sweep's list saves its candidates
	// under.
	sweepListKey = "sdo.sweep-list"
)

// Sweep declares how a write-with-cleanup scenario finds and removes its own
// per-iteration records that earlier iterations left behind: a cleanup a
// fault broke, a prober killed or restarted mid-iteration, an older revision
// of the probe. After every iteration's cleanup (so before the next one
// creates), the engine lists the records, takes those whose name starts with
// Prefix and that are older than SweepStaleIterations IterationTimeouts, and
// removes at most MaxSweepDeletesPerIteration of them, oldest first, with
// Delete. A record whose ID or name equals a value the scenario's setup saved
// (a fixture) is never removed. Retrying a failed cleanup recovers what one
// prober remembers; the sweep is what bounds the probe's data whatever
// happened. Its requests are monitor work: they never change the sample's
// outcome or latency (Sample.SweepStale, Sample.SweepRemoved).
type Sweep struct {
	// List reads the records of the kind the scenario creates per
	// iteration, oldest first where the application can sort (only the
	// answered page is swept).
	List *HTTPEndpoint
	// Items is the dotted path of the JSON array of records ("" for the
	// whole body). ID and Name are fields of each record: the value Delete
	// addresses ({sdo.sweep-id}) and the name that starts with Prefix.
	// Created, when set, is the record's creation time (RFC 3339); without it
	// a record's age counts from when this prober first listed it.
	Items, ID, Name, Created string
	// Prefix starts the name of every per-iteration record (the scenario's
	// Unique prefix). It must contain the scenario's Marker and must not
	// start the name of any fixture or setup record.
	Prefix string
	// Delete removes one leftover, addressed by {sdo.sweep-id} (and
	// {sdo.sweep-name}); it must accept not-found.
	Delete []Step
}

func (s *Sweep) validate(scenario Scenario) error {
	switch {
	case scenario.SideEffect != SideEffectWriteWithCleanup && scenario.SideEffect != "":
		return fmt.Errorf("scenario %s: only a write-with-cleanup scenario sweeps its leftovers", scenario.ID)
	case s.List == nil || s.List.Method != http.MethodGet:
		return fmt.Errorf("scenario %s: Sweep.List must be a GET of the records the scenario creates", scenario.ID)
	case s.ID == "" || s.Name == "":
		return fmt.Errorf("scenario %s: Sweep needs the ID and Name fields of each listed record", scenario.ID)
	case len(s.Prefix) < 6 || !strings.Contains(s.Prefix, scenario.Marker):
		return fmt.Errorf("scenario %s: Sweep.Prefix %q must be the per-iteration name prefix, at least 6 characters, containing the Marker %q", scenario.ID, s.Prefix, scenario.Marker)
	case len(s.Delete) == 0 || len(s.Delete) > MaxSteps:
		return fmt.Errorf("scenario %s: Sweep needs 1 to %d Delete steps", scenario.ID, MaxSteps)
	}
	for _, step := range s.Delete {
		if !scenarioPattern.MatchString(step.Name) || step.Endpoint == nil {
			return fmt.Errorf("scenario %s: Sweep Delete step %q needs a valid name and an endpoint", scenario.ID, step.Name)
		}
	}
	return nil
}

// sweepCandidate is one listed record whose name starts with the prefix.
type sweepCandidate struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Created string `json:"created,omitempty"`
}

// sweepList wraps the List endpoint: it checks the answer as List does and
// saves the records whose name starts with the prefix.
type sweepList struct{ sweep *Sweep }

func (l sweepList) Build(ctx context.Context, rng *rand.Rand, state State) (Request, error) {
	return l.sweep.List.Build(ctx, rng, state)
}

func (l sweepList) Check(response Response, state State) Verdict {
	if verdict := l.sweep.List.Check(response, state); !verdict.OK {
		return verdict
	}
	var document any
	if err := json.Unmarshal(response.Body, &document); err != nil {
		return Fail("sweep list is not JSON: %v", err)
	}
	value, found := jsonLookup(document, l.sweep.Items)
	array, isArray := value.([]any)
	if !found || !isArray {
		return Fail("sweep list %q is not an array", l.sweep.Items)
	}
	var candidates []sweepCandidate
	for _, element := range array {
		name, _ := jsonScalar(lookupOrNil(element, l.sweep.Name))
		id, ok := jsonScalar(lookupOrNil(element, l.sweep.ID))
		if !ok || id == "" || !strings.HasPrefix(name, l.sweep.Prefix) {
			continue
		}
		candidate := sweepCandidate{ID: id, Name: name}
		if l.sweep.Created != "" {
			candidate.Created, _ = jsonScalar(lookupOrNil(element, l.sweep.Created))
		}
		candidates = append(candidates, candidate)
	}
	encoded, _ := json.Marshal(candidates)
	state[sweepListKey] = string(encoded)
	return Pass()
}

// sweepSeen remembers when this prober first listed each record that has no
// creation time; engines that ShareSetup use one record.
type sweepSeen struct {
	mu    sync.Mutex
	first map[string]time.Time
}

// age is how old candidate is at now: from its creation time, else from when
// it was first listed. Records no longer listed are forgotten.
func (s *sweepSeen) ages(scenario string, candidates []sweepCandidate, now time.Time) map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.first == nil {
		s.first = map[string]time.Time{}
	}
	listed := map[string]bool{}
	since := map[string]time.Time{}
	for _, candidate := range candidates {
		key := scenario + "\x00" + candidate.ID
		listed[key] = true
		if created, err := time.Parse(time.RFC3339, candidate.Created); err == nil {
			since[candidate.ID] = created
			continue
		}
		if _, ok := s.first[key]; !ok {
			s.first[key] = now
		}
		since[candidate.ID] = s.first[key]
	}
	for key := range s.first {
		if strings.HasPrefix(key, scenario+"\x00") && !listed[key] {
			delete(s.first, key)
		}
	}
	return since
}

// sweep removes the scenario's stale leftovers (Sweep) and records what it
// found on sample.
func (e *Engine) sweep(ctx context.Context, scenario Scenario, iteration uint64, state State, passwords State, sample *Sample, trace func(string)) {
	sweep := scenario.Sweep
	if sweep == nil {
		return
	}
	listState := state.clone()
	list := Step{Name: "sweep-list", Endpoint: sweepList{sweep: sweep}}
	if trace != nil {
		trace(list.Name)
	}
	if result := e.step(ctx, scenario, list, e.Rand(iteration), listState, passwords, phaseCleanup); result.outcome != OutcomeOK {
		return
	}
	var candidates []sweepCandidate
	if json.Unmarshal([]byte(listState[sweepListKey]), &candidates) != nil {
		return
	}
	// A value the setup saved names a fixture: never a leftover.
	fixtures := map[string]bool{}
	e.setups.mu.Lock()
	for _, value := range e.setups.progress[scenario.ID].saved {
		fixtures[value] = true
	}
	e.setups.mu.Unlock()
	now := e.clock.Now()
	since := e.sweepSeen.ages(scenario.ID, candidates, now)
	staleBefore := now.Add(-SweepStaleIterations * e.workload.IterationTimeout.Duration())
	var stale []sweepCandidate
	for _, candidate := range candidates {
		if fixtures[candidate.ID] || fixtures[candidate.Name] || !since[candidate.ID].Before(staleBefore) {
			continue
		}
		stale = append(stale, candidate)
	}
	sort.SliceStable(stale, func(i, j int) bool { return since[stale[i].ID].Before(since[stale[j].ID]) })
	sample.SweepStale = len(stale)
	for _, candidate := range stale[:min(len(stale), MaxSweepDeletesPerIteration)] {
		removeState := state.clone()
		removeState[SweepIDKey], removeState[SweepNameKey] = candidate.ID, candidate.Name
		removeState[stateOwn] = strings.Trim(removeState[stateOwn]+","+SweepIDKey+","+SweepNameKey, ",")
		removed := true
		for _, step := range sweep.Delete {
			if trace != nil {
				trace(step.Name)
			}
			if result := e.step(ctx, scenario, step, e.Rand(iteration), removeState, passwords, phaseCleanup); result.outcome != OutcomeOK {
				removed = false
				break
			}
		}
		if removed {
			sample.SweepRemoved++
		}
	}
}
