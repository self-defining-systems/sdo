package run

import (
	"context"
	"errors"
	"fmt"
	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Provisioned is one lane brought up by Provision.
type Provisioned struct {
	Namespace string  `json:"namespace"`
	Context   string  `json:"context"`
	Cluster   string  `json:"cluster"`
	BaseURL   string  `json:"base_url"`
	Kept      bool    `json:"kept"` // it was running and matched its saved baseline: nothing was deployed
	Golden    bool    `json:"golden"`
	Wait      float64 `json:"deploy_wait_seconds"`
	Deploy    float64 `json:"deploy_seconds"`
	Warmup    float64 `json:"warmup_seconds"`
	GoldenS   float64 `json:"golden_seconds"`
}

// Provision brings up the pack's app in cfg.Env's namespace as a lane that a
// later suite (with --keep-lanes) or an external operator uses without
// deploying it again: under a host deploy slot (cfg.MaxDeploys) it runs the
// pack's up, sends traffic until users had 10 healthy seconds, records the
// reuse baseline and the golden copy of the pack's stores, and saves the
// lane under cfg.Reuse.Dir. A lane that is running and matches its saved
// baseline is kept as it is unless fresh is set (then it is redeployed).
//
// prepare, when set, runs after the deploy and before the baseline is
// recorded (and on a kept lane too): what it adds to the namespace (an
// operator's ServiceAccount) is then part of the baseline.
func Provision(ctx context.Context, cfg Config, fresh bool, prepare func(context.Context, env.Env) error, log func(string, ...any)) (Provisioned, error) {
	e := cfg.Env.WithDefaults()
	p := Provisioned{Namespace: e.Namespace, Context: e.KubeContext, Cluster: e.KindCluster}
	if cfg.Pack == nil || cfg.Reuse == nil || cfg.Reuse.Dir == "" {
		return p, errors.New("provision: needs a pack and a reuse directory")
	}
	if log == nil {
		log = func(string, ...any) {}
	}
	r := cfg.Reuse
	key := laneKey(e)
	if !fresh {
		if st := r.load(ctx, e, log); st != nil && st.base != nil {
			r.mu.Lock()
			r.ns[key] = st
			r.mu.Unlock()
			p.Kept, p.Golden = true, st.golden
			p.BaseURL, _ = cfg.Pack.BaseURL(ctx, e)
			if prepare != nil {
				if err := prepare(ctx, e); err != nil {
					return p, err
				}
				// What prepare added is part of the kept lane from now on.
				if cur, err := TakeState(ctx, e, r.Volatile); err == nil && cur.Objects != nil {
					r.rebase(e, cur.Objects)
					r.mu.Lock()
					st := r.ns[key]
					r.mu.Unlock()
					r.save(key, st)
				}
			}
			return p, nil
		}
	}
	start := time.Now()
	release, err := takeDeploySlot(ctx, deploySlotsDir(e.RepoRoot), cfg.MaxDeploys, 2*time.Second)
	if err != nil {
		return p, fmt.Errorf("waiting for a deploy slot: %w", err)
	}
	defer release()
	p.Wait = time.Since(start).Seconds()
	start = time.Now()
	cfg.Env = e
	chk, err := resetPack(ctx, cfg, true)
	p.Deploy = time.Since(start).Seconds()
	if err != nil {
		return p, fmt.Errorf("deploy: %w", err)
	}
	start = time.Now()
	tctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan error, 1)
	go func() { done <- chk.Run(tctx) }()
	defer func() { stop(); <-done }()
	healthy := false
	for giveUp := time.Now().Add(3 * time.Minute); !healthy && time.Now().Before(giveUp); {
		if !sleep(ctx, 10*time.Second) {
			return p, ctx.Err()
		}
		now := time.Now()
		s := checker.Impact(chk.Results().Buckets, now.Add(-10*time.Second), now)
		healthy = s.Requests > 0 && s.Failed == 0 && s.Wrong == 0 && s.Lost == 0
		if !healthy {
			log("not healthy yet (requests=%d failed=%d wrong=%d)", s.Requests, s.Failed, s.Wrong)
		}
	}
	if !healthy {
		return p, errors.New("users never had 10 healthy seconds within 3 minutes of the deploy")
	}
	if prepare != nil {
		if err := prepare(ctx, e); err != nil {
			return p, err
		}
	}
	base, ok := recordBaseline(ctx, cfg, chk, log)
	p.Warmup = time.Since(start).Seconds()
	if !ok {
		return p, errors.New("no baseline (see the log)")
	}
	st := &nsState{base: &base, clean: true}
	if len(apppack.CopyableStores(cfg.Pack.Stores)) > 0 {
		start = time.Now()
		gctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		err := snapshotStores(gctx, e, cfg.Pack.Stores)
		cancel()
		p.GoldenS = time.Since(start).Seconds()
		if err != nil {
			log("stores: no golden copy: %v", err)
		} else {
			st.golden, p.Golden = true, true
		}
	}
	r.mu.Lock()
	if r.ns == nil {
		r.ns = map[string]*nsState{}
	}
	r.ns[key] = st
	r.mu.Unlock()
	r.save(key, st)
	p.BaseURL, _ = cfg.Pack.BaseURL(ctx, e)
	return p, nil
}
