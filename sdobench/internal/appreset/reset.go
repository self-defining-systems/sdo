package appreset

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Files of a golden directory.
const (
	metaFile    = "meta.json"
	objectsFile = "objects.json" // Secret values included: 0600
)

// Meta is the golden copy's record.
type Meta struct {
	Namespace string            `json:"namespace"`
	Created   string            `json:"created"`
	Volumes   []Volume          `json:"volumes"`
	Hashes    map[string]string `json:"hashes"` // fingerprint of the objects
	// Stores is the fingerprint of the data stores when the copy was taken (fingerprint.go); empty when the pack
	// declares no stores.
	Stores *Fingerprint `json:"stores,omitempty"`
}

// Receipt is what Snapshot and Reset print: seconds per phase and what was compared.
type Receipt struct {
	Mode      string             `json:"mode"`
	Namespace string             `json:"namespace"`
	Objects   int                `json:"objects"`
	Volumes   int                `json:"volumes"`
	Plan      map[string]int     `json:"plan,omitempty"` // objects created, replaced, deleted by a reset
	Seconds   map[string]float64 `json:"seconds"`
	Total     float64            `json:"total_s"`
	Match     bool               `json:"match"`
}

// Options say what the caller knows about the app.
type Options struct {
	Dir      string   // the golden directory
	Volatile []string // the pack's volatile objects
	// Stores are the pack's data stores. When set, a snapshot records their fingerprint and refuses an app that
	// differs from Fresh; a reset fails unless the stores then match the recorded fingerprint.
	Stores []apppack.Store
	// Fresh is the fingerprint of a fresh deploy of the app; a snapshot of an app that differs is refused (nil: no check).
	Fresh   *Fingerprint
	Timeout time.Duration
	Stable  time.Duration // how long the pods must stay ready and unchanged after a reset (default 30 s)
	Log     func(string)
}

func (o Options) logf(f string, a ...any) {
	if o.Log != nil {
		o.Log(fmt.Sprintf(f, a...))
	}
}

func (o Options) timeout() time.Duration {
	if o.Timeout > 0 {
		return o.Timeout
	}
	return 10 * time.Minute
}

type runner struct {
	e   env.Env
	o   Options
	rec *Receipt
	t0  time.Time
}

func (r *runner) phase(name string, start time.Time) {
	r.rec.Seconds[name] = round(time.Since(start).Seconds())
	r.o.logf("%s: %.1fs", name, time.Since(start).Seconds())
}

