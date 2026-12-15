package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
)

// observeKinds are the namespaced objects an operator changes to respond to
// an incident. The observer reads them all in one kubectl call.
const observeKinds = "deployments,statefulsets,daemonsets,services,configmaps,secrets,networkpolicies,persistentvolumeclaims,pods,jobs,cronjobs,horizontalpodautoscalers,poddisruptionbudgets"

// observeEvery is how often the observer reads the namespace during the
// window: the resolution of "time to first action" (a var for tests).
var observeEvery = 3 * time.Second

// maxMutations caps what one run records.
const maxMutations = 2000

// Mutation ops.
const (
	MutCreated    = "created"
	MutDeleted    = "deleted"
	MutChanged    = "changed"     // the spec (or a ConfigMap's or Secret's data) changed
	MutReplaced   = "replaced"    // same name, new uid
	MutPodStarted = "pod-started" // a pod with a new uid appeared (a restart, a rollout, a scale-up)
	MutExec       = "exec"        // a state-changing command run inside a pod (no object changes)
)

// Mutation is one change sdobench saw in the namespace between two reads,
// whoever made it. Target is the component it belongs to: the object itself,
// or a pod's owning workload ("deployment/api"). From and To are short hashes
// of the object's spec (or data) before and after ("" when absent); they tell
// a change that puts an earlier state back.
type Mutation struct {
	At     time.Time `json:"at"`
	Object string    `json:"object"` // "deployment/api", "pod/api-7d9f8-xk2"
	Op     string    `json:"op"`
	Target string    `json:"target"`
	From   string    `json:"from,omitempty"`
	To     string    `json:"to,omitempty"`
	// Churn: background churn made this change (markChurn), not the operator.
	Churn bool `json:"churn,omitempty"`
}

// Observed is what the observer saw during the window.
type Observed struct {
	Polls     int        `json:"polls"`
	Failed    int        `json:"failed"`
	Error     string     `json:"error,omitempty"` // the last failed read
	Mutations []Mutation `json:"mutations,omitempty"`
}

// OK reports whether the observer read the namespace at least twice (a
// baseline and a later state), so "no change" means no change was seen.
func (o *Observed) OK() bool { return o != nil && o.Polls-o.Failed >= 2 }

// objState is one object in one read.
type objState struct {
	UID, Hash, Target string
	Pod, Terminating  bool
}

// parsePoll reads `kubectl get <observeKinds> -o json`.
func parsePoll(data []byte) (map[string]objState, error) {
	var l struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name              string            `json:"name"`
				UID               string            `json:"uid"`
				DeletionTimestamp *string           `json:"deletionTimestamp"`
				Labels            map[string]string `json:"labels"`
				Owners            []struct {
					Kind string `json:"kind"`
					Name string `json:"name"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Spec       json.RawMessage `json:"spec"`
			Data       json.RawMessage `json:"data"`
			BinaryData json.RawMessage `json:"binaryData"`
			Type       string          `json:"type"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("parse namespace read: %w", err)
	}
	out := map[string]objState{}
	for _, it := range l.Items {
		kind := strings.ToLower(it.Kind)
		name := it.Metadata.Name
		key := kind + "/" + name
		if kind == "secret" && it.Type == operator.HelmReleaseSecret {
			continue // Helm's record of a release, not app state
		}
		if kind == "pod" {
			target := key
			if len(it.Metadata.Owners) > 0 {
				o := it.Metadata.Owners[0]
				target = strings.ToLower(o.Kind) + "/" + o.Name
				if o.Kind == "ReplicaSet" {
					n := o.Name
					if h := it.Metadata.Labels["pod-template-hash"]; h != "" {
						n = strings.TrimSuffix(n, "-"+h)
					}
					target = "deployment/" + n
				}
			}
			out[key] = objState{UID: it.Metadata.UID, Target: target, Pod: true, Terminating: it.Metadata.DeletionTimestamp != nil}
			continue
		}
		sum := sha256.Sum256([]byte(canonJSON(it.Spec) + "|" + canonJSON(it.Data) + "|" + canonJSON(it.BinaryData)))
		out[key] = objState{UID: it.Metadata.UID, Hash: hex.EncodeToString(sum[:6]), Target: key}
	}
	return out, nil
}

func canonJSON(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// diffPoll lists what changed from prev to cur. A pod that disappears is not a
// change (rollouts and terminations end pods); a pod that appears is.
func diffPoll(prev, cur map[string]objState, at time.Time) []Mutation {
	var out []Mutation
	for _, k := range sortedKeys(prev, cur) {
		p, pok := prev[k]
		c, cok := cur[k]
		switch {
		case cok && c.Pod:
			if !c.Terminating && (!pok || p.UID != c.UID) {
				out = append(out, Mutation{At: at, Object: k, Op: MutPodStarted, Target: c.Target})
			}
		case pok && p.Pod:
		case !pok && cok:
			out = append(out, Mutation{At: at, Object: k, Op: MutCreated, Target: c.Target, To: c.Hash})
		case pok && !cok:
			out = append(out, Mutation{At: at, Object: k, Op: MutDeleted, Target: p.Target, From: p.Hash})
		case p.UID != c.UID:
			out = append(out, Mutation{At: at, Object: k, Op: MutReplaced, Target: c.Target, From: p.Hash, To: c.Hash})
		case p.Hash != c.Hash:
			out = append(out, Mutation{At: at, Object: k, Op: MutChanged, Target: c.Target, From: p.Hash, To: c.Hash})
		}
	}
	return out
}

// observer reads the namespace every observeEvery and keeps the differences.
type observer struct {
	e    env.Env
	mu   sync.Mutex
	prev map[string]objState
	out  Observed
}

// poll reads the namespace once and records what changed since the last good read.
func (o *observer) poll(ctx context.Context) {
	b, err := o.e.Kubectl(ctx, "get", observeKinds, "-o", "json")
	var cur map[string]objState
	if err == nil {
		cur, err = parsePoll(b)
	}
	now := time.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	o.out.Polls++
	if err != nil {
		o.out.Failed++
		msg := err.Error()
		if len(msg) > 300 {
			msg = msg[:300]
		}
		o.out.Error = msg
		return
	}
	if o.prev != nil {
		for _, m := range diffPoll(o.prev, cur, now) {
			if len(o.out.Mutations) < maxMutations {
				o.out.Mutations = append(o.out.Mutations, m)
			}
		}
	}
	o.prev = cur
}

// watch reads now and then every observeEvery until ctx is done.
func (o *observer) watch(ctx context.Context) {
	tick := func() {
		c, cancel := context.WithTimeout(ctx, checkTimeout)
		o.poll(c)
		cancel()
	}
	tick()
	for sleep(ctx, observeEvery) {
		tick()
	}
}

// result returns a copy of what was observed.
func (o *observer) result() *Observed {
	o.mu.Lock()
	defer o.mu.Unlock()
	r := o.out
	r.Mutations = append([]Mutation(nil), o.out.Mutations...)
	return &r
}

// withExecs adds the operator's in-pod commands (kubectl exec: store statements,
// admin API calls) to what the observer saw. They change state without changing
// any namespace object, so only the operator's own command log shows them.
func withExecs(o *Observed, op operator.Operator) *Observed {
	er, ok := op.(operator.ExecReporter)
	if !ok || o == nil {
		return o
	}
	for _, x := range er.Execs() {
		if len(o.Mutations) >= maxMutations {
			break
		}
		o.Mutations = append(o.Mutations, Mutation{At: x.Time, Object: "exec/" + x.Target, Op: MutExec, Target: x.Target})
	}
	return o
}
