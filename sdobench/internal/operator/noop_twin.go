package operator

import (
	"context"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// noopTwin does nothing, like noop, but is graded as an operator: an A/A
// check through the whole operator path (pairing with a control, the
// interference rules, the margin), which noop runs, being the baseline,
// never take.
type noopTwin struct{ recorder }

func init() { Register(func() Operator { return &noopTwin{} }) }

func (*noopTwin) Name() string { return "noop-twin" }
func (*noopTwin) Describe() string {
	return "does nothing but is graded as an operator (A/A check of the operator path)"
}

func (n *noopTwin) Run(ctx context.Context, e env.Env) error {
	n.reset()
	<-ctx.Done()
	return nil
}
