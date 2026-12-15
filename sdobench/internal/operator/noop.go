package operator

import (
	"context"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

type noop struct{ recorder }

func init() { Register(func() Operator { return &noop{} }) }

func (*noop) Name() string     { return "noop" }
func (*noop) Describe() string { return "does nothing (baseline)" }

func (n *noop) Run(ctx context.Context, e env.Env) error {
	n.reset()
	<-ctx.Done()
	return nil
}
