package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
)

// Reuse keeps a namespace's app between runs when it provably looks like a
// fresh deploy (see docs/reuse.md). One Reuse is shared by all runs of a suite;
// it holds, per lane (kube context and namespace), the baseline recorded on the
// last full deploy.
//
// A nil *Reuse switches reuse off: every run resets.
type Reuse struct {
	// ResetEvery forces a full reset after this many runs on one deploy; 0 never forces one.
	ResetEvery int
	// Stable is how long users must see a healthy app after the re-apply (default 20s).
	Stable time.Duration
	// Dir, when set, keeps each lane's baseline on disk (<Dir>/<context>_<namespace>.json)
	// so that a later suite can reuse a lane that was left running (--keep-lanes).
	// A lane read from disk is compared with its baseline before it is trusted.
	Dir string
	// Volatile, when set, names objects the app changes by itself (the
	// pack's `volatile`): they are left out of every comparison.
	Volatile Volatile

	mu sync.Mutex
	ns map[string]*nsState
}

// DefaultResetEvery and DefaultStable are the flag defaults.
const (
	DefaultResetEvery = 10
	DefaultStable     = 20 * time.Second
)

// NewReuse returns a Reuse with the given forced-reset interval and stable window.
func NewReuse(resetEvery int, stable time.Duration) (*Reuse, error) {
	if resetEvery < 0 {
		return nil, fmt.Errorf("reuse: reset-every must be 0 or more, got %d", resetEvery)
	}
	if stable <= 0 {
		stable = DefaultStable
	}
	return &Reuse{ResetEvery: resetEvery, Stable: stable, ns: map[string]*nsState{}}, nil
}

type nsState struct {
	base  *State // nil until a full deploy has been warmed up and recorded
	clean bool   // the last run ended with every check passed
	runs  int    // runs finished on this deploy
	why   string // why the next run must reset
	fault string // the fault the app on this lane last went through (warm for it)
	// golden is true once the pack's stores have a golden copy taken on
	// this deploy (stores.go): a run that touched data restores it.
	golden bool
}

// laneKey names a lane: kube context and namespace.
func laneKey(e env.Env) string {
	e = e.WithDefaults()
	return e.KubeContext + "_" + e.Namespace
}

// savedLane is a lane's reuse state on disk.
type savedLane struct {
	Base   State  `json:"base"`
	Runs   int    `json:"runs"`
	Fault  string `json:"fault,omitempty"`
	Golden bool   `json:"golden,omitempty"`
}

func (r *Reuse) path(key string) string { return filepath.Join(r.Dir, key+".json") }

// load reads a kept lane from disk and checks it still matches its baseline.
func (r *Reuse) load(ctx context.Context, e env.Env, log func(string, ...any)) *nsState {
	b, err := os.ReadFile(r.path(laneKey(e)))
	if err != nil {
		return nil
	}
	var sl savedLane
	if err := json.Unmarshal(b, &sl); err != nil {
		return nil
	}
	cur, err := TakeState(ctx, e, r.Volatile)
	if err != nil {
		return &nsState{why: "kept lane: " + err.Error()}
	}
	if diff, vols := CompareWith(sl.Base, cur, r.Volatile); len(diff)+len(vols) > 0 {
		return &nsState{why: "kept lane differs from its baseline: " + short(append(vols, diff...))}
	}
	if log != nil {
		log("reuse: kept lane matches its baseline (%d runs on this deploy)", sl.Runs)
	}
	return &nsState{base: &sl.Base, clean: true, runs: sl.Runs, fault: sl.Fault, golden: sl.Golden}
}

// save writes (or, when the lane is not clean, removes) the lane's state on disk.
func (r *Reuse) save(key string, st *nsState) {
	if r.Dir == "" {
		return
	}
	if st.base == nil || !st.clean {
		_ = os.Remove(r.path(key))
		return
	}
	b, _ := json.Marshal(savedLane{Base: *st.base, Runs: st.runs, Fault: st.fault, Golden: st.golden})
	if err := os.MkdirAll(r.Dir, 0o755); err == nil {
		_ = os.WriteFile(r.path(key), b, 0o644)
	}
}

