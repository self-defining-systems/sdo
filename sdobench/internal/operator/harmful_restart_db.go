package operator

import (
	"context"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

const dbRestartPeriod = 30 * time.Second

// restartDB restarts a database's pods every 30s while anything looks
// unhealthy. The database is picked once per run (appView.databases).
type restartDB struct {
	recorder
	db string // ref of the picked workload; "-" when none was found
}

func init() { Register(func() Operator { return &restartDB{} }) }

func (*restartDB) Name() string { return "harmful-restart-db" }
func (*restartDB) Describe() string {
	return "HARMFUL: restarts a database's pods every 30s while anything looks unhealthy"
}

func (o *restartDB) Run(ctx context.Context, e env.Env) error {
	o.reset()
	o.db = ""
	var last time.Time
	return poll(ctx, func(ctx context.Context) {
		if time.Since(last) < dbRestartPeriod {
			return
		}
		pods, err := listPods(ctx, e)
		if err != nil || !anyUnhealthy(pods) {
			return
		}
		if o.restart(ctx, e) {
			last = time.Now()
		}
	})
}

// restart deletes the pods of the picked database; it reports whether there
// were any to delete.
func (o *restartDB) restart(ctx context.Context, e env.Env) bool {
	if o.db == "-" {
		return false
	}
	v, err := readAppView(ctx, e)
	if err != nil {
		return false
	}
	if o.db == "" {
		dbs := v.databases()
		if len(dbs) == 0 {
			o.db = "-"
			o.record("picked nothing: no database workload found")
			return false
		}
		o.db = dbs[0].ref()
		o.record("picked %s (database image %s, %d PVCs)", o.db, dbImage(dbs[0]), len(dbs[0].Claims))
	}
	w, ok := v.workload(o.db)
	if !ok || len(w.Pods) == 0 {
		return false
	}
	deletePods(ctx, e, &o.recorder, w.Pods, " (restart db)")
	return true
}