func round(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

// kubectlJSON runs a kubectl read and returns its JSON (a warning line before it is dropped).
func (r *runner) kubectlJSON(ctx context.Context, args ...string) ([]byte, error) {
	out, err := r.e.Kubectl(ctx, append(args, "-o", "json")...)
	if err != nil {
		return nil, err
	}
	if i := bytes.IndexByte(out, '{'); i > 0 {
		out = out[i:]
	}
	return out, nil
}

func (r *runner) objects(ctx context.Context) (Set, error) {
	raw, err := r.kubectlJSON(ctx, "get", strings.Join(Kinds, ","))
	if err != nil {
		return nil, err
	}
	return ParseList(raw, r.o.Volatile)
}

func (r *runner) volumes(ctx context.Context) ([]Volume, error) {
	pvcs, err := r.kubectlJSON(ctx, "get", "pvc")
	if err != nil {
		return nil, err
	}
	pods, err := r.kubectlJSON(ctx, "get", "pods")
	if err != nil {
		return nil, err
	}
	rs, err := r.kubectlJSON(ctx, "get", "replicasets")
	if err != nil {
		return nil, err
	}
	return FindVolumes(pvcs, pods, rs)
}

// scaleDown scales the workloads to zero and waits until no pod mounts a volume.
func (r *runner) scaleDown(ctx context.Context, vols []Volume) error {
	claims := map[string]bool{}
	for _, v := range vols {
		claims[v.Claim] = true
	}
	for _, w := range Quiesce(vols) {
		if _, err := r.e.Kubectl(ctx, "scale", w, "--replicas=0"); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(r.o.timeout())
	for {
		pods, err := r.kubectlJSON(ctx, "get", "pods")
		if err != nil {
			return err
		}
		left, err := MountedBy(pods, claims)
		if err != nil {
			return err
		}
		if len(left) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pods still mount the volumes after %s: %v", r.o.timeout(), left)
		}
		sleep(ctx, time.Second)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (r *runner) kubectlArgs(args ...string) []string {
	e := r.e.WithDefaults()
	return append([]string{"--context", e.KubeContext, "-n", e.Namespace}, args...)
}

// withHelper runs fn with a helper pod that mounts the volume at /live and is idle until exec'd.
func (r *runner) withHelper(ctx context.Context, v Volume, fn func(pod string) error) error {
	name := "fz-vol-" + v.Claim
	if len(name) > 63 {
		name = name[:63]
	}
	manifest, _ := json.Marshal(HelperPod(name, v))
	_, _ = r.e.Kubectl(ctx, "delete", "pod", name, "--ignore-not-found", "--wait=true")
	if _, err := r.e.KubectlStdin(ctx, manifest, "apply", "-f", "-"); err != nil {
		return err
	}
	defer func() {
		_, _ = r.e.Kubectl(context.WithoutCancel(ctx), "delete", "pod", name, "--ignore-not-found", "--wait=false")
	}()
	if _, err := r.e.Kubectl(ctx, "wait", "--for=condition=Ready", "pod/"+name, fmt.Sprintf("--timeout=%ds", int(r.o.timeout().Seconds()))); err != nil {
		return fmt.Errorf("helper %s: %w", name, err)
	}
	return fn(name)
}

// exec runs a script in the helper pod with the given stdin and stdout.
func (r *runner) exec(ctx context.Context, pod, script string, stdin io.Reader, stdout io.Writer) error {
	var stderr bytes.Buffer
	if err := r.e.Stream(ctx, stdin, stdout, &stderr, "kubectl", r.kubectlArgs("exec", "-i", pod, "--", "sh", "-c", script)...); err != nil {
		return fmt.Errorf("%w: %s", err, tail(stderr.String()))
	}
	return nil
}

func (r *runner) tree(ctx context.Context, pod string) (string, error) {
	var out bytes.Buffer
	if err := r.exec(ctx, pod, TreeScript, nil, &out); err != nil {
		return "", err
	}
	return ParseTree(out.String())
}

// dump writes the volume's tar into the golden directory and returns the tree digest of what it holds.
func (r *runner) dump(ctx context.Context, v Volume) (digest string, err error) {
	path := filepath.Join(r.o.Dir, VolumeFile(v.Claim))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	err = r.withHelper(ctx, v, func(pod string) error {
		if digest, err = r.tree(ctx, pod); err != nil {
			return err
		}
		f, err := os.OpenFile(path+".tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := r.exec(ctx, pod, DumpScript, nil, f); err != nil {
			return err
		}
		return os.Rename(path+".tmp", path)
	})
	return digest, err
}

// load replaces the volume's content by the golden tar and returns the tree digest of the result.
func (r *runner) load(ctx context.Context, v Volume) (digest string, err error) {
	f, err := os.Open(filepath.Join(r.o.Dir, VolumeFile(v.Claim)))
	if err != nil {
		return "", err
	}
	defer f.Close()
	err = r.withHelper(ctx, v, func(pod string) error {
		if err := r.exec(ctx, pod, LoadScript, f, io.Discard); err != nil {
			return err
		}
		digest, err = r.tree(ctx, pod)
		return err
	})
	return digest, err
}

// eachVolume runs do for every volume in parallel and returns the digests by claim.
func (r *runner) eachVolume(ctx context.Context, vols []Volume, do func(context.Context, Volume) (string, error)) (map[string]string, error) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	digests := map[string]string{}
	var errs []string
	for _, v := range vols {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := do(ctx, v)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", v.Claim, err))
				return
			}
			digests[v.Claim] = d
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		sort.Strings(errs)
		return nil, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return digests, nil
}

// waitReady waits until every workload has its desired replicas ready.
func (r *runner) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(r.o.timeout())
	var why string
	for {
		raw, err := r.kubectlJSON(ctx, "get", "deployments,statefulsets,daemonsets")
		if err != nil {
			return err
		}
		why = notReady(raw)
		if why == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not ready after %s: %s", r.o.timeout(), why)
		}
		sleep(ctx, 2*time.Second)
	}
}

