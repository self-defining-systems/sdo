package template

import (
	"os"
	"strings"
	"testing"
)

// TestConsulFaultReapplyRecomputesCapture: the fault's apply statement must take a fresh
// capture of the registrations whenever there are some; a leftover capture file from an
// earlier injection must never stand in for the current state.
func TestConsulFaultReapplyRecomputesCapture(t *testing.T) {
	b, err := os.ReadFile("../../examples/hotel-reservation/faults/consul-registrations-lost.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		stmt, ok := strings.CutPrefix(strings.TrimSpace(line), "statement: ")
		if !ok {
			continue
		}
		if strings.Contains(stmt, "[ -s $f ] || curl") {
			t.Fatalf("apply reuses a cached capture file: %s", stmt)
		}
		if !strings.Contains(stmt, `echo "$now" > $f`) {
			t.Fatalf("apply does not rewrite the capture from current state: %s", stmt)
		}
		return
	}
	t.Fatal("no statement line")
}
