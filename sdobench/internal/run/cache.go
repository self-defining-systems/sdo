package run

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Cache keeps noop and screening runs across suites, so a baseline is run
// once per fault and app version and then shared by every operator and every
// later suite. One file per fault: <Dir>/<hash of the key>.jsonl, one record
// per line, append-only. The key (Job.Key) names the app pack and its
// version, the template entry and the instance; Get also matches the full
// window and the warmth, so only comparable runs are reused.
type Cache struct {
	Dir string
	mu  sync.Mutex
}

func (c *Cache) file(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(c.Dir, hex.EncodeToString(sum[:10])+".jsonl")
}

// cacheLine is one cached record with the key it was stored under (for people
// reading the file; lookups go by the file name).
type cacheLine struct {
	Key    string `json:"key"`
	Record Record `json:"record"`
}

// Put adds a valid record; invalid ones are not kept.
func (c *Cache) Put(key string, rec Record) error {
	if !rec.Valid || rec.FromCache {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(cacheLine{Key: key, Record: rec})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(c.file(key), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Get returns the cached records for key of the given kind ("" for noop runs,
// "screen"), full window (seconds) and warmth ("" matches any), oldest first.
func (c *Cache) Get(key, kind string, window float64, warmth string) []Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	recs, err := ReadCacheFile(c.file(key))
	if err != nil {
		return nil
	}
	var out []Record
	for _, l := range recs {
		r := l.Record
		if l.Key != key || r.Kind != kind || !r.Valid || r.FullWindow != window || warmth != "" && r.Warmth != warmth {
			continue
		}
		if kind == "" && r.Operator != "noop" {
			continue
		}
		out = append(out, r)
	}
	return out
}

// ReadCacheFile reads one cache file.
func ReadCacheFile(path string) ([]cacheLine, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []cacheLine
	for _, line := range splitLines(b) {
		var l cacheLine
		if json.Unmarshal(line, &l) == nil {
			out = append(out, l) // a torn last line is skipped
		}
	}
	return out, nil
}

func splitLines(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i, c := range b {
		if c == '\n' {
			if i > start {
				out = append(out, b[start:i])
			}
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}