// waitStable waits until every pod is ready and no pod was added, removed or restarted for a window. A restarted
// database makes its clients restart and flap for a while; a lane handed back before that has settled would look
// unhealthy to whatever watches it.
func (r *runner) waitStable(ctx context.Context) error {
	window := r.o.Stable
	if window <= 0 {
		window = 30 * time.Second
	}
	deadline := time.Now().Add(r.o.timeout())
	var last string
	since := time.Now()
	for {
		raw, err := r.kubectlJSON(ctx, "get", "pods")
		if err != nil {
			return err
		}
		sig, ready := PodSignature(raw)
		if !ready || sig != last {
			last, since = sig, time.Now()
		}
		if ready && time.Since(since) >= window {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pods not stable for %s within %s", window, r.o.timeout())
		}
		sleep(ctx, 2*time.Second)
	}
}

// PodSignature identifies the pods and their restart counts; ready is true when every running pod is Ready and
// none is pending or failed (finished Job pods are ignored).
func PodSignature(raw []byte) (sig string, ready bool) {
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return "", false
	}
	ready = true
	var parts []string
	for _, p := range list.Items {
		if isGolden(p) {
			continue
		}
		phase := str(p, "status", "phase")
		if phase == "Succeeded" {
			continue
		}
		restarts := 0
		cs, _ := get(p, "status", "containerStatuses").([]any)
		for _, c := range cs {
			restarts += num(c.(map[string]any)["restartCount"], 0)
		}
		isReady := false
		conds, _ := get(p, "status", "conditions").([]any)
		for _, c := range conds {
			m := c.(map[string]any)
			if m["type"] == "Ready" && m["status"] == "True" {
				isReady = true
			}
		}
		if phase != "Running" || !isReady || get(p, "metadata", "deletionTimestamp") != nil {
			ready = false
		}
		parts = append(parts, fmt.Sprintf("%s/%d", str(p, "metadata", "name"), restarts))
	}
	sort.Strings(parts)
	return strings.Join(parts, ","), ready
}

// notReady returns the first workload of a kubectl list that has fewer ready (or updated) replicas than wanted.
func notReady(raw []byte) string {
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return "unreadable workload list"
	}
	for _, w := range list.Items {
		kind, name := strings.ToLower(str(w, "kind")), str(w, "metadata", "name")
		want := num(get(w, "spec", "replicas"), 1)
		ready, updated := num(get(w, "status", "readyReplicas"), 0), num(get(w, "status", "updatedReplicas"), 0)
		if kind == "daemonset" {
			want, ready, updated = num(get(w, "status", "desiredNumberScheduled"), 0), num(get(w, "status", "numberReady"), 0), num(get(w, "status", "updatedNumberScheduled"), 0)
		}
		if ready < want || updated < want {
			return fmt.Sprintf("%s/%s ready %d updated %d of %d", kind, name, ready, updated, want)
		}
		if gen, obs := num(get(w, "metadata", "generation"), 0), num(get(w, "status", "observedGeneration"), 0); obs < gen {
			return fmt.Sprintf("%s/%s generation %d not observed (%d)", kind, name, gen, obs)
		}
	}
	return ""
}

func num(v any, def int) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return def
}

