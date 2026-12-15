package k8sfault

import (
	"context"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// On a lane without nodes the audit finds nothing and runs nothing (no kubectl, no docker).
func TestAuditNodesSkipsALaneWithoutNodes(t *testing.T) {
	e := env.Env{Namespace: "n", LaneProvider: env.ProviderVcluster}.WithRunner(func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		t.Fatalf("ran %s %v", name, args)
		return nil, nil
	})
	found, err := AuditNodes(context.Background(), e, true)
	if err != nil || len(found) != 0 {
		t.Fatalf("found %v err %v", found, err)
	}
}