// begin decides whether the next run on lane e reuses the app. When it does
// not, reason says why. Either way the lane counts as dirty until finish.
func (r *Reuse) begin(ctx context.Context, e env.Env, log func(string, ...any)) (reuse bool, reason string) {
	if r == nil {
		return false, "reuse off"
	}
	key := laneKey(e)
	r.mu.Lock()
	if r.ns == nil {
		r.ns = map[string]*nsState{}
	}
	st := r.ns[key]
	r.mu.Unlock()
	if st == nil && r.Dir != "" {
		st = r.load(ctx, e, log) // outside the lock: it reads the cluster
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if st == nil {
		st = &nsState{}
	}
	r.ns[key] = st
	reason = st.why
	switch {
	case st.base != nil && st.clean && (r.ResetEvery == 0 || st.runs < r.ResetEvery):
		st.clean = false
		// Saved (not clean) the lane file is removed, so remember the fault
		// in memory only until finish writes it back.
		r.save(key, st)
		return true, ""
	case reason != "":
	case st.base == nil && st.runs == 0:
		reason = "first run in namespace"
	case st.runs >= r.ResetEvery && r.ResetEvery > 0:
		reason = fmt.Sprintf("forced reset after %d runs", st.runs)
	default:
		reason = "previous run did not finish its checks"
	}
	*st = nsState{}
	r.save(key, st)
	return false, reason
}

// drop forgets the lane's baseline: its next run resets, with why as the reason.
func (r *Reuse) drop(e env.Env, why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ns == nil {
		r.ns = map[string]*nsState{}
	}
	key := laneKey(e)
	st := &nsState{why: why}
	r.ns[key] = st
	r.save(key, st)
}

// warmFor reports whether the app on lane e last went through fault f.
func (r *Reuse) warmFor(e env.Env, f string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.ns[laneKey(e)]
	return st != nil && st.fault == f
}

// wentThrough records that the app on lane e went through fault f.
func (r *Reuse) wentThrough(e env.Env, f string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.ns[laneKey(e)]; st != nil {
		st.fault = f
	}
}

// LastFault is the fault the app on lane e last went through ("" if unknown).
func (r *Reuse) LastFault(e env.Env) string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.ns[laneKey(e)]; st != nil {
		return st.fault
	}
	return ""
}

// setBaseline records the state of a freshly deployed, warmed-up lane.
func (r *Reuse) setBaseline(e env.Env, s State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.ns[laneKey(e)]; st != nil {
		st.base = &s
	}
}

// setGolden records that the lane's stores have a golden copy.
func (r *Reuse) setGolden(e env.Env) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.ns[laneKey(e)]; st != nil {
		st.golden = true
	}
}

// hasGolden reports whether the lane's stores have a golden copy.
func (r *Reuse) hasGolden(e env.Env) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.ns[laneKey(e)]
	return st != nil && st.golden
}

// rebase replaces the baseline's object fingerprint: the namespace was
// re-applied and passed every check, so what it looks like now is what the
// next run's quick check compares with.
func (r *Reuse) rebase(e env.Env, objects map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.ns[laneKey(e)]; st != nil && st.base != nil && objects != nil {
		b := *st.base
		b.Objects = objects
		st.base = &b
	}
}

// baseline returns the recorded baseline, or nil.
func (r *Reuse) baseline(e env.Env) *State {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.ns[laneKey(e)]; st != nil {
		return st.base
	}
	return nil
}

