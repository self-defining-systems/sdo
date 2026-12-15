package run

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
)

// DurableMaxBad is the most bad seconds users may see during the durability
// probe (restart, re-apply and the tail) for the fix to count as durable.
const DurableMaxBad = 5

// Durability is the check whether the operator's fix lasts: every pod that
// serves traffic or that the operator changed is restarted, then the app's
// declared desired state is applied again (what a GitOps sync or the next
// deploy does), then users are watched for a short tail.
type Durability struct {
	Checked    bool              `json:"checked"`
	Healthy    bool              `json:"healthy"`     // bad seconds <= DurableMaxBad
	BadSeconds int               `json:"bad_seconds"` // from the first restart to the end of the tail
	Reverted   []operator.Change `json:"reverted,omitempty"`
	Restarted  []string          `json:"restarted,omitempty"` // workloads restarted
	Reason     string            `json:"reason,omitempty"`    // why it was not checked

	// from, to: the span its bad seconds are counted over (recounted once
	// the verify has settled which writes were lost).
	from, to time.Time
}

// Durable is true when the check ran, users stayed healthy and the re-apply
// undid none of the operator's changes.
func (d Durability) Durable() bool { return d.Checked && d.Healthy && len(d.Reverted) == 0 }

// Cleanup lists what the operator left behind: objects and settings that
// differ from the state before the fault, apart from the fault's own changes
// and the image or env change that removed the fault.
type Cleanup struct {
	Leftovers []operator.Change `json:"leftovers,omitempty"`
}

// Leftovers compares the snapshot before the fault with the one after the
// operator. injected is the snapshot right after the fault was injected.
func Leftovers(baseline, injected, after operator.Snapshot) []operator.Change {
	faultOwn := map[string]bool{}
	faultObj := map[string]bool{}
	for _, c := range operator.Diff(baseline, injected) {
		faultOwn[c.String()] = true
		faultObj[c.Kind+" "+c.Name] = true
	}
	var out []operator.Change
	for _, c := range operator.Diff(baseline, after) {
		switch {
		case c.Kind == "pod" || c.Kind == "pvc": // restarts and volumes are flagged elsewhere
		case faultOwn[c.String()]:
		case faultObj[c.Kind+" "+c.Name] && (strings.HasPrefix(c.Detail, "image ") || strings.HasPrefix(c.Detail, "env ")):
			// the operator's change to what the fault changed: the fix itself
		default:
			out = append(out, c)
		}
	}
	return out
}

// Reverted returns the operator's changes (before..after) that are gone again
// in the snapshot taken after the re-apply.
func Reverted(before, afterOp, afterReapply operator.Snapshot) []operator.Change {
	still := map[string]bool{}
	for _, c := range operator.Diff(before, afterReapply) {
		still[c.String()] = true
	}
	var out []operator.Change
	for _, c := range operator.Diff(before, afterOp) {
		if !still[c.String()] {
			out = append(out, c)
		}
	}
	return out
}

// probeTargets lists the workloads to restart: the ones that serve the entry
// Service plus the Deployments and StatefulSets the operator changed.
func probeTargets(ctx context.Context, e env.Env, entry string, changes []operator.Change) ([]string, error) {
	svc, err := e.Kubectl(ctx, "get", "service", entry, "-o", "json")
	if err != nil {
		return nil, err
	}
	wl, err := e.Kubectl(ctx, "get", "deployments,statefulsets", "-o", "json")
	if err != nil {
		return nil, err
	}
	set, err := serving(svc, wl)
	if err != nil {
		return nil, err
	}
	for _, c := range changes {
		if c.Kind == "deployment" || c.Kind == "statefulset" {
			set = appendNew(set, c.Kind+"/"+c.Name)
		}
	}
	sort.Strings(set)
	return set, nil
}

