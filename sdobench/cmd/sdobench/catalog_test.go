package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/catalog"
)

// `catalog stats --json` prints the counts as JSON (the same as
// catalog.ComputeStats); without --json it prints the table; a stray
// argument is a usage error.
func TestCatalogStatsCommand(t *testing.T) {
	var out bytes.Buffer
	if code := runCatalogStats([]string{"--examples", "../../examples", "--json"}, &out); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var got catalog.Stats
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
	want, err := catalog.ComputeStats("../../examples")
	if err != nil {
		t.Fatal(err)
	}
	if got.Schema != catalog.StatsSchema || got.Generic != want.Generic || got.Totals != want.Totals || len(got.Packs) != len(want.Packs) {
		t.Fatalf("JSON %+v, want %+v", got, want)
	}
	out.Reset()
	if code := runCatalogStats([]string{"--examples", "../../examples"}, &out); code != 0 || !strings.Contains(out.String(), "App packs") {
		t.Fatalf("table (exit %d):\n%s", code, out.String())
	}
	if code := runCatalogStats([]string{"extra"}, &out); code != 2 {
		t.Fatalf("a stray argument: exit %d, want 2", code)
	}
	if code := runCatalogStats([]string{"--examples", t.TempDir() + "/missing"}, &out); code != 1 {
		t.Fatalf("a missing examples directory: exit %d, want 1", code)
	}
}
