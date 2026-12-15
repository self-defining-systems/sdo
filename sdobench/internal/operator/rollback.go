package operator

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

const rollbackMinPeriod = 60 * time.Second

type rollback struct{ recorder }

func init() { Register(func() Operator { return &rollback{} }) }

func (*rollback) Name() string { return "rollback" }
func (*rollback) Describe() string {
	return "when pods are unready or restarting, rolls back the Deployment with the newest rollout (once per Deployment per 60s)"
}

// rollout summarises a Deployment's ReplicaSet history.
type rollout struct {
	Name       string
	Revision   int       // current revision
	Revisions  int       // number of ReplicaSets with a revision
	LatestTime time.Time // creation time of the current-revision ReplicaSet
}

func listRollouts(ctx context.Context, e env.Env) ([]rollout, error) {
	dep, err := e.Kubectl(ctx, "get", "deploy", "-o", "json")
	if err != nil {
		return nil, err
	}
	rs, err := e.Kubectl(ctx, "get", "rs", "-o", "json")
	if err != nil {
		return nil, err
	}
	return parseRollouts(dep, rs)
}

func parseRollouts(depJSON, rsJSON []byte) ([]rollout, error) {
	const revKey = "deployment.kubernetes.io/revision"
	var deps struct {
		Items []struct {
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		} `json:"items"`
	}
	var rss struct {
		Items []struct {
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
				Created     time.Time         `json:"creationTimestamp"`
				Owners      []struct {
					Kind string `json:"kind"`
					Name string `json:"name"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal(depJSON, &deps); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(rsJSON, &rss); err != nil {
		return nil, err
	}
	var out []rollout
	for _, d := range deps.Items {
		cur, _ := strconv.Atoi(d.Metadata.Annotations[revKey])
		r := rollout{Name: d.Metadata.Name, Revision: cur}
		for _, s := range rss.Items {
			owned := false
			for _, o := range s.Metadata.Owners {
				if o.Kind == "Deployment" && o.Name == d.Metadata.Name {
					owned = true
				}
			}
			rev, err := strconv.Atoi(s.Metadata.Annotations[revKey])
			if !owned || err != nil {
				continue
			}
			r.Revisions++
			if rev == cur {
				r.LatestTime = s.Metadata.Created
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func (o *rollback) Run(ctx context.Context, e env.Env) error {
	o.reset()
	start := map[string]int{}
	if rs, err := listRollouts(ctx, e); err == nil {
		for _, r := range rs {
			start[r.Name] = r.Revision
		}
	}
	// Restart counts at start, so only new restarts count as "restarting".
	baseRestarts := map[string]int{}
	if pods, err := listPods(ctx, e); err == nil {
		for _, p := range pods {
			baseRestarts[p.Name] = p.Restarts
		}
	}
	lastUndo := map[string]time.Time{}
	return poll(ctx, func(ctx context.Context) {
		pods, err := listPods(ctx, e)
		if err != nil {
			return
		}
		bad := anyUnhealthy(pods)
		for _, p := range pods {
			if b, ok := baseRestarts[p.Name]; ok && p.Restarts > b {
				bad = true
			}
		}
		if !bad {
			return
		}
		rs, err := listRollouts(ctx, e)
		if err != nil {
			return
		}
		var pick *rollout
		for i, r := range rs {
			if r.Revisions < 2 || time.Since(lastUndo[r.Name]) < rollbackMinPeriod {
				continue
			}
			if pick == nil || r.LatestTime.After(pick.LatestTime) {
				pick = &rs[i]
			}
		}
		if pick == nil {
			return
		}
		lastUndo[pick.Name] = time.Now()
		if _, err := e.Kubectl(ctx, "rollout", "undo", "deploy/"+pick.Name); err != nil {
			o.record("rollout undo deploy/%s failed: %v", pick.Name, err)
			return
		}
		o.record("rollout undo deploy/%s (revision %d, was %d at start)", pick.Name, pick.Revision, start[pick.Name])
	})
}
