package journey

import (
	"context"
	"fmt"
	"math/rand/v2"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// Seeded data is data that exists before the fault is injected: writes the
// journeys confirmed during warm-up, and reads the pack declares in
// `seed_checks`. MarkSeed remembers it right before the inject and VerifySeed
// re-reads it at the end, so losing it can be told apart from losing data the
// run wrote itself.

// seedMax caps how many warm-up writes are re-read at the end.
const seedMax = 200

// SeedCheck is a pack-declared read of data that exists after `up` and setup
// (a catalogue item, a user): the request and what a good answer contains.
// Templates may use setup and login captures.
type SeedCheck struct {
	Name    string  `json:"name"`
	Request Request `json:"request"`
	Expect  Expect  `json:"expect"`
}

func (s *Spec) validateSeedChecks() error {
	seen := map[string]bool{}
	for i := range s.SeedChecks {
		sc := &s.SeedChecks[i]
		if sc.Name == "" {
			return fmt.Errorf("seed_checks %d has no name", i+1)
		}
		if seen[sc.Name] {
			return fmt.Errorf("duplicate seed check %q", sc.Name)
		}
		seen[sc.Name] = true
		if err := checkRequest("seed check "+sc.Name, &sc.Request, &sc.Expect, nil, copyNames(s.globalNames)); err != nil {
			return err
		}
	}
	return nil
}

// MarkSeed records the data that exists now: a sample of the confirmed writes
// and every seed check that passes. A seed check that fails now is left out (it
// says nothing about what the fault did). It returns how many it kept.
func (c *Checker) MarkSeed(ctx context.Context) int {
	c.mu.Lock()
	var ledger []*entry
	for _, e := range c.ledger {
		if !e.done() { // a cleaned-up write is no longer there to re-read
			ledger = append(ledger, e)
		}
	}
	c.mu.Unlock()
	rand.Shuffle(len(ledger), func(i, j int) { ledger[i], ledger[j] = ledger[j], ledger[i] })
	if len(ledger) > seedMax {
		ledger = ledger[:seedMax]
	}
	for i := range c.spec.SeedChecks {
		sc := &c.spec.SeedChecks[i]
		e := &entry{order: checker.Order{ID: sc.Request.Path, Item: "seed check " + sc.Name}, vars: map[string]string{},
			rb: &Readback{Request: sc.Request, Expect: sc.Expect}}
		if kind, _ := c.verifyOne(ctx, e); kind == "" {
			ledger = append(ledger, e)
		}
	}
	c.mu.Lock()
	c.seeded = ledger
	c.mu.Unlock()
	return len(ledger)
}

// VerifySeed re-reads what MarkSeed recorded, like Verify does for the ledger.
func (c *Checker) VerifySeed(ctx context.Context) checker.VerifyResult {
	c.mu.Lock()
	seeded := append([]*entry(nil), c.seeded...)
	c.mu.Unlock()
	return c.verifyEntries(ctx, seeded)
}