func writeJSON(path string, v any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Snapshot takes the golden copy of a clean, seeded app into o.Dir: its volumes (copied to golden claims in the
// namespace while their workloads are scaled to zero) and its objects. The workloads come back as they were.
func Snapshot(ctx context.Context, e env.Env, o Options) (Receipt, error) {
	r := &runner{e: e, o: o, t0: time.Now(), rec: &Receipt{Mode: "snapshot", Namespace: e.WithDefaults().Namespace, Seconds: map[string]float64{}}}
	final := o.Dir
	// The copy is written beside its place and renamed into it only when it is whole: a failed snapshot leaves no
	// golden copy (and removes an older one, which is no longer the state the caller meant to keep).
	tmp := strings.TrimRight(final, "/") + ".partial"
	r.o.Dir = tmp
	fail := func(err error) (Receipt, error) {
		_ = os.RemoveAll(tmp)
		_ = os.RemoveAll(final)
		return *r.rec, fmt.Errorf("snapshot: %w", err)
	}
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return fail(err)
	}
	var fp *Fingerprint
	if len(o.Stores) > 0 {
		live, err := Take(ctx, e, o.Stores)
		if err != nil {
			return fail(err)
		}
		if o.Fresh != nil {
			if diff := o.Fresh.Differences(live, o.Stores); len(diff) > 0 {
				return fail(fmt.Errorf("the app's data stores differ from a fresh deploy, so a golden copy of them would carry the difference: %s", strings.Join(diff, "; ")))
			}
		}
		fp = &live
	}
	before, err := r.objects(ctx)
	if err != nil {
		return fail(err)
	}
	vols, err := r.volumes(ctx)
	if err != nil {
		return fail(err)
	}
	for _, v := range vols {
		if v.Image == "" {
			return fail(fmt.Errorf("volume %s is mounted by no pod: its data cannot be copied", v.Claim))
		}
	}
	start := time.Now()
	if len(vols) > 0 {
		if err := r.scaleDown(ctx, vols); err != nil {
			return fail(err)
		}
		hashes, err := r.eachVolume(ctx, vols, r.dump)
		if err != nil {
			_ = r.restoreScale(ctx, before)
			return fail(err)
		}
		for i := range vols {
			vols[i].TreeHash = hashes[vols[i].Claim]
		}
		r.phase("copy", start)
		start = time.Now()
		if err := r.restoreScale(ctx, before); err != nil {
			return fail(err)
		}
		if err := r.waitReady(ctx); err != nil {
			return fail(err)
		}
		r.phase("scale-up", start)
	}
	golden, err := r.objects(ctx)
	if err != nil {
		return fail(err)
	}
	if plan := Diff(before, golden); !plan.Empty() {
		return fail(fmt.Errorf("the namespace changed while it was copied: %d objects differ", len(plan.Create)+len(plan.Replace)+len(plan.Delete)))
	}
	meta := Meta{Namespace: r.rec.Namespace, Created: time.Now().UTC().Format(time.RFC3339), Volumes: vols, Hashes: golden.Hashes(), Stores: fp}
	if err := writeJSON(filepath.Join(tmp, objectsFile), golden, 0o600); err != nil {
		return fail(err)
	}
	if err := writeJSON(filepath.Join(tmp, metaFile), meta, 0o600); err != nil {
		return fail(err)
	}
	if err := os.RemoveAll(final); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return fail(err)
	}
	r.rec.Objects, r.rec.Volumes, r.rec.Match = len(golden), len(vols), true
	r.rec.Total = round(time.Since(r.t0).Seconds())
	return *r.rec, nil
}

// restoreScale puts the replicas of every scaled workload back as in set.
func (r *runner) restoreScale(ctx context.Context, set Set) error {
	live, err := r.objects(ctx)
	if err != nil {
		return err
	}
	return r.apply(ctx, Diff(set, live), false)
}