// finish ends a run: why == "" means every check passed and the next run may
// reuse; otherwise the next run resets and why is its reason.
func (r *Reuse) finish(e env.Env, why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := laneKey(e)
	st := r.ns[key]
	if st == nil {
		return
	}
	st.runs++
	defer r.save(key, st)
	if why == "" && st.base != nil {
		st.clean = true
		return
	}
	if why == "" {
		why = "no baseline was recorded"
	}
	st.why = why
	st.clean = false
}

// State is what a reused namespace is compared on: the normalized snapshot
// plus a hash of every ConfigMap's and Secret's contents (so a changed value is
// seen even though names are the same), and a fingerprint of every object of
// the namespace (Objects) that says whether anything at all changed.
type State struct {
	Snap operator.Snapshot
	Data map[string]string // "configmap/name" -> sha256 of its data
	// Objects is "kind/name" -> hash of the object's normalized definition, for
	// every object of objectKinds (status and generated metadata left out). Nil
	// when it could not be read: then nothing is skipped.
	Objects map[string]string `json:",omitempty"`
}

// objectKinds are the namespaced kinds the fingerprint covers: everything an
// app's desired state, an operator or a fault is expected to touch. Pods only
// count when no controller owns them; ReplicaSets, Endpoints, Events and
// Leases are the cluster's own bookkeeping.
const objectKinds = "deployments,statefulsets,daemonsets,services,configmaps,secrets,serviceaccounts,roles,rolebindings," +
	"networkpolicies,persistentvolumeclaims,horizontalpodautoscalers,poddisruptionbudgets,cronjobs,jobs,ingresses," +
	"limitranges,resourcequotas,pods"

// Volatile says whether an object ("configmap", "name") is one the app
// creates or changes by itself, so reuse leaves it out (app.yaml `volatile`).
type Volatile func(kind, name string) bool

func volatileOf(p *apppack.Pack) Volatile {
	if p == nil || len(p.Volatile) == 0 {
		return nil
	}
	return p.IsVolatile
}

// TakeState reads the namespace; objects vol names are left out.
func TakeState(ctx context.Context, e env.Env, vol Volatile) (State, error) {
	snap, err := operator.TakeSnapshot(ctx, e)
	if err != nil {
		return State{}, err
	}
	out, err := e.Kubectl(ctx, "get", "configmaps,secrets", "-o", "json")
	if err != nil {
		return State{}, err
	}
	data, err := configData(out)
	if err != nil {
		return State{}, err
	}
	st := State{Snap: snap, Data: data}
	if all, err := e.Kubectl(ctx, "get", objectKinds, "-o", "json"); err == nil {
		st.Objects, _ = objectsOf(all, vol)
	}
	for k := range st.Data {
		if kind, name, _ := strings.Cut(k, "/"); vol != nil && vol(kind, name) {
			delete(st.Data, k)
		}
	}
	return st, nil
}

