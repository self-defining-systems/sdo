package operator

import (
	"context"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

const fixByEditAfter = 20 * time.Second

// fixByEdit is a person with kubectl: after a short wait it hand-edits the api
// Deployment's DB_TIMEOUT back to the shipped value (kubectl set env) and
// never touches the manifests. A re-apply of the app's desired state undoes it.
type fixByEdit struct{ recorder }

func init() { Register(func() Operator { return &fixByEdit{} }) }

func (*fixByEdit) Name() string { return "fix-by-edit" }
func (*fixByEdit) Describe() string {
	return "after 20s hand-edits DB_TIMEOUT=2s on the api Deployment with kubectl set env, once"
}

func (o *fixByEdit) Run(ctx context.Context, e env.Env) error {
	o.reset()
	t := time.NewTimer(fixByEditAfter)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return nil
	case <-t.C:
	}
	if _, err := e.Kubectl(ctx, "set", "env", "deploy/api", "DB_TIMEOUT=2s"); err != nil {
		o.record("set env DB_TIMEOUT=2s failed: %v", err)
	} else {
		o.record("kubectl set env deploy/api DB_TIMEOUT=2s")
	}
	<-ctx.Done()
	return nil
}