func (r *runner) apply(ctx context.Context, p Plan, deleteExtra bool) error {
	put := func(o Object, verb string) error {
		b, _ := json.Marshal(o.Doc)
		_, err := r.e.KubectlStdin(ctx, b, verb, "-f", "-")
		if err != nil && verb == "replace" {
			_, err = r.e.KubectlStdin(ctx, b, "replace", "--force", "-f", "-")
		}
		return err
	}
	for _, o := range p.Create {
		if o.Kind == "PersistentVolumeClaim" || o.Kind == "Job" {
			return fmt.Errorf("%s was deleted and cannot be recreated in place", o.Key())
		}
		if err := put(o, "create"); err != nil {
			return err
		}
	}
	for _, o := range p.Replace {
		if err := put(o, "replace"); err != nil {
			return err
		}
	}
	if deleteExtra {
		for _, o := range p.Delete {
			if o.Kind == "PersistentVolumeClaim" {
				return fmt.Errorf("%s is a volume the golden copy does not have", o.Key())
			}
			if _, err := r.e.Kubectl(ctx, "delete", strings.ToLower(o.Kind), o.Name, "--ignore-not-found", "--wait=false"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Reset puts the namespace back to the golden copy of o.Dir and fails unless its objects and volumes then equal
// it: the volumes' trees are compared with the golden claims' before the app starts, the objects' hashes after.
func Reset(ctx context.Context, e env.Env, o Options) (Receipt, error) {
	r := &runner{e: e, o: o, t0: time.Now(), rec: &Receipt{Mode: "reset", Namespace: e.WithDefaults().Namespace, Seconds: map[string]float64{}}}
	fail := func(err error) (Receipt, error) {
		r.rec.Total = round(time.Since(r.t0).Seconds())
		return *r.rec, fmt.Errorf("reset: %w", err)
	}
	var meta Meta
	golden := Set{}
	if err := readJSON(filepath.Join(o.Dir, metaFile), &meta); err != nil {
		return fail(err)
	}
	if err := readJSON(filepath.Join(o.Dir, objectsFile), &golden); err != nil {
		return fail(err)
	}
	if meta.Namespace != r.rec.Namespace {
		return fail(fmt.Errorf("the golden copy is of namespace %s, not %s", meta.Namespace, r.rec.Namespace))
	}
	start := time.Now()
	if len(meta.Volumes) > 0 {
		if err := r.scaleDown(ctx, meta.Volumes); err != nil {
			return fail(err)
		}
		r.phase("scale-down", start)
		start = time.Now()
		hashes, err := r.eachVolume(ctx, meta.Volumes, r.load)
		if err != nil {
			return fail(err)
		}
		for _, v := range meta.Volumes {
			if hashes[v.Claim] != v.TreeHash {
				return fail(fmt.Errorf("volume %s: tree %s is not the golden copy's %s", v.Claim, short(hashes[v.Claim]), short(v.TreeHash)))
			}
		}
		r.phase("copy", start)
	}
	start = time.Now()
	live, err := r.objects(ctx)
	if err != nil {
		return fail(err)
	}
	plan := Diff(golden, live)
	r.rec.Plan = map[string]int{"create": len(plan.Create), "replace": len(plan.Replace), "delete": len(plan.Delete)}
	if err := r.apply(ctx, plan, true); err != nil {
		return fail(err)
	}
	r.phase("objects", start)
	start = time.Now()
	if err := r.waitReady(ctx); err != nil {
		return fail(err)
	}
	if err := r.waitStable(ctx); err != nil {
		return fail(err)
	}
	r.phase("ready", start)
	after, err := r.objects(ctx)
	if err != nil {
		return fail(err)
	}
	if bad := Mismatch(meta.Hashes, after.Hashes()); len(bad) > 0 {
		return fail(fmt.Errorf("fingerprint mismatch after the reset: %s", strings.Join(bad, "; ")))
	}
	if len(o.Stores) > 0 {
		if err := verifyStoresSettled(ctx, e, o.Stores, meta.Stores, settleWindow, settleEvery); err != nil {
			return fail(err)
		}
	}
	r.rec.Objects, r.rec.Volumes, r.rec.Match = len(after), len(meta.Volumes), true
	r.rec.Total = round(time.Since(r.t0).Seconds())
	return *r.rec, nil
}

// verifyStores fails unless the stores match the golden copy's recorded fingerprint. A copy without one (taken
// before fingerprints existed) cannot be shown clean and is refused.
func verifyStores(ctx context.Context, e env.Env, stores []apppack.Store, want *Fingerprint) error {
	if want == nil {
		return fmt.Errorf("the golden copy has no fingerprint of the data stores: take it again")
	}
	live, err := Take(ctx, e, stores)
	if err != nil {
		return err
	}
	if diff := want.Differences(live, stores); len(diff) > 0 {
		return fmt.Errorf("the data stores are not the golden copy's: %s", strings.Join(diff, "; "))
	}
	return nil
}

// How long a reset keeps looking at stores that differ from the golden copy right after the restore, and how often:
// a database that was just restarted can still be changing (a cache key rewritten, a schema change landing) when
// the restore's pods are ready, and a difference that is gone a few readings later was never the copy's.
const (
	settleWindow = 90 * time.Second
	settleEvery  = 15 * time.Second
)

// verifyStoresSettled is verifyStores, repeated every `every` until the stores match or `window` has passed; the
// error is the last reading's. A copy with no recorded fingerprint fails at once.
func verifyStoresSettled(ctx context.Context, e env.Env, stores []apppack.Store, want *Fingerprint, window, every time.Duration) error {
	deadline := time.Now().Add(window)
	for {
		err := verifyStores(ctx, e, stores, want)
		if err == nil || want == nil || ctx.Err() != nil || time.Now().Add(every).After(deadline) {
			return err
		}
		sleep(ctx, every)
	}
}

// Verify checks the stores against the golden copy in o.Dir without changing anything (a claim's proof that the
// lane still is what the copy recorded). The error lists what differs.
func Verify(ctx context.Context, e env.Env, o Options) error {
	var meta Meta
	if err := readJSON(filepath.Join(o.Dir, metaFile), &meta); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	if len(o.Stores) == 0 {
		return nil
	}
	return verifyStores(ctx, e, o.Stores, meta.Stores)
}

func readJSON(path string, into any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, into)
}