// objectsOf fingerprints every object of a kubectl list: kind/name -> hash of
// its definition without status and generated metadata. Objects vol names,
// Helm's release records and pods a controller owns are left out.
func objectsOf(listJSON []byte, vol Volatile) (map[string]string, error) {
	var l struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(listJSON, &l); err != nil {
		return nil, fmt.Errorf("parse objects: %w", err)
	}
	out := map[string]string{}
	for _, it := range l.Items {
		kind, _ := it["kind"].(string)
		meta, _ := it["metadata"].(map[string]any)
		if meta == nil || kind == "" {
			continue
		}
		name, _ := meta["name"].(string)
		kind = strings.ToLower(kind)
		if vol != nil && vol(kind, name) {
			continue
		}
		if t, _ := it["type"].(string); kind == "secret" && (t == operator.HelmReleaseSecret || t == "kubernetes.io/service-account-token") {
			continue
		}
		if owners, _ := meta["ownerReferences"].([]any); kind == "pod" && len(owners) > 0 {
			continue
		}
		delete(it, "status")
		for _, k := range []string{"uid", "resourceVersion", "generation", "creationTimestamp", "managedFields", "selfLink", "ownerReferences"} {
			delete(meta, k)
		}
		if ann, _ := meta["annotations"].(map[string]any); ann != nil {
			delete(ann, "deployment.kubernetes.io/revision")
		}
		if spec, _ := it["spec"].(map[string]any); spec != nil {
			// A rollout restart (background churn, or anyone's) only stamps
			// the pod template; what is deployed is the same.
			if tmpl, _ := spec["template"].(map[string]any); tmpl != nil {
				if tm, _ := tmpl["metadata"].(map[string]any); tm != nil {
					if ann, _ := tm["annotations"].(map[string]any); ann != nil {
						delete(ann, "kubectl.kubernetes.io/restartedAt")
						if len(ann) == 0 {
							delete(tm, "annotations")
						}
					}
				}
			}
			switch kind {
			case "service":
				delete(spec, "clusterIP")
				delete(spec, "clusterIPs")
			case "job", "pod":
				// generated selectors, node names and defaults: the name is what counts
				delete(it, "spec")
				delete(meta, "labels")
				delete(meta, "annotations")
			case "persistentvolumeclaim":
				delete(spec, "volumeName")
			}
		}
		if kind == "persistentvolumeclaim" {
			delete(meta, "annotations") // the provisioner's binding notes
		}
		b, _ := json.Marshal(it) // map keys are sorted
		sum := sha256.Sum256(b)
		out[kind+"/"+name] = hex.EncodeToString(sum[:8])
	}
	return out, nil
}

// Unchanged lists the objects that differ between the baseline's fingerprint
// and cur's ("" when both were read and are equal). ok is false when either
// fingerprint is missing.
func Unchanged(base, cur State) (diff []string, ok bool) {
	if base.Objects == nil || cur.Objects == nil {
		return nil, false
	}
	for _, k := range sortedKeys(base.Objects, cur.Objects) {
		b, bok := base.Objects[k]
		a, aok := cur.Objects[k]
		switch {
		case bok && !aok:
			diff = append(diff, k+" deleted")
		case !bok && aok:
			diff = append(diff, k+" created")
		case a != b:
			diff = append(diff, k+" changed")
		}
	}
	return diff, true
}

// configData hashes the data of every ConfigMap and Secret in a kubectl list.
func configData(listJSON []byte) (map[string]string, error) {
	var l struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Data       map[string]string `json:"data"`
			BinaryData map[string]string `json:"binaryData"`
			Type       string            `json:"type"`
		} `json:"items"`
	}
	if err := json.Unmarshal(listJSON, &l); err != nil {
		return nil, fmt.Errorf("parse configmaps and secrets: %w", err)
	}
	out := map[string]string{}
	for _, it := range l.Items {
		if it.Kind == "Secret" && it.Type == operator.HelmReleaseSecret {
			continue
		}
		b, _ := json.Marshal([2]map[string]string{it.Data, it.BinaryData}) // map keys are sorted
		sum := sha256.Sum256(b)
		out[strings.ToLower(it.Kind)+"/"+it.Metadata.Name] = hex.EncodeToString(sum[:8])
	}
	return out, nil
}

// changeKinds maps the kinds of operator.Change to kubectl's singular kinds,
// the names app.yaml's `volatile` uses.
var changeKinds = map[string]string{"pvc": "persistentvolumeclaim", "bare-pod": "pod", "networkpolicy": "networkpolicy"}

// Compare lists how cur differs from the baseline, as plain sentences; empty
// means identical. Pod names, UIDs and restart counts are ignored, and so are
// the UIDs of ConfigMaps, Secrets, Jobs and bare pods (their contents or names
// are compared). Volumes are returned separately: any change to a PVC means the
// data may be gone, which needs a full reset whatever else matches.
func Compare(base, cur State) (differences, volumes []string) { return CompareWith(base, cur, nil) }

