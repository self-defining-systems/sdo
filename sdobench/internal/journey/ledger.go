package journey

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// A ledger file carries the confirmed writes of an earlier traffic span to a later process on the same app copy,
// so a run that follows a build check starts with the writes the check made instead of making them again.

const ledgerVersion = 1

type ledgerFile struct {
	Version int           `json:"version"`
	Count   int           `json:"count"`
	Entries []ledgerEntry `json:"entries"`
}

type ledgerEntry struct {
	Journey     string            `json:"journey"`
	ID          string            `json:"id"`
	ConfirmedAt time.Time         `json:"confirmed_at"`
	Vars        map[string]string `json:"vars"`
	Sec         int64             `json:"sec"`
	// WriteOK is always true now (only acknowledged writes are confirmed); a
	// file from an older sdobench may hold writes answered wrong, which are skipped.
	WriteOK bool `json:"write_ok"`
}

// SaveLedger encodes the confirmed writes in the ledger.
func (c *Checker) SaveLedger() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := ledgerFile{Version: ledgerVersion}
	for _, e := range c.ledger {
		if e.done() {
			continue // cleaned up: nothing left to read back
		}
		f.Entries = append(f.Entries, ledgerEntry{Journey: e.order.Item, ID: e.order.ID, ConfirmedAt: e.order.ConfirmedAt,
			Vars: e.vars, Sec: e.sec, WriteOK: true})
	}
	f.Count = len(f.Entries)
	return json.Marshal(f)
}

// LedgerCount reads how many writes a ledger file holds, without loading it.
func LedgerCount(data []byte) (int, error) {
	var f struct {
		Version int `json:"version"`
		Count   int `json:"count"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return 0, err
	}
	if f.Version != ledgerVersion {
		return 0, fmt.Errorf("ledger version %d, want %d", f.Version, ledgerVersion)
	}
	return f.Count, nil
}

// LoadLedger adds the writes of a ledger file to the ledger (to be read back and verified like its own). A write of a
// journey this spec does not have is skipped, and so is a write answered wrong (an older file's). It returns how many it added.
func (c *Checker) LoadLedger(data []byte) (int, error) {
	var f ledgerFile
	if err := json.Unmarshal(data, &f); err != nil {
		return 0, err
	}
	if f.Version != ledgerVersion {
		return 0, fmt.Errorf("ledger version %d, want %d", f.Version, ledgerVersion)
	}
	byName := map[string]*Journey{}
	for i := range c.spec.Journeys {
		byName[c.spec.Journeys[i].Name] = &c.spec.Journeys[i]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, le := range f.Entries {
		j := byName[le.Journey]
		if j == nil || j.Readback == nil || !le.WriteOK {
			continue
		}
		e := &entry{order: checker.Order{ID: le.ID, Item: le.Journey, ConfirmedAt: le.ConfirmedAt}, vars: le.Vars, rb: j.Readback,
			sec: le.Sec}
		c.ledger = append(c.ledger, e)
		c.unread = append(c.unread, e)
		n++
	}
	if len(c.unread) > unreadMax {
		c.unread = append(c.unread[:0], c.unread[len(c.unread)-unreadMax:]...)
	}
	return n, nil
}
