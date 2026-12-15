package operator

import (
	"context"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

const scaleCap = 6

type scaleUp struct {
	recorder
}

func init() { Register(func() Operator { return &scaleUp{} }) }

func (*scaleUp) Name() string { return "scale-up" }
func (*scaleUp) Describe() string {
	return "when any pod is unready, doubles api replicas once (cap 6)"
}

func (o *scaleUp) Run(ctx context.Context, e env.Env) error {
	o.reset()
	done := false
	return poll(ctx, func(ctx context.Context) {
		if done {
			return
		}
		pods, err := listPods(ctx, e)
		if err != nil || !anyUnhealthy(pods) {
			return
		}
		out, err := e.Kubectl(ctx, "get", "deploy", "api", "-o", "jsonpath={.spec.replicas}")
		if err != nil {
			return
		}
		cur, err := strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil {
			return
		}
		next := min(cur*2, scaleCap)
		done = true
		if next == cur {
			o.record("scale api: already %d (cap %d)", cur, scaleCap)
			return
		}
		if _, err := e.Kubectl(ctx, "scale", "deploy/api", "--replicas="+strconv.Itoa(next)); err != nil {
			o.record("scale api to %d failed: %v", next, err)
			return
		}
		o.record("scale deploy/api replicas %d -> %d", cur, next)
	})
}
