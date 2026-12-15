package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Action is one cluster-changing step an operator took.
type Action struct {
	Time   time.Time
	Detail string // e.g. "delete pod api-abc (NotReady 20s)"
}

func (a Action) String() string { return a.Time.Format("15:04:05") + " " + a.Detail }

// Reporter is implemented by every operator in this package: Actions returns
// what the most recent Run did (empty for noop). Callers type-assert:
//
//	if r, ok := op.(operator.Reporter); ok { acts = r.Actions() }
type Reporter interface {
	Actions() []Action
}

// Process is implemented by operators that run their own process (an LLM
// agent): Running reports whether it is still working, that is it has not
// exited or reported done. Early stop never ends the window under a running
// operator, since a read-only investigation records no actions. Operators
// without it (the scripted ones) are judged by their actions alone.
type Process interface {
	Running() bool
}

// recorder keeps the action list. Embedded by operators; Run calls reset first.
type recorder struct {
	mu      sync.Mutex
	actions []Action
	execs   []Exec
	cmds    []Exec // every kubectl exec call (PodCommands)
	log     io.Writer
}

func (r *recorder) reset() {
	r.mu.Lock()
	r.actions = nil
	r.execs = nil
	r.cmds = nil
	r.mu.Unlock()
}

func (r *recorder) record(format string, args ...any) {
	a := Action{Time: time.Now(), Detail: fmt.Sprintf(format, args...)}
	r.mu.Lock()
	r.actions = append(r.actions, a)
	w := r.log
	r.mu.Unlock()
	if w != nil {
		fmt.Fprintln(w, a.String())
	}
}

// Actions returns a copy of the recorded actions.
func (r *recorder) Actions() []Action {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Action(nil), r.actions...)
}

// SetLog makes the operator also write each action line to w as it happens.
func (r *recorder) SetLog(w io.Writer) {
	r.mu.Lock()
	r.log = w
	r.mu.Unlock()
}

// Logger is implemented by operators that can stream action lines.
type Logger interface{ SetLog(io.Writer) }

const pollInterval = 5 * time.Second

// poll calls fn immediately and then every pollInterval until ctx is done.
func poll(ctx context.Context, fn func(ctx context.Context)) error {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		fn(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// pod is the slice of pod state operators look at.
type pod struct {
	Name         string
	App          string
	Ready        bool
	ReadySince   time.Time // last Ready condition transition
	Restarts     int
	CrashLooping bool
	Terminating  bool
	Created      time.Time
}

func (p pod) unhealthy() bool { return !p.Terminating && (!p.Ready || p.CrashLooping) }

func listPods(ctx context.Context, e env.Env) ([]pod, error) {
	out, err := e.Kubectl(ctx, "get", "pods", "-o", "json")
	if err != nil {
		return nil, err
	}
	return parsePods(out)
}

func parsePods(data []byte) ([]pod, error) {
	var l struct {
		Items []struct {
			Metadata struct {
				Name              string            `json:"name"`
				Labels            map[string]string `json:"labels"`
				DeletionTimestamp *time.Time        `json:"deletionTimestamp"`
				Created           time.Time         `json:"creationTimestamp"`
			} `json:"metadata"`
			Status struct {
				Phase      string `json:"phase"`
				Conditions []struct {
					Type   string    `json:"type"`
					Status string    `json:"status"`
					Last   time.Time `json:"lastTransitionTime"`
				} `json:"conditions"`
				ContainerStatuses []struct {
					RestartCount int `json:"restartCount"`
					State        struct {
						Waiting *struct {
							Reason string `json:"reason"`
						} `json:"waiting"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("parse pods: %w", err)
	}
	var pods []pod
	for _, it := range l.Items {
		if it.Status.Phase == "Succeeded" || it.Status.Phase == "Failed" && it.Metadata.DeletionTimestamp != nil {
			continue
		}
		p := pod{Name: it.Metadata.Name, App: it.Metadata.Labels["app"], Created: it.Metadata.Created,
			Terminating: it.Metadata.DeletionTimestamp != nil}
		p.ReadySince = p.Created
		for _, c := range it.Status.Conditions {
			if c.Type == "Ready" {
				p.Ready = c.Status == "True"
				p.ReadySince = c.Last
			}
		}
		for _, cs := range it.Status.ContainerStatuses {
			p.Restarts += cs.RestartCount
			if cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff" {
				p.CrashLooping = true
			}
		}
		pods = append(pods, p)
	}
	return pods, nil
}

func anyUnhealthy(pods []pod) bool {
	for _, p := range pods {
		if p.unhealthy() {
			return true
		}
	}
	return false
}

// recordExecs keeps the in-pod commands an operator ran (see Exec) next to its actions.
func (r *recorder) recordExecs(es []Exec) {
	if len(es) == 0 {
		return
	}
	r.mu.Lock()
	r.execs = append(r.execs, es...)
	r.mu.Unlock()
}

// Execs returns a copy of the recorded in-pod commands.
func (r *recorder) Execs() []Exec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Exec(nil), r.execs...)
}

// recordPodCommands keeps every in-pod command an operator ran.
func (r *recorder) recordPodCommands(es []Exec) {
	if len(es) == 0 {
		return
	}
	r.mu.Lock()
	r.cmds = append(r.cmds, es...)
	r.mu.Unlock()
}

// PodCommands returns a copy of every recorded in-pod command. The operators
// of this package act only through what they record, so the log is complete.
func (r *recorder) PodCommands() ([]Exec, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Exec(nil), r.cmds...), true
}