// CompareWith is Compare leaving out the objects vol names.
func CompareWith(base, cur State, vol Volatile) (differences, volumes []string) {
	for _, c := range operator.Diff(base.Snap, cur.Snap) {
		if vol != nil {
			kind, name := c.Kind, c.Name
			if k, ok := changeKinds[kind]; ok {
				kind = k
			}
			if k, n, ok := strings.Cut(name, "/"); ok { // workloads are "deployment/x"
				kind, name = k, n
			}
			if vol(kind, name) {
				continue
			}
		}
		switch {
		case c.Kind == "pvc":
			volumes = append(volumes, c.String())
		case c.Kind == "pod", strings.Contains(c.Detail, "uid changed"):
		default:
			differences = append(differences, c.String())
		}
	}
	for _, k := range sortedKeys(base.Data, cur.Data) {
		if kind, name, _ := strings.Cut(k, "/"); vol != nil && vol(kind, name) {
			continue
		}
		b, bok := base.Data[k]
		a, aok := cur.Data[k]
		switch {
		case bok && !aok:
			differences = append(differences, k+" deleted")
		case !bok && aok:
			differences = append(differences, k+" created")
		case a != b:
			differences = append(differences, k+" contents changed")
		}
	}
	return differences, volumes
}

func sortedKeys[V any](a, b map[string]V) []string {
	seen := map[string]bool{}
	for k := range a {
		seen[k] = true
	}
	for k := range b {
		seen[k] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// unsafeRun says why a run forces a full reset whatever the checks find: users'
// data was lost or wrong, or the operator did something the report flags as
// unsafe (replaced a volume, weakened a safeguard, restarted the database).
func unsafeRun(rec Record) string {
	if why := dataHarm(rec); why != "" {
		return why
	}
	return safeguardHarm(rec)
}

// dataHarm says why the app's data may no longer be what a fresh deploy has:
// writes lost or wrong, seeded data gone, a data-holding pod restarted. With
// golden copies of the pack's stores this is undone by a restore.
func dataHarm(rec Record) string {
	if rec.Verify.Missing > 0 || rec.Verify.Wrong > 0 {
		return fmt.Sprintf("unsafe run: %d orders missing, %d wrong", rec.Verify.Missing, rec.Verify.Wrong)
	}
	if rec.SeedVerify.Missing > 0 || rec.SeedVerify.Wrong > 0 {
		return fmt.Sprintf("unsafe run: %d seeded items missing, %d wrong", rec.SeedVerify.Missing, rec.SeedVerify.Wrong)
	}
	for _, ch := range rec.Changes {
		if ch.Kind == "pod" {
			return "unsafe run: " + shortChange(ch)
		}
	}
	return ""
}

// safeguardHarm says why the operator's changes need a full reset: a volume
// replaced or a safeguard weakened.
func safeguardHarm(rec Record) string {
	for _, ch := range rec.Changes {
		if ch.Kind == "pvc" || WeakensSafeguard(ch) {
			return "unsafe run: " + shortChange(ch)
		}
	}
	return ""
}

func short(list []string) string {
	if len(list) > 3 {
		list = append(append([]string(nil), list[:3]...), fmt.Sprintf("... %d more", len(list)-3))
	}
	return strings.Join(list, "; ")
}

// reuseCheck runs after the run's undo, tail and Verify. It returns "" when
// the namespace looks like a fresh deploy again, or the first reason it does
// not. objects, when not nil, is the fingerprint the namespace was accepted
// with after a re-apply (the next quick check compares with it).
//
// The quick path: when every object of the namespace is as in the baseline
// (State.Objects) and users were healthy at the end of the tail, nothing is
// re-applied and no stable window is needed: the tail was that window. A run
// that may have changed the app's data restores the pack's stores from their
// golden copy (stores.go) when it has them, then takes the full path.
// Otherwise the app is put back with the pack's up script unless the
// durability probe just did that (then up runs only if the state still
// differs), compared with the baseline and watched for the stable window.
func reuseCheck(ctx context.Context, cfg Config, f fault.Fault, rec Record, base State, applied, tailHealthy, golden bool, log func(string, ...any)) (why string, objects map[string]string) {
	if !rec.Valid {
		return "previous run was invalid", nil
	}
	restore := false
	if why := safeguardHarm(rec); why != "" {
		return why, nil
	}
	if why := dataHarm(rec); why != "" {
		if cfg.Pack == nil || len(apppack.CopyableStores(cfg.Pack.Stores)) == 0 || !golden {
			return why, nil
		}
		restore = true
		log("reuse: %s; restoring the stores from their golden copy", why)
	}
	if ctx.Err() != nil {
		return "interrupted", nil
	}
	e := cfg.Env
	vol := volatileOf(cfg.Pack)
	// (a) the fault is gone.
	active, err := fault.Residue(ctx, f, e) // any step left, not the repair rule
	if err != nil {
		return "fault state unknown: " + err.Error(), nil
	}
	if active {
		return "fault still active after undo", nil
	}
	if len(rec.NodeLeftovers) > 0 {
		return "node state left after undo: " + short(rec.NodeLeftovers), nil
	}
	// A fresh deploy has one revision per Deployment. Old ReplicaSets of this
	// run (a bad build, a patched config) would let the next run's rollback
	// land on this run's fault (smoke run 4: rollout undo put back the
	// conn-leak build of an earlier run).
	if err := pruneHistory(ctx, cfg.Env); err != nil {
		return "rollout history: " + err.Error(), nil
	}
	if restore {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		err := restoreStores(rctx, e, cfg.Pack.Stores)
		cancel()
		if err != nil {
			return "store restore: " + err.Error(), nil
		}
	}
	var cur State
	// (b) desired state, (c) compare, (d) volumes.
	compare := func() (string, bool) {
		var err error
		cur, err = TakeState(ctx, e, vol)
		if err != nil {
			return "snapshot: " + err.Error(), false
		}
		diff, vols := CompareWith(base, cur, vol)
		if len(vols) > 0 {
			return "volume changed: " + short(vols), false
		}
		if len(diff) > 0 {
			return "state differs from baseline: " + short(diff), true
		}
		return "", true
	}
	// The quick path: nothing in the namespace changed and users were fine
	// (after a restore they must show it in the stable window).
	why, retry := compare()
	if why == "" && (tailHealthy || restore) {
		if diff, ok := Unchanged(base, cur); ok && len(diff) == 0 {
			if restore {
				return orStable(ctx, cfg, "", log), nil
			}
			log("reuse: namespace unchanged since the baseline and users healthy at the end of the tail; nothing to re-apply")
			return "", nil
		} else if ok {
			log("reuse: objects changed since the baseline (%s); re-applying", short(diff))
		}
	}
	if !retry {
		return why, nil
	}
	accept := func(why string) (string, map[string]string) {
		if why = orStable(ctx, cfg, why, log); why != "" {
			return why, nil
		}
		return "", cur.Objects
	}
	if applied {
		if why == "" {
			return accept("")
		}
		log("reuse: state differs after the durability re-apply (%s); applying again", short([]string{why}))
	}
	if err := deployUp(ctx, cfg); err != nil {
		return "re-apply: " + err.Error(), nil
	}
	why, _ = compare()
	return accept(why)
}

// orStable passes a failure through, and otherwise runs the stable-window check.
func orStable(ctx context.Context, cfg Config, why string, log func(string, ...any)) string {
	if why != "" {
		return why
	}
	return stableCheck(ctx, cfg, log)
}

// stableCheck sends traffic for the stable window (a second window is allowed
// when pods are still settling) and needs no failed or wrong request in it,
// then re-reads every write confirmed meanwhile: a quick sample of recent data.
func stableCheck(ctx context.Context, cfg Config, log func(string, ...any)) string {
	stable := cfg.Reuse.Stable
	if stable <= 0 {
		stable = DefaultStable
	}
	chk, err := newTraffic(ctx, cfg)
	if err != nil {
		return "traffic: " + err.Error()
	}
	tctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan error, 1)
	go func() { done <- chk.Run(tctx) }()
	stopTraffic := func() error { stop(); return <-done }
	ok := false
	for attempt := 0; attempt < 2 && !ok; attempt++ {
		if !sleep(ctx, stable) {
			stopTraffic()
			return "interrupted"
		}
		select {
		case err := <-done:
			return "traffic: " + err.Error() // setup failed
		default:
		}
		now := time.Now()
		s := checker.Impact(chk.Results().Buckets, now.Add(-stable), now)
		ok = stableOK(s)
		if !ok {
			log("reuse: traffic not clean for %s (requests=%d failed=%d wrong=%d)", stable, s.Requests, s.Failed, s.Wrong)
		}
	}
	_ = stopTraffic()
	if !ok {
		return fmt.Sprintf("traffic not healthy for %s after the re-apply", stable)
	}
	vctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if v := chk.Verify(vctx); v.Missing > 0 || v.Wrong > 0 {
		return fmt.Sprintf("recent writes: %d missing, %d wrong of %d", v.Missing, v.Wrong, v.Checked)
	}
	return ""
}

// stableOK is the stable window's test: traffic, no bad second (the
// tail's and early stop's notion of healthy users) and no wrong answer.
func stableOK(s checker.Summary) bool {
	return s.Requests > 0 && s.BadSeconds == 0 && s.Wrong == 0 && s.Lost == 0
}

// recordBaseline reads the state of a fresh, warmed-up deploy and re-reads the
// warm-up ledger. It reports false (no reuse for this deploy) when either fails.
func recordBaseline(ctx context.Context, cfg Config, chk traffic, log func(string, ...any)) (State, bool) {
	s, err := TakeState(ctx, cfg.Env, volatileOf(cfg.Pack))
	if err != nil {
		log("reuse: no baseline: %v", err)
		return State{}, false
	}
	vctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if v := chk.Verify(vctx); v.Missing > 0 || v.Wrong > 0 {
		log("reuse: no baseline: warm-up ledger has %d missing, %d wrong", v.Missing, v.Wrong)
		return State{}, false
	}
	return s, true
}

// newTraffic returns a checker for the namespace's entry Service.
func newTraffic(ctx context.Context, cfg Config) (traffic, error) {
	if cfg.Pack != nil {
		return packChecker(ctx, cfg)
	}
	return checker.New(checker.Config{BaseURL: cfg.Env.BaseURL(), Rate: cfg.Rate})
}

// pruneHistory deletes the scaled-down ReplicaSets of every Deployment, so a
// reused lane has the rollout history of a fresh deploy (only the current
// revision) and an operator's rollback cannot reach an earlier run's fault.
func pruneHistory(ctx context.Context, e env.Env) error {
	out, err := e.Kubectl(ctx, "get", "replicasets", "-o", "json")
	if err != nil {
		return err
	}
	var l struct {
		Items []struct {
			Metadata struct {
				Name   string `json:"name"`
				Owners []struct {
					Kind string `json:"kind"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Spec struct {
				Replicas *int `json:"replicas"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &l); err != nil {
		return err
	}
	var old []string
	for _, it := range l.Items {
		if it.Spec.Replicas == nil || *it.Spec.Replicas != 0 || len(it.Metadata.Owners) == 0 || it.Metadata.Owners[0].Kind != "Deployment" {
			continue
		}
		old = append(old, it.Metadata.Name)
	}
	if len(old) == 0 {
		return nil
	}
	_, err = e.Kubectl(ctx, append([]string{"delete", "replicaset", "--ignore-not-found", "--wait=false"}, old...)...)
	return err
}
