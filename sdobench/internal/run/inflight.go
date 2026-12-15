package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

// A run that is killed (SIGKILL, a crash, a lost host) cannot undo its fault.
// Before prepare or inject, the run saves the bound job in
// <StateDir>/inflight/<context>_<namespace>.json. The run or a later recover
// removes it after undo succeeds.

// Resolver gives the run the bound instance before any fault step can write.
// An ID-based fault may discover its target here. Recovery uses the saved
// instance and can undo even when the target is no longer discoverable.
type Resolver interface {
	ResolveSpec(context.Context, env.Env) (json.RawMessage, error)
}

type inflightMark struct {
	Job         WorkerJob `json:"job"`
	Started     time.Time `json:"started"`
	ScopedState bool      `json:"scoped_state,omitempty"`
}

func inflightPath(e env.Env) string {
	e = e.WithDefaults()
	return filepath.Join(e.StateDir, "inflight", k8sfault.Sanitize(e.KubeContext+"_"+e.Namespace)+".json")
}

func markInflight(cfg Config, spec json.RawMessage) error {
	m := inflightMark{Job: WorkerJob{Fault: cfg.Fault, Operator: cfg.Operator, Seed: cfg.Seed, Template: cfg.Template,
		Screen: cfg.Screen, ScreenedAs: cfg.ScreenedAs, Spec: spec}, Started: time.Now(), ScopedState: !cfg.Env.LegacyStatePaths}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	p := inflightPath(cfg.Env)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func undoInflight(ctx context.Context, e env.Env, f fault.Fault) error {
	if err := f.Undo(ctx, e); err != nil {
		return fmt.Errorf("undo failed, marker kept: %w", err)
	}
	if err := k8sfault.DropState(inflightPath(e)); err != nil {
		return fmt.Errorf("undo completed but could not clear marker: %w", err)
	}
	return nil
}

// audited holds the lanes whose nodes this process has audited at start.
var audited sync.Map

// errNoMarker: the in-flight marker could not be written, so nothing was injected.
var errNoMarker = errors.New("in-flight marker not written, nothing injected")

// newTestTraffic, when set, replaces the run's traffic checker (tests without a cluster).
var newTestTraffic func(Config) traffic

// recoverLane runs before a run. It undoes the fault of a run that died on
// this lane and, on the first run of the lane in this process, cleans fault
// state off the nodes. It returns why the lane must be redeployed, or "".
// When the undo fails the marker stays (a later recover tries again) and the
// error says so: the lane must not be used while the fault may be in place.
func recoverLane(ctx context.Context, cfg Config, log func(string, ...any)) (string, error) {
	e := cfg.Env
	var why []string
	p := inflightPath(e)
	data, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read in-flight marker: %w", err)
	}
	if err == nil {
		var m inflightMark
		if err := json.Unmarshal(data, &m); err != nil {
			return "", fmt.Errorf("decode in-flight marker %s: %w", p, err)
		}
		name := m.Job.Fault
		if m.Job.Screen && m.Job.ScreenedAs != "" {
			name = m.Job.ScreenedAs
		}
		label := fmt.Sprintf("in-flight fault %s from %s", name, m.Started.Format(time.RFC3339))
		if err := undoMarked(ctx, cfg, m); err != nil {
			return "", fmt.Errorf("%s: %w", label, err)
		}
		log("%s: undone", label)
		why = append(why, fmt.Sprintf("a previous run left %s in flight (undone)", name))
	}
	if _, seen := audited.LoadOrStore(laneKey(e), true); (!seen || len(why) > 0) && !cfg.NoNodeAudit {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		found, err := k8sfault.AuditNodes(actx, e, true)
		cancel()
		if err != nil {
			log("node audit: %v", err)
		}
		if len(found) > 0 {
			log("node audit: removed fault state nobody owned: %s", strings.Join(found, "; "))
			why = append(why, "node state left by an earlier run: "+short(found))
		}
	}
	return strings.Join(why, "; "), nil
}

func undoMarked(ctx context.Context, cfg Config, m inflightMark) error {
	if cfg.Rebuild == nil {
		return errors.New("marker kept: no fault rebuilder configured")
	}
	f, err := cfg.Rebuild(m.Job)
	if err != nil {
		return fmt.Errorf("rebuild fault from marker (marker kept): %w", err)
	}
	if _, ok := f.(Resolver); ok && len(m.Job.Spec) == 0 {
		return errors.New("marker kept: no bound instance was recorded for undo")
	}
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	e := cfg.Env
	e.LegacyStatePaths = !m.ScopedState
	return undoInflight(uctx, e, f)
}

// Recover makes a lane safe to use: it undoes the fault a dead run left (its
// in-flight marker) and removes fault state from the nodes. It returns what
// it did; an error means the lane may still be faulted (a failed undo keeps
// its marker, so a later Recover tries again).
func Recover(ctx context.Context, cfg Config, log func(string, ...any)) (string, error) {
	cfg.Env = cfg.Env.WithDefaults()
	audit := !cfg.NoNodeAudit
	cfg.NoNodeAudit = true
	why, err := recoverLane(ctx, cfg, log)
	if err != nil || !audit {
		return why, err
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	found, aerr := k8sfault.AuditNodes(actx, cfg.Env, true)
	if len(found) > 0 {
		why = strings.Join(append([]string{why}, "removed from the nodes: "+short(found)), "; ")
	}
	if aerr != nil {
		return why, fmt.Errorf("node audit: %v", aerr)
	}
	return strings.TrimPrefix(why, "; "), nil
}
