package run

import (
	"context"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// leftoverFault's undo left one of its steps in place: the repair rule
// (Active) reads it as off, its residue as on.
type leftoverFault struct{ fakeFault }

func (*leftoverFault) ResidueActive(context.Context, env.Env) (bool, error) { return true, nil }

// The reuse check reads residue: one step left after the undo sends the next
// run to a full reset.
func TestReuseCheckReadsResidueNotRepairRule(t *testing.T) {
	snap := string(list(deploy("api", 2, "shop/api:1", "2s", probe), svc))
	cl := &fakeCluster{snap: snap, config: `{"items":[]}`, objects: string(list(sprintf(objDeploy, "u1", "1", "1", "2")))}
	pack, _ := packWithMarker(t)
	cfg := Config{Env: cl.env(), Pack: pack, Reuse: &Reuse{}}
	base, err := TakeState(context.Background(), cfg.Env, nil)
	if err != nil {
		t.Fatal(err)
	}
	why, _ := reuseCheck(context.Background(), cfg, &leftoverFault{}, Record{Valid: true}, base, false, true, false, func(string, ...any) {})
	if why != "fault still active after undo" {
		t.Fatalf("one step left after undo: why %q, want the fault still active", why)
	}
}