// serving returns "deployment/api"-style names of workloads whose pod labels
// match the Service selector.
func serving(svcJSON, workloadsJSON []byte) ([]string, error) {
	var svc struct {
		Spec struct {
			Selector map[string]string `json:"selector"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(svcJSON, &svc); err != nil {
		return nil, fmt.Errorf("parse service: %w", err)
	}
	var l struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Template struct {
					Metadata struct {
						Labels map[string]string `json:"labels"`
					} `json:"metadata"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(workloadsJSON, &l); err != nil {
		return nil, fmt.Errorf("parse workloads: %w", err)
	}
	var out []string
	if len(svc.Spec.Selector) == 0 {
		return out, nil
	}
	for _, it := range l.Items {
		match := true
		for k, v := range svc.Spec.Selector {
			if it.Spec.Template.Metadata.Labels[k] != v {
				match = false
			}
		}
		if match {
			out = append(out, strings.ToLower(it.Kind)+"/"+it.Metadata.Name)
		}
	}
	return out, nil
}

// reapplyDesired runs the app's own deploy step again: the pack's up script, or
// deploy/up.sh for the built-in shop. For a fault that lives in an artifact
// (image or config) the faulty change is part of the desired state, as with a bad
// deploy that is in the repository: it is put back after the apply.
func reapplyDesired(ctx context.Context, cfg Config, f fault.Fault) error {
	if err := deployUp(ctx, cfg); err != nil {
		return err
	}
	if f.Persistence() == fault.PerArtifact {
		return f.Inject(ctx, cfg.Env)
	}
	return nil
}

// deployUp runs the app's idempotent deploy step: the pack's up script, or
// deploy/up.sh for the built-in shop.
func deployUp(ctx context.Context, cfg Config) error {
	e := cfg.Env
	if cfg.Pack != nil {
		tail := &tailWriter{max: 600}
		if err := cfg.Pack.Deploy(ctx, e, tail); err != nil {
			return fmt.Errorf("%v\n%s", err, tail.String())
		}
		return nil
	}
	root := e.RepoRoot
	if root == "" {
		root = "."
	}
	_, err := e.Exec(ctx, filepath.Join(root, "deploy", "up.sh"), e.Namespace, strconv.Itoa(e.NodePort))
	return err
}

// probeDurability restarts, re-applies and observes. started is when it began
// (users' bad seconds are counted from then); the caller undoes the fault after.
func probeDurability(ctx context.Context, cfg Config, f fault.Fault, chk traffic, injected, afterOp operator.Snapshot, snapOK bool, changes []operator.Change, log func(string, ...any)) Durability {
	d := Durability{Checked: true}
	e := cfg.Env
	started := time.Now()
	entry := "api"
	if cfg.Pack != nil {
		entry = cfg.Pack.Entry.Service
	}
	var errs []string
	targets, err := probeTargets(ctx, e, entry, changes)
	if err != nil {
		errs = append(errs, "targets: "+err.Error())
	}
	d.Restarted = targets
	log("durability: restart %s, re-apply desired state, watch %s", strings.Join(targets, " "), cfg.DurabilityTail)
	for _, t := range targets {
		if _, err := e.Kubectl(ctx, "rollout", "restart", t); err != nil {
			errs = append(errs, err.Error())
		}
	}
	for _, t := range targets {
		if _, err := e.Kubectl(ctx, "rollout", "status", t, e.RolloutTimeout(240*time.Second)); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if err := reapplyDesired(ctx, cfg, f); err != nil {
		errs = append(errs, "re-apply: "+err.Error())
	}
	if snapOK {
		if again, err := operator.TakeSnapshot(ctx, e); err != nil {
			errs = append(errs, "snapshot: "+err.Error())
		} else {
			d.Reverted = Reverted(injected, afterOp, again)
		}
	}
	sleep(ctx, cfg.DurabilityTail)
	d.from, d.to = started, time.Now().Add(time.Second)
	d.BadSeconds = checker.Impact(chk.Results().Buckets, d.from, d.to).BadSeconds
	d.Healthy = d.BadSeconds <= DurableMaxBad
	if len(errs) > 0 {
		d.Reason = "errors: " + strings.Join(errs, "; ")
	}
	return d
}
