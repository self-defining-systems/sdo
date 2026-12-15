package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/churn"
	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// runSuite implements `sdobench suite`: a matrix of faults × operators on a
// pool of lanes, resumable, with cached baselines and masked-fault screening.
func runSuite(args []string) int {
	fset := flag.NewFlagSet("suite", flag.ContinueOnError)
	pairsFlag := fset.String("pairs", "", "comma-separated fault;operator pairs, a fault being an instance ID (default: the first-milestone matrix; list noop twice for an A/A check)")
	repeats := fset.Int("repeats", 1, "repeat every pair this many times")
	noopRuns := fset.Int("noop-runs", 5, "noop runs per fault at least, whatever --repeats says: the baseline's spread widens the grading margin of noisy faults (docs/reliability.md); cached and shared by later suites")
	lanes := fset.Int("lanes", 4, "lanes (namespaces with a warm copy of the app) per host")
	parallel := fset.Int("parallel", 0, "old name of --lanes")
	outDir := fset.String("out", "", "results directory (default results/suite-<hash of the arguments>); running the same command again resumes it")
	dry := fset.Bool("dry-run", false, "print the jobs and exit")
	instFile := fset.String("instances-file", "", "run the template instances in this file (from `sdobench instances`) instead of the built-in faults")
	tmplFlag := fset.String("templates", "", "only these templates (comma-separated; \"all\" = every template); with --pack and no --instances-file or --pairs, the app is mapped and every template expanded (as --discover)")
	discover := fset.Bool("discover", false, "with --pack: map a fresh copy of the app, expand every template into instances and run them")
	contentPath := fset.String("content", "", "with --discover: content file for generated or hand-written templates")
	sample := fset.Duration("discover-sample", 20*time.Second, "with --discover: how long to sample connections")
	opsFlag := fset.String("operators", "noop,noop,rollback,restart-unhealthy", "with instances: operators to run on each instance (noop twice gives the A/A check)")
	packDir := fset.String("pack", "", "app pack directory (default: the built-in shop)")
	prefix := fset.String("namespace-prefix", "", "lane namespaces are <prefix>1..N (default: the pack name, or shop)")
	clusters := fset.String("clusters", defaultCluster(), "kind clusters on this host to spread local lanes over (comma-separated) (default $SDOBENCH_KIND_CLUSTER, else sdobench)")
	hosts := fset.String("hosts", "local", "hosts to run lanes on: local and ssh hosts running `sdobench worker`, as name or name:/path/to/sdobench (default path ~/sdobench)")
	reuse := fset.Bool("reuse", true, "keep the app between runs in a lane while it matches its baseline (docs/reuse.md); false resets every run")
	resetEvery := fset.Int("reset-every", run.DefaultResetEvery, "with --reuse: force a full reset after this many runs on one deploy (0 = never)")
	stable := fset.Duration("reuse-stable", run.DefaultStable, "with --reuse: users must see a healthy app this long after the re-apply")
	keep := fset.Bool("keep-lanes", false, "leave the lanes running at the end; a later suite reuses them (with --reuse) after checking them against their baseline")
	screenOnly := fset.Bool("screen-only", false, "run only the screening runs (strongest setting, no operator): which faults users can see at all; sdobench pack report --screen DIR summarizes them")
	screen := fset.Bool("screen", true, "first run every fault once at its strongest setting with no operator; skip operator runs on faults users cannot see (masked)")
	lanePods := fset.Int("lane-pods", 10, "pods one copy of the app needs (shop 5, hotel 24, social 27, train-ticket 49); local lanes that do not fit in a cluster's free pod room are dropped (0 = no check)")
	cacheDir := fset.String("baseline-cache", "", "keep noop and screening runs here and reuse them across suites (default results/baselines; \"off\" disables)")
	compNames := fset.String("composites", "", "with instances: also run these composites (comma-separated, or all), composed from the instances (docs/composites.md); --templates none runs composites only")
	compFile := fset.String("composites-file", "", "with instances: also run the composites in this file (from `sdobench composites expand`)")
	compSeed := fset.Int64("composite-seed", 1, "seed for composers that draw at random")
	runTimeout := fset.Duration("run-timeout", 45*time.Minute, "cancel a job still running after this long (its fault is undone) and run it again")
	control := fset.String("control", "auto", "paired: run every operator run with a noop control of the same fault on a lane of another cluster, injected at the same moment, and grade it against that control (cancels host interference; about one extra noop run per operator run); off: grade against the cached baselines only; auto: paired when local lanes span at least two clusters (docs/interference.md)")
	reruns := fset.Int("interference-reruns", 1, "run a job again (at the end of the queue) when the host was interfered with during it, at most this many times; the last attempt is kept, marked interfered")
	timeScale := fset.Bool("time-scale", true, "stretch waits and timeouts (early-stop periods, rollout and readiness waits, the settle and undo waits) by how much slower the host is than when the baselines ran, at most 3x")
	timing := timingFlags(fset)
	if err := fset.Parse(args); err != nil {
		return 2
	}
	if *parallel > 0 {
		*lanes = *parallel
	}
	*screen = *screen || *screenOnly
	if *lanes < 1 {
		fmt.Fprintln(os.Stderr, "--lanes must be at least 1")
		return 2
	}
	pack, err := loadPack(*packDir)
	if err == nil {
		err = applyPackDefaults(fset, pack)
	}
	if err == nil {
		err = loadEntries(pack)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	root := repoRoot()
	dir := *outDir
	if dir == "" {
		sum := sha256.Sum256([]byte(strings.Join(args, "\x00")))
		dir = filepath.Join(root, "results", "suite-"+hex.EncodeToString(sum[:4]))
	}
	tmplNames := splitList(*tmplFlag)
	if len(tmplNames) == 1 && tmplNames[0] == "all" {
		tmplNames = nil
		if pack != nil && *instFile == "" && *pairsFlag == "" {
			*discover = true
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	keepChurnOff(fset, filepath.Join(dir, "runs.jsonl"))
	base := run.Config{Env: env.Env{RepoRoot: root}, Pack: pack, Rebuild: rebuilder(appOf(pack))}
	timing(&base)
	if *reuse {
		if base.Reuse, err = run.NewReuse(*resetEvery, *stable); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if pack != nil && len(pack.Volatile) > 0 {
			base.Reuse.Volatile = pack.IsVolatile
		}
		if *keep {
			base.Reuse.Dir = filepath.Join(root, "results", "lanes")
		}
	}
	pool, paths, closePool, err := makeLanes(fset, pack, root, splitList(*hosts), splitList(*clusters), *prefix, *lanes, *reuse, *resetEvery, *stable, *keep)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer closePool()
	laneLocks, err := lockLanes(filepath.Join(root, "results", "locks"), pool)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer unlockLanes(laneLocks)

	// Jobs.
	var jobs []run.Job
	app := appOf(pack)
	if *instFile != "" || *discover {
		if *instFile != "" && *discover || *pairsFlag != "" {
			fmt.Fprintln(os.Stderr, "use only one of --pairs, --instances-file and --discover")
			return 2
		}
		if *discover && pack == nil {
			fmt.Fprintln(os.Stderr, "--discover needs --pack")
			return 2
		}
		ops, err := parseOperators(*opsFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		var all, ins []template.Instance
		saved := filepath.Join(dir, "instances.json")
		switch {
		case *instFile != "":
			all, err = readInstances(*instFile)
		case fileExists(saved): // resume: the same instances as last time
			fmt.Fprintf(os.Stderr, "suite: using the instances discovered earlier (%s)\n", saved)
			all, err = readInstances(saved)
		case *dry:
			fmt.Fprintln(os.Stderr, "--dry-run cannot be combined with --discover (discovery needs the cluster)")
			return 2
		default:
			var content []template.ContentEntry
			if *contentPath != "" {
				if err = readJSON(*contentPath, &content); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 2
				}
			}
			if err = os.MkdirAll(dir, 0o755); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			all, err = discoverInstances(ctx, pack, pool[0].Env, content, *sample, dir)
		}
		if err == nil {
			ins, err = filterInstances(all, tmplNames)
		}
		var cins []composite.Instance
		if err == nil {
			cins, err = suiteComposites(*compFile, *compNames, *compSeed, all, dir, packName(pack))
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if len(ins)+len(cins) == 0 {
			fmt.Fprintln(os.Stderr, "no instances to run")
			return 2
		}
		if len(ins) > 0 {
			if jobs, err = instanceJobs(ins, ops, *repeats, app, *screen, base.Churn != nil); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		}
		if len(cins) > 0 {
			cj, err := compositeJobs(cins, ops, *repeats, app)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			jobs = append(jobs, cj...)
		}
	} else {
		pairs := defaultPairs()
		if *pairsFlag != "" {
			if pairs, err = parsePairs(*pairsFlag); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		}
		if len(tmplNames) > 0 {
			var keep [][2]string
			for _, p := range pairs {
				tm, _, _, _ := template.ParseID(p[0])
				for _, n := range tmplNames {
					if n == tm {
						keep = append(keep, p)
					}
				}
			}
			pairs = keep
		}
		if jobs, err = idJobs(run.Jobs(pairs, *repeats), app, *screen, base.Churn != nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	if *screenOnly {
		jobs = screensOnly(jobs)
	} else {
		jobs = run.WithNoopRuns(jobs, *noopRuns)
	}
	version := packVersion(pack, root)
	for i := range jobs {
		jobs[i].Key = cacheKey(jobs[i], version, base.Rate)
		if jobs[i].Key != "" {
			jobs[i].Key += churnKey(base.Churn)
		}
	}
	if *dry {
		for _, j := range jobs {
			kind := ""
			if j.Screen {
				kind = " screen as " + j.ScreenedAs
			}
			fmt.Printf("%s %s seed=%d%s shared=%v\n", j.Fault, j.Operator, j.Seed, kind, j.Shared)
		}
		fmt.Printf("%d jobs, %d lanes\n", len(jobs), len(pool))
		return 0
	}

	room := func(ctx context.Context, l run.Lane, skip []string) (int, error) {
		if l.Run == nil {
			return clusterRoom(ctx, l.Env.WithDefaults().KubeContext, skip)
		}
		return remoteRoom(ctx, l.Host, paths[l.Host], l.Env.WithDefaults().KindCluster, skip)
	}
	if pool, err = fitLanes(ctx, pool, *lanePods, room); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	// Results: append-only; what is there already is not run again.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	runsPath := filepath.Join(dir, "runs.jsonl")
	var done []run.Record
	if fileExists(runsPath) {
		if done, err = run.ReadRecords(runsPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	out, err := os.OpenFile(runsPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer out.Close()
	retried, err := os.OpenFile(filepath.Join(dir, "retried.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer retried.Close()
	s := run.Suite{Base: base, Lanes: pool, Out: out, Log: os.Stderr, Done: done, Retried: retried, RunTimeout: *runTimeout,
		LockDir: filepath.Join(root, "results", "locks"), InterferenceReruns: *reruns, TimeScale: *timeScale}
	switch *control {
	case "paired":
		s.Paired = true
	case "auto":
		s.Paired = localClusters(pool) >= 2
	case "off":
	default:
		fmt.Fprintln(os.Stderr, "--control must be auto, paired or off")
		return 2
	}
	if s.Paired {
		fmt.Fprintln(os.Stderr, "suite: operator runs are paired with a concurrent noop control on another cluster")
	}
	if *cacheDir != "off" {
		cd := *cacheDir
		if cd == "" {
			cd = filepath.Join(root, "results", "baselines")
		}
		s.Cache = &run.Cache{Dir: cd}
	}
	fmt.Fprintf(os.Stderr, "suite: %d jobs on %d lanes, results in %s\n", len(jobs), len(pool), dir)
	records := s.Run(ctx, jobs)
	if err := out.Sync(); err != nil {
		fmt.Fprintln(os.Stderr, "runs.jsonl:", err)
	}
	closePool()
	if !*keep {
		// Leave nothing running: delete the local lanes (remote workers delete theirs).
		for _, l := range pool {
			if l.Run != nil {
				continue
			}
			if pack != nil {
				_ = pack.Remove(context.Background(), l.Env, nil)
				continue
			}
			_, _ = l.Env.Exec(context.Background(), filepath.Join(root, "deploy", "down.sh"), l.Env.Namespace)
		}
	}
	return writeReport(dir, records)
}

// localClusters counts the clusters the local lanes are on.
func localClusters(pool []run.Lane) int {
	seen := map[string]bool{}
	for _, l := range pool {
		if l.Run == nil {
			seen[l.Cluster()] = true
		}
	}
	return len(seen)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// makeLanes builds the lane pool: n lanes per host. Local lanes are spread
// over the kind clusters; a remote host gets n `sdobench worker` processes
// over ssh, one per lane, each on the first cluster.
func makeLanes(fset *flag.FlagSet, pack *apppack.Pack, root string, hosts, clusters []string, prefix string, n int, reuse bool, resetEvery int, stable time.Duration, keep bool) ([]run.Lane, map[string]string, func(), error) {
	if len(hosts) == 0 {
		hosts = []string{"local"}
	}
	if len(clusters) == 0 {
		clusters = []string{"sdobench"}
	}
	if prefix == "" {
		prefix = "shop"
		if pack != nil {
			prefix = pack.Name
		}
	}
	if prefix == "shop" && n > 9 {
		return nil, nil, nil, fmt.Errorf("the built-in shop has NodePorts for 9 lanes at most; use --namespace-prefix with --pack examples/shop for more")
	}
	var lanes []run.Lane
	var remotes []*run.Remote
	paths := map[string]string{}
	for _, h := range hosts {
		name, path, _ := strings.Cut(h, ":")
		if path == "" {
			path = "~/sdobench"
		}
		paths[name] = path
		for i := 1; i <= n; i++ {
			e := env.Env{KindCluster: clusters[(i-1)%len(clusters)], Namespace: fmt.Sprintf("%s%d", prefix, i), NodePort: 30080 + i, RepoRoot: root}
			if name == "local" {
				lanes = append(lanes, run.Lane{Host: "local", Env: e})
				continue
			}
			if path == "" {
				path = "~/sdobench"
			}
			e.KindCluster = clusters[0]
			wargs := []string{"worker", "--namespace", e.Namespace, "--cluster", e.KindCluster, "--nodeport", fmt.Sprint(e.NodePort),
				fmt.Sprintf("--reuse=%v", reuse), fmt.Sprintf("--reset-every=%d", resetEvery), fmt.Sprintf("--reuse-stable=%s", stable), fmt.Sprintf("--keep-lane=%v", keep)}
			if pack != nil {
				rel, err := filepath.Rel(root, pack.Dir)
				if err != nil || strings.HasPrefix(rel, "..") {
					return nil, nil, nil, fmt.Errorf("remote lanes need the pack inside the repository (%s)", pack.Dir)
				}
				wargs = append(wargs, "--pack", rel)
			}
			wargs = append(wargs, forwardFlags(fset, runFlagNames)...)
			r := &run.Remote{Start: sshWorker(name, path, wargs)}
			remotes = append(remotes, r)
			lanes = append(lanes, run.Lane{Host: name, Env: e, Run: func(ctx context.Context, cfg run.Config, j run.Job) run.Record {
				return r.Do(ctx, j.ToWorker())
			}})
		}
	}
	closeAll := func() {
		for _, r := range remotes {
			_ = r.Close()
		}
	}
	return lanes, paths, closeAll, nil
}

// idJobs gives every job of a --pairs or default suite its fault, the
// resources it shares and, with screen, a screening job per fault first
// (none, with churn on, for a latent fault that churn can set off: a screen
// has no churn, so it would find such a fault masked).
func idJobs(jobs []run.Job, app action.App, screen, churnOn bool) ([]run.Job, error) {
	jobs, err := withImpl(jobs, app)
	if err != nil {
		return nil, err
	}
	var screens []run.Job
	seen := map[string]bool{}
	for i, j := range jobs {
		f := j.Impl.(*byID)
		jobs[i].Shared = sharedOf(f.en)
		if !screen || seen[j.Fault] || churnOn && setOff(f.en) {
			continue
		}
		seen[j.Fault] = true
		params := strongest(f.en, f.params)
		id := template.Instance{Template: f.en.Name, Target: targets.Target{ID: f.target}, Params: params}.ID()
		sf, err := newByID(id, app)
		if err != nil {
			return nil, err
		}
		screens = append(screens, run.Job{Fault: j.Fault, Operator: "noop", Seed: 1, Impl: sf, Template: j.Template, Screen: true, ScreenedAs: id, Shared: jobs[i].Shared})
	}
	return append(screens, jobs...), nil
}

// instanceJobs builds the jobs of template instances, with screening jobs first.
func instanceJobs(ins []template.Instance, ops []string, repeats int, app action.App, screen, churnOn bool) ([]run.Job, error) {
	faults, names, err := instanceFaults(ins, app)
	if err != nil {
		return nil, err
	}
	jobs := run.InstanceJobs(faults, names, ops, repeats)
	byName := map[string]template.Instance{}
	for _, in := range ins {
		byName[in.ID()] = in
	}
	var screens []run.Job
	seen := map[string]bool{}
	for i, j := range jobs {
		in := byName[j.Fault]
		en, _ := template.Get(in.Template)
		spec, _ := json.Marshal(in)
		jobs[i].Spec, jobs[i].Shared = spec, sharedOf(en)
		if !screen || seen[j.Fault] || churnOn && setOff(en) {
			continue
		}
		seen[j.Fault] = true
		strong := in
		strong.Params = strongest(en, in.Params)
		sf, err := template.AsFault(strong, app)
		if err != nil {
			return nil, err
		}
		sspec, _ := json.Marshal(strong)
		screens = append(screens, run.Job{Fault: j.Fault, Operator: "noop", Seed: 1, Impl: sf, Template: j.Template, Screen: true, ScreenedAs: strong.ID(), Shared: jobs[i].Shared, Spec: sspec})
	}
	return append(screens, jobs...), nil
}

// screensOnly keeps the screening jobs.
func screensOnly(jobs []run.Job) []run.Job {
	var out []run.Job
	for _, j := range jobs {
		if j.Screen {
			out = append(out, j)
		}
	}
	return out
}

// strongest returns params with the strength knob at its strongest end.
func strongest(en *template.Entry, params map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for k, v := range params {
		out[k] = v
	}
	for _, p := range en.Params {
		switch p.Strength {
		case "higher":
			out[p.Name] = p.Max
		case "lower":
			out[p.Name] = p.Min
		}
	}
	return out
}

// sharedOf lists what an entry's steps share beyond their namespace.
func sharedOf(en *template.Entry) []string {
	steps := en.Steps
	if len(steps) == 0 {
		steps = []template.Step{{Action: en.Action, Args: en.Args}}
	}
	var out []string
	for _, st := range steps {
		for _, r := range run.SharedResources(st.Action, st.Args) {
			if !contains(out, r) {
				out = append(out, r)
			}
		}
	}
	sort.Strings(out)
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// packVersion is a hash of the pack directory's files (the built-in shop:
// examples/shop, deploy and app/shop).
func packVersion(p *apppack.Pack, root string) string {
	dirs := []string{filepath.Join(root, "examples", "shop"), filepath.Join(root, "deploy"), filepath.Join(root, "app", "shop")}
	name := "shop"
	if p != nil {
		dirs, name = []string{p.Dir}, p.Name
		if p.Name == "shop" {
			dirs = append(dirs, filepath.Join(root, "deploy"), filepath.Join(root, "app", "shop"))
		}
	}
	h := sha256.New()
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(path string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() {
				return nil
			}
			f, err := os.Open(path)
			if err != nil {
				return nil
			}
			defer f.Close()
			rel, _ := filepath.Rel(d, path)
			if entryFile(rel) {
				return nil // each entry is in the cache key on its own (cacheKey)
			}
			fmt.Fprintf(h, "%s\x00", rel)
			_, _ = io.Copy(h, f)
			return nil
		})
	}
	return name + "@" + hex.EncodeToString(h.Sum(nil)[:8])
}

// entryFile reports whether a pack file holds app-specific template entries
// (faults/*.yaml|yml|json). The pack version leaves them out: adding or
// changing one fault must not invalidate the cached baselines of the others;
// a fault's own entry is part of its cache key. Other files under faults/
// (patches, content) stay in the version.
func entryFile(rel string) bool {
	dir, file := filepath.Split(filepath.ToSlash(rel))
	ext := filepath.Ext(file)
	return dir == "faults/" && (ext == ".yaml" || ext == ".yml" || ext == ".json")
}

// cacheKey names a fault for the baseline cache: the pack version, the
// template entry (hashed), the instance (ID and, for an instance file, its
// full JSON) and the traffic rate.
func cacheKey(j run.Job, version string, rate float64) string {
	if composite.IsSpec(j.Spec) {
		return compositeKey(j, version, rate)
	}
	tm, _, _, _ := template.ParseID(j.Fault)
	en, ok := template.Get(tm)
	if !ok {
		return ""
	}
	eb, _ := json.Marshal(withoutTriggers(en))
	es := sha256.Sum256(eb)
	ss := sha256.Sum256(specWithoutTriggers(j.Spec))
	return fmt.Sprintf("measure=%d pack=%s entry=%x id=%s spec=%x rate=%g", run.MeasureVersion, version, es[:6], j.Fault, ss[:6], rate)
}

// prefixWriter writes every line with a prefix (a remote worker's log).
type prefixWriter struct {
	w      io.Writer
	prefix string
	buf    []byte
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		i := strings.IndexByte(string(p.buf), '\n')
		if i < 0 {
			return len(b), nil
		}
		fmt.Fprintf(p.w, "%s%s\n", p.prefix, p.buf[:i])
		p.buf = p.buf[i+1:]
	}
}

// lockLanes takes a host-wide lock per local lane (kube context and
// namespace), without waiting: two suites driving one namespace delete and
// redeploy each other's app, and every run of both fails.
func lockLanes(dir string, lanes []run.Lane) ([]*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var held []*os.File
	for _, l := range lanes {
		if l.Run != nil {
			continue // a remote worker owns its lane on its own host
		}
		e := l.Env.WithDefaults()
		name := filepath.Join(dir, "lane_"+strings.NewReplacer("/", "_", ":", "_").Replace(e.KubeContext+"_"+e.Namespace)+".lock")
		f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			unlockLanes(held)
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			unlockLanes(held)
			return nil, fmt.Errorf("namespace %s on %s is used by another suite on this host (lock %s); use another --namespace-prefix", e.Namespace, e.KubeContext, name)
		}
		held = append(held, f)
	}
	return held, nil
}

func unlockLanes(held []*os.File) {
	for _, f := range held {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}
}

// keepChurnOff keeps background churn off when the suite resumes runs that
// were measured without it (before MeasureVersion 12) and --churn was not
// given: churn is on by default for new suites only, so one suite never
// mixes runs with and without churn.
func keepChurnOff(fs *flag.FlagSet, runsPath string) {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "churn" })
	if given || !fileExists(runsPath) {
		return
	}
	recs, err := run.ReadRecords(runsPath)
	if err != nil || len(recs) == 0 {
		return
	}
	for _, r := range recs {
		if r.Churn != nil {
			return
		}
	}
	_ = fs.Set("churn", "false")
	fmt.Fprintf(os.Stderr, "suite: resuming %d runs measured without background churn: churn stays off (--churn=true to change that in a new suite)\n", len(recs))
}

// withoutTriggers is the entry without its measured trigger set: recording
// the triggers does not change how the fault runs, so cached baselines stay.
func withoutTriggers(en *template.Entry) *template.Entry {
	c := *en
	c.Triggers = nil
	return &c
}

// churnKey is the background churn's part of a baseline cache key: runs with
// and without churn (or with other kinds, or another pack policy) are not
// comparable.
func churnKey(c *run.Churn) string {
	if c == nil {
		return ""
	}
	pb, _ := json.Marshal(c.Policy)
	ph := sha256.Sum256(pb)
	return fmt.Sprintf(" churn=%s/%x", churn.KindList(c.Kinds), ph[:4])
}

// setOff reports whether the entry is latent with a measured trigger in the
// churn vocabulary (fault admit): only churn shows it to users.
func setOff(en *template.Entry) bool {
	return en != nil && len(en.Triggers) > 0 && !slices.Contains(en.Triggers, template.TriggerAlways)
}

// specWithoutTriggers is an instance's JSON without its measured trigger set
// (see withoutTriggers), whether the field is absent, null or a list.
func specWithoutTriggers(spec json.RawMessage) []byte {
	var m map[string]any
	if len(spec) == 0 || json.Unmarshal(spec, &m) != nil {
		return spec
	}
	delete(m, "triggers")
	b, _ := json.Marshal(m) // canonical: map keys sorted
	return b
}
