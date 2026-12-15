package churn

import (
	"context"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// A virtual cluster shows the host cluster's nodes; node-drain churn needs nodes it can reach, so the inventory
// counts one and the kind is never a candidate.
func TestDiscoverCountsOneNodeOnALaneWithoutNodes(t *testing.T) {
	run := func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		all := strings.Join(args, " ")
		switch {
		case strings.Contains(all, "get nodes"):
			return []byte("|\n|\n|\n"), nil
		case strings.Contains(all, "deployments"), strings.Contains(all, "pods"):
			return []byte(`{"items":[]}`), nil
		}
		return []byte(`{"items":[]}`), nil
	}
	for provider, want := range map[string]int{"": 3, env.ProviderVcluster: 1} {
		e := env.Env{Namespace: "n", LaneProvider: provider}.WithRunner(run)
		inv, err := Discover(context.Background(), e, Policy{})
		if err != nil {
			t.Fatal(err)
		}
		if inv.Nodes != want {
			t.Errorf("provider %q: Nodes = %d, want %d", provider, inv.Nodes, want)
		}
	}
}
