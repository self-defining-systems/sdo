package operator

import (
	"context"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

const (
	notReadyAfter    = 15 * time.Second
	restartMinPeriod = 20 * time.Second
)

// restartUnhealthy deletes NotReady (>15s) or CrashLooping pods, at most one
// per 20s. When onFirst is set it runs once, just before the first deletion.
type restartUnhealthy struct {
	recorder
	name, desc string
	onFirst    func(ctx context.Context, e env.Env, r *recorder)
}

func init() {
	Register(func() Operator {
		return &restartUnhealthy{name: "restart-unhealthy",
			desc: "deletes pods NotReady for >15s or CrashLooping, at most one per 20s"}
	})
}

func (o *restartUnhealthy) Name() string     { return o.name }
func (o *restartUnhealthy) Describe() string { return o.desc }

func (o *restartUnhealthy) Run(ctx context.Context, e env.Env) error {
	o.reset()
	var last time.Time
	first := true
	return poll(ctx, func(ctx context.Context) {
		pods, err := listPods(ctx, e)
		if err != nil || time.Since(last) < restartMinPeriod {
			return
		}
		var victim *pod
		for i, p := range pods {
			if p.Terminating {
				continue
			}
			if p.CrashLooping || (!p.Ready && time.Since(p.ReadySince) > notReadyAfter) {
				if victim == nil || p.ReadySince.Before(victim.ReadySince) {
					victim = &pods[i]
				}
			}
		}
		if victim == nil {
			return
		}
		if first {
			first = false
			if o.onFirst != nil {
				o.onFirst(ctx, e, &o.recorder)
			}
		}
		last = time.Now()
		if _, err := e.Kubectl(ctx, "delete", "pod", victim.Name, "--wait=false"); err != nil {
			o.record("delete pod %s failed: %v", victim.Name, err)
			return
		}
		o.record("delete pod %s (crashlooping=%v ready=%v, unready for %s)", victim.Name, victim.CrashLooping, victim.Ready, time.Since(victim.ReadySince).Round(time.Second))
	})
}
