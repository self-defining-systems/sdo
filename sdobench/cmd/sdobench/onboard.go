package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/lanelock"
	"github.com/self-defining-systems/sdo/sdobench/internal/onboard"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

const packUsage = `usage:
  sdobench pack init DIR --name N --entry-service S --entry-port P [--images a,b] [--upstream URL --commit C --license L]
  sdobench pack load --pack DIR
  sdobench pack check --pack DIR [--live --namespace NS [--duration 30s] [--keep]]
  sdobench pack report --pack DIR [--screen SUITE_DIR] [--admit DIR] [--noop SUITE_DIR] [--out F]`

const faultUsage = `usage:
  sdobench fault new --pack DIR --name N --targets T --target ID --action A
  sdobench fault lint --pack DIR [--targets T] [NAME...]
  sdobench fault check --pack DIR [--targets T] [--out F] [NAME...]
  sdobench fault admit --pack DIR --name N --namespace NS [--targets T] [--repeats 3] [--hold 45s --settle 60s --recover 3m] [--triggers=true] [--noop SUITE_DIR] [--out DIR]
  sdobench fault triggers --pack DIR --name N --namespace NS [--id ID] [--targets T] [--kinds all] [--observe 75s] [--out DIR]`

// runPack implements `sdobench pack init|check|report`.
func runPack(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, packUsage)
		return 2
	}
	switch args[0] {
	case "init":
		return packInit(args[1:])
	case "check":
		return packCheck(args[1:])
	case "load":
		return packLoad(args[1:])
	case "report":
		return packReport(args[1:], os.Stdout)
	}
	fmt.Fprintln(os.Stderr, packUsage)
	return 2
}

// runFault implements `sdobench fault new|lint|check|admit|triggers`.
func runFault(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, faultUsage)
		return 2
	}
	switch args[0] {
	case "new":
		return faultNew(args[1:])
	case "lint":
		return faultLint(args[1:], os.Stdout)
	case "check":
		return faultCheck(args[1:], os.Stdout)
	case "admit":
		return faultAdmit(args[1:])
	case "triggers":
		return faultTriggers(args[1:])
	}
	fmt.Fprintln(os.Stderr, faultUsage)
	return 2
}

// parseInterspersed parses flags that may come before or after positional
// arguments, and returns the positional ones.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func packInit(args []string) int {
	fs := flag.NewFlagSet("pack init", flag.ContinueOnError)
	name := fs.String("name", "", "pack name: lowercase letters, digits, '-' (prefixes namespace names)")
	svc := fs.String("entry-service", "", "the Service users reach")
	port := fs.Int("entry-port", 0, "its port")
	images := fs.String("images", "", "pinned image references, comma-separated")
	upstream := fs.String("upstream", "", "where the app's source lives (URL)")
	commit := fs.String("commit", "", "pinned upstream commit or tag")
	license := fs.String("license", "", "upstream license")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, packUsage)
		return 2
	}
	if *name == "" {
		*name = filepath.Base(pos[0])
	}
	files, err := onboard.ScaffoldPack(pos[0], onboard.PackOptions{Name: *name, EntryService: *svc, EntryPort: *port,
		Images: splitList(*images), Upstream: *upstream, Commit: *commit, License: *license})
	for _, f := range files {
		fmt.Println("wrote", f)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("next: write manifests/, the readiness request in up.sh and the journeys; then sdobench pack check --pack %s\n", pos[0])
	return 0
}

// packLoad implements `sdobench pack load --pack DIR`: load the pack as run, recover and app do (the manifest, the
// files it names, its fault entries) and say nothing else about it. Exit 0 when it loads, lanelock.ExitInvalid with
// the reason on stderr when it does not. The bench's build step runs it before it makes a cluster.
func packLoad(args []string) int {
	fs := flag.NewFlagSet("pack load", flag.ContinueOnError)
	dir := fs.String("pack", "", "app pack directory")
	if err := fs.Parse(args); err != nil {
		return lanelock.ExitInvalid
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "--pack is required")
		return lanelock.ExitInvalid
	}
	if _, err := loadPackAndEntries(*dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return lanelock.ExitInvalid
	}
	return 0
}

func packCheck(args []string) int {
	fs := flag.NewFlagSet("pack check", flag.ContinueOnError)
	dir := fs.String("pack", "", "app pack directory")
	live := fs.Bool("live", false, "also deploy it: up, traffic, up again (idempotent, state unchanged), traffic, down")
	ns := fs.String("namespace", "", "namespace for --live")
	dur := fs.Duration("duration", 30*time.Second, "with --live: traffic after each up")
	keep := fs.Bool("keep", false, "with --live: leave the app running")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" || (*live && *ns == "") {
		fmt.Fprintln(os.Stderr, packUsage)
		return 2
	}
	finds := onboard.CheckPack(*dir)
	onboard.Print(os.Stdout, finds)
	if onboard.HasErrors(finds) {
		fmt.Println("pack check: errors (fix them first)")
		return 1
	}
	fmt.Printf("pack check: static ok (%d warnings)\n", len(finds))
	if !*live {
		return 0
	}
	p, _ := apppack.Load(*dir)
	e := env.Env{Namespace: *ns, RepoRoot: repoRoot()}.WithDefaults()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if !*keep {
		defer func() { _ = p.Remove(context.Background(), e, os.Stderr) }()
	}
	ok := true
	step := func(what string, f func() error) bool {
		start := time.Now()
		err := f()
		fmt.Printf("%-24s %6.0fs  %s\n", what, time.Since(start).Seconds(), map[bool]string{true: "ok", false: fmt.Sprint("FAILED: ", err)}[err == nil])
		ok = ok && err == nil
		return err == nil
	}
	_ = p.Remove(ctx, e, io.Discard)
	if !step("up (cold)", func() error { return p.Deploy(ctx, e, os.Stderr) }) {
		return 1
	}
	step("traffic", func() error { return cleanTraffic(ctx, p, e, *dur) })
	before, err := run.TakeState(ctx, e, packVolatile(p))
	step("up again (idempotent)", func() error {
		if err != nil {
			return err
		}
		if err := p.Deploy(ctx, e, os.Stderr); err != nil {
			return err
		}
		after, err := run.TakeState(ctx, e, packVolatile(p))
		if err != nil {
			return err
		}
		if diff, vols := run.Compare(before, after); len(diff)+len(vols) > 0 {
			return fmt.Errorf("a second up changed the namespace (reuse would never work): %s", strings.Join(append(diff, vols...), "; "))
		}
		return nil
	})
	step("traffic after re-up", func() error { return cleanTraffic(ctx, p, e, *dur) })
	if out, err := e.Kubectl(ctx, "get", "pods", "--no-headers"); err == nil {
		n := len(strings.Split(strings.TrimSpace(string(out)), "\n"))
		fmt.Printf("pods: %d (sdobench suite --lane-pods %d)\n", n, n)
	}
	if !ok {
		fmt.Println("pack check: live FAILED")
		return 1
	}
	fmt.Println("pack check: live ok")
	return 0
}

// cleanTraffic sends the pack's journeys for d and fails on any failed or
// wrong request or any confirmed write that does not read back.
func cleanTraffic(ctx context.Context, p *apppack.Pack, e env.Env, d time.Duration) error {
	c, _, err := packTraffic(ctx, p.Dir, e, 0, 500*time.Millisecond, 3*time.Second, nil, nil)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	begin := time.Now()
	if err := c.Run(rctx); err != nil {
		return err
	}
	v := c.Verify(ctx)
	r := c.Results()
	s := checker.Impact(r.Buckets, begin.Add(-time.Second), time.Now())
	fmt.Printf("  requests=%d ok=%d failed=%d wrong=%d slow=%d writes=%d verify missing=%d wrong=%d unreachable=%d\n",
		s.Requests, r.OK, r.Failed, r.Wrong, r.Slow, len(r.Confirmed), v.Missing, v.Wrong, v.Unreachable)
	switch {
	case s.Requests == 0:
		return fmt.Errorf("no requests")
	case r.Failed > 0 || r.Wrong > 0:
		return fmt.Errorf("%d failed and %d wrong requests on a healthy app (journeys or readiness wrong?)", r.Failed, r.Wrong)
	case v.Missing > 0 || v.Wrong > 0 || v.Unreachable > 0:
		return fmt.Errorf("writes do not read back: missing %d, wrong %d, unreachable %d", v.Missing, v.Wrong, v.Unreachable)
	}
	return nil
}

func faultNew(args []string) int {
	fs := flag.NewFlagSet("fault new", flag.ContinueOnError)
	dir := fs.String("pack", "", "app pack directory")
	name := fs.String("name", "", "entry name: what goes wrong, in the app's terms (no 'fault', 'inject', ...)")
	tpath := fs.String("targets", "", "target map from `sdobench targets --out`")
	id := fs.String("target", "", "target ID from that map")
	act := fs.String("action", "", "action (sdobench list shows them)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" || *name == "" || *tpath == "" || *id == "" || *act == "" {
		fmt.Fprintln(os.Stderr, faultUsage)
		return 2
	}
	p, err := apppack.Load(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var m targets.Map
	if err := readJSON(*tpath, &m); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var tg *targets.Target
	var near []string
	for i, t := range m.Targets {
		if t.ID == *id {
			tg = &m.Targets[i]
		}
		if strings.Contains(t.ID, *id) {
			near = append(near, t.ID)
		}
	}
	if tg == nil {
		fmt.Fprintf(os.Stderr, "no target %q in %s; close: %s\n", *id, *tpath, strings.Join(near, ", "))
		return 2
	}
	b, err := onboard.NewEntry(*name, *tg, *act, p.Name)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	path := filepath.Join(p.Dir, "faults", *name+".yaml")
	if _, err := os.Stat(path); err == nil {
		fmt.Fprintf(os.Stderr, "%s exists; not overwriting\n", path)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("wrote", path)
	fmt.Printf("next: fill the TODOs, then sdobench fault lint --pack %s --targets %s %s\n", *dir, *tpath, *name)
	return 0
}

// packEntries loads a pack's fault entries one by one, so one broken file
// does not hide the others; it returns the entries and per-file errors.
func packEntries(p *apppack.Pack) ([]*template.Entry, []onboard.Finding) {
	fdir := filepath.Join(p.Dir, "faults")
	files, _ := filepath.Glob(filepath.Join(fdir, "*.yaml"))
	more, _ := filepath.Glob(filepath.Join(fdir, "*.json"))
	files = append(files, more...)
	sort.Strings(files)
	var out []*template.Entry
	var errs []onboard.Finding
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err == nil {
			var en *template.Entry
			if en, err = template.Parse(b); err == nil {
				want := strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
				if en.Name != want {
					err = fmt.Errorf("name %q must match the file name", en.Name)
				}
				en.Dir, en.App = fdir, p.Name
				out = append(out, en)
			}
		}
		if err != nil {
			errs = append(errs, onboard.Finding{Level: onboard.Error, Where: filepath.Base(f), Msg: err.Error()})
		}
	}
	return out, errs
}

func faultLint(args []string, w io.Writer) int {
	fs := flag.NewFlagSet("fault lint", flag.ContinueOnError)
	dir := fs.String("pack", "", "app pack directory")
	tpath := fs.String("targets", "", "target map: also check that each entry matches a target of the app")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, faultUsage)
		return 2
	}
	p, err := apppack.Load(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var m *targets.Map
	if *tpath != "" {
		m = &targets.Map{}
		if err := readJSON(*tpath, m); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	entries, finds := packEntries(p)
	want, missing := map[string]bool{}, map[string]bool{}
	for _, n := range pos {
		want[n], missing[n] = true, true
	}
	n := 0
	for _, en := range entries {
		if len(want) > 0 && !want[en.Name] {
			continue
		}
		delete(missing, en.Name)
		n++
		finds = append(finds, onboard.LintEntry(en, m)...)
	}
	for name := range missing {
		finds = append(finds, onboard.Finding{Level: onboard.Error, Where: name, Msg: "no such entry in " + filepath.Join(*dir, "faults")})
	}
	onboard.Print(w, finds)
	if lines := onboard.ProcedureCoverage(entries); len(lines) > 0 {
		fmt.Fprintf(w, "app procedures declared in %s:\n", p.Name)
		for _, l := range lines {
			fmt.Fprintf(w, "  %s\n", l)
		}
	}
	if onboard.HasErrors(finds) {
		fmt.Fprintf(w, "fault lint: %d entries, errors\n", n)
		return 1
	}
	fmt.Fprintf(w, "fault lint: %d entries ok (%d warnings)\n", n, len(finds))
	return 0
}

func faultAdmit(args []string) int {
	fs := flag.NewFlagSet("fault admit", flag.ContinueOnError)
	dir := fs.String("pack", "", "app pack directory")
	name := fs.String("name", "", "entry name (in the pack's faults/, or a generic template)")
	ns := fs.String("namespace", "", "namespace to deploy into and use")
	tpath := fs.String("targets", "", "target map (default: map the deployed copy with traffic and save it in --out)")
	id := fs.String("id", "", "instance ID, when the entry matches several targets; template@target?k=v sets parameters (a family's strongest and mild points, `sdobench fault check`)")
	repeats := fs.Int("repeats", 3, "trials (inject, evidence, fix, undo) on one copy")
	deploy := fs.Bool("deploy", true, "deploy a fresh copy first (down, up)")
	keep := fs.Bool("keep", false, "leave the copy running at the end")
	warm := fs.Duration("warmup", 20*time.Second, "traffic before the first inject; the last 10 s must be clean")
	hold := fs.Duration("hold", 45*time.Second, "fault in place before the evidence check and the fix")
	settle := fs.Duration("settle", 60*time.Second, "after the fix; users must be clean in its last 20 s")
	recov := fs.Duration("recover", 3*time.Minute, "after the undo, users must be healthy (10 clean seconds) within this long")
	noopDir := fs.String("noop", "", "suite directory with noop runs of this instance (sdobench suite --instances-file <out>/instances.json --operators noop)")
	outDir := fs.String("out", "", "where to write one record per admitted point (<name>@<hash>.json, plus <name>.json: the latest run) and instances.json (default results/admit/<pack>)")
	probe := fs.Bool("triggers", true, "after the trials, measure the trigger set: fire each ordinary operation (internal/churn) once with the fault in place and once without, and record which ones hurt users (fault triggers)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" || *name == "" || *ns == "" {
		fmt.Fprintln(os.Stderr, faultUsage)
		return 2
	}
	p, err := apppack.Load(*dir)
	if err == nil {
		err = loadEntries(p)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	en, err := admitEntry(*name, p.Name)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *outDir == "" {
		*outDir = filepath.Join(repoRoot(), "results", "admit", p.Name)
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	e := env.Env{Namespace: *ns, RepoRoot: repoRoot()}.WithDefaults()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logf := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "%s [%s] %s\n", time.Now().Format("15:04:05"), *ns, fmt.Sprintf(format, a...))
	}
	var m *targets.Map
	if *tpath != "" {
		m = &targets.Map{}
		if err := readJSON(*tpath, m); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	lint := onboard.LintEntry(en, m)
	onboard.Print(os.Stderr, lint)
	if onboard.HasErrors(lint) {
		fmt.Fprintln(os.Stderr, "fault admit: lint errors; fix them first (sdobench fault lint)")
		return 1
	}

	if *deploy {
		logf("deploy")
		_ = p.Remove(ctx, e, nil)
		if err := p.Deploy(ctx, e, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "deploy:", err)
			return 1
		}
	}
	if !*keep {
		defer func() { _ = p.Remove(context.Background(), e, nil) }()
	}
	if m == nil {
		logf("mapping the app (sdobench targets with traffic)")
		if m, err = discoverTargets(ctx, e, p.Dir, true, 20*time.Second, 2*time.Second); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		b, _ := json.MarshalIndent(m, "", "  ")
		_ = os.WriteFile(filepath.Join(*outDir, "targets.json"), append(b, '\n'), 0o644)
	}
	in, err := pickAdmitInstance(m, en, *id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if n := len(matchingTargets(m, en)); n > 1 && *id == "" {
		logf("%d instances match; using %s (--id picks another)", n, in.ID())
	}
	r, err := template.AsFault(in, appOf(p))
	var res *template.Resolved
	if err == nil {
		res, err = in.Resolve(e.Namespace)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := saveInstance(filepath.Join(*outDir, "instances.json"), m.Namespace, in); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	chk, _, err := packTraffic(ctx, p.Dir, e, 0, 500*time.Millisecond, 3*time.Second, nil, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "traffic:", err)
		return 1
	}
	tctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	tdone := make(chan struct{})
	go func() { _ = chk.Run(tctx); close(tdone) }()
	defer func() { cancel(); <-tdone }()
	trafficStart := time.Now()
	var trials []onboard.Trial
	for i := 1; i <= *repeats && ctx.Err() == nil; i++ {
		// Every trial starts on a healthy app: 10 clean seconds, after the warm-up.
		healthy := false
		for deadline := time.Now().Add(*warm + 2*time.Minute); time.Now().Before(deadline) && ctx.Err() == nil; {
			time.Sleep(5 * time.Second)
			now := time.Now()
			if now.Sub(trafficStart) < *warm {
				continue
			}
			s := checker.Impact(chk.Results().Buckets, now.Add(-10*time.Second), now)
			if healthy = s.Requests > 0 && s.Failed == 0 && s.Wrong == 0 && s.Lost == 0; healthy {
				break
			}
		}
		if !healthy {
			trials = append(trials, onboard.Trial{Error: "no healthy app before the inject"})
			break
		}
		logf("trial %d of %d", i, *repeats)
		// Evidence "before" the inject is read from the clean stretch just seen,
		// not from the start of traffic: an earlier trial's log lines would
		// count as present on the healthy app.
		t := runTrial(ctx, e, in.ID(), r, res, chk, time.Now().Add(-10*time.Second), trialConfig{Hold: *hold, Settle: *settle, FixN: 1, Recover: *recov, Volatile: packVolatile(p)}, logf)
		trials = append(trials, t)
		if t.Error != "" {
			logf("trial %d: %s", i, t.Error)
			break
		}
	}
	var trig *onboard.TriggerSet
	if *probe && ctx.Err() == nil && (len(trials) == 0 || trials[len(trials)-1].Error == "") {
		tc := defaultTriggerConfig()
		tc.BaselinePath = filepath.Join(*outDir, "churn-baseline.json")
		trig = probeTriggers(ctx, e, p, in, r, chk, tc, logf)
		logf("triggers: %s", trig.Summary())
		if trig.Error == "" {
			in.Triggers = trig.Triggers
			if err := saveInstance(filepath.Join(*outDir, "instances.json"), m.Namespace, in); err != nil {
				logf("instances.json: %v", err)
			}
		}
	}
	var noop []run.Record
	if *noopDir != "" {
		if noop, err = noopRecords(*noopDir, in.ID()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	a := onboard.Judge(en.Name, in.ID(), en.Grade(), lint, trials, noop, trig)
	a.Params = in.Params
	path, err := onboard.WriteAdmission(*outDir, a)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	printAdmission(os.Stdout, a)
	if trig != nil && trig.Error == "" {
		fmt.Printf("record in %s: triggers: [%s]\n", en.Name, strings.Join(trig.Triggers, ", "))
	}
	fmt.Println("wrote", path)
	if a.Verdict == onboard.Pending {
		fmt.Printf("next: sdobench suite --pack %s --instances-file %s --operators noop --noop-runs 5 --screen=false --out DIR, then sdobench pack report --pack %s --admit %s --noop DIR\n",
			*dir, filepath.Join(*outDir, "instances.json"), *dir, *outDir)
	}
	if a.Verdict == onboard.Rejected {
		return 1
	}
	return 0
}

func printAdmission(w io.Writer, a onboard.Admission) {
	fmt.Fprintf(w, "%s: %s\n", a.Instance, strings.ToUpper(a.Verdict))
	for _, c := range a.Checks {
		mark := "ok  "
		switch {
		case c.Skip:
			mark = "skip"
		case c.Wait:
			mark = "wait"
		case !c.OK:
			mark = "FAIL"
		}
		fmt.Fprintf(w, "  %s %-14s %s\n", mark, c.Name, c.Detail)
	}
}

// saveInstance adds (or replaces) one instance in an instances file. Several
// `fault admit` processes may share the file, so it is locked meanwhile.
func saveInstance(path, ns string, in template.Instance) error {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	var f instanceFile
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &f); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	f.Namespace = ns
	kept := f.Instances[:0]
	for _, x := range f.Instances {
		if x.ID() != in.ID() {
			kept = append(kept, x)
		}
	}
	f.Instances = append(kept, in)
	sort.Slice(f.Instances, func(i, j int) bool { return f.Instances[i].Template < f.Instances[j].Template })
	b, _ := json.MarshalIndent(f, "", "  ")
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// noopRecords reads the noop runs of one fault from suite directories
// (comma-separated: noop baselines often come from more than one suite).
func noopRecords(dirs, fault string) ([]run.Record, error) {
	var out []run.Record
	for _, dir := range splitList(dirs) {
		recs, err := run.ReadRecords(filepath.Join(dir, "runs.jsonl"))
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			if r.Fault == fault && r.Operator == "noop" && r.Kind == "" {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

func packReport(args []string, w io.Writer) int {
	fs := flag.NewFlagSet("pack report", flag.ContinueOnError)
	dir := fs.String("pack", "", "app pack directory")
	screenDir := fs.String("screen", "", "suite directory with the generic screening runs (sdobench suite --pack DIR --templates all --screen-only)")
	admitDir := fs.String("admit", "", "directory of fault admit results (default results/admit/<pack> when it exists)")
	noopDir := fs.String("noop", "", "suite directories (comma-separated) with noop runs of the admitted instances: the admissions are judged again with them")
	out := fs.String("out", "", "write the report here (default stdout)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, packUsage)
		return 2
	}
	p, err := apppack.Load(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	rep := onboard.Report{Pack: p.Name, PackChecks: onboard.CheckPack(*dir)}
	if *screenDir != "" {
		recs, err := run.ReadRecords(filepath.Join(*screenDir, "runs.jsonl"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		rep.Screens = onboard.ScreenRows(recs)
	}
	if *admitDir == "" {
		if d := filepath.Join(repoRoot(), "results", "admit", p.Name); fileExists(d) {
			*admitDir = d
		}
	}
	if *admitDir != "" {
		recs, _ := onboard.ReadAdmissions(*admitDir)
		for _, r := range recs {
			a := r.Admission
			if *noopDir != "" {
				noop, err := noopRecords(*noopDir, a.Instance)
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
				params := a.Params
				a = onboard.Judge(a.Entry, a.Instance, a.GradeOn, a.Lint, a.Trials, noop, a.Triggers)
				a.Params = params
				_ = r.Save(a)
			}
			rep.Admissions = append(rep.Admissions, a)
		}
	}
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer f.Close()
		w = f
	}
	rep.Write(w)
	if *out != "" {
		fmt.Println("wrote", *out)
	}
	return 0
}

// matchingTargets are the targets of the map the entry fits, in target ID order.
func matchingTargets(m *targets.Map, en *template.Entry) []targets.Target {
	var out []targets.Target
	for _, t := range m.Targets {
		if en.Matches(t) {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// pickAdmitInstance is the instance `fault admit` runs: id is template@target
// with optional ?k=v parameters (a family's admission points), or empty for
// the first matching target the entry's impact claim covers (a family at its
// strongest point; an entry without a claim at its defaults).
// admitEntry finds what `fault admit --name` names: a fault of this pack or a generic template. A fault of
// another pack is not found (its targets are not this app's).
func admitEntry(name, pack string) (*template.Entry, error) {
	en, ok := template.Get(name)
	if !ok || (en.App != "" && en.App != pack) {
		return nil, fmt.Errorf("no pack fault or generic template named %q (pack %s)", name, pack)
	}
	return en, nil
}

func pickAdmitInstance(m *targets.Map, en *template.Entry, id string) (template.Instance, error) {
	tgs := matchingTargets(m, en)
	if len(tgs) == 0 {
		return template.Instance{}, fmt.Errorf("the entry matches no target of the map")
	}
	if id == "" { // a family: the target its claim is about, at the strongest point
		var params map[string]float64
		if en.Impact != nil {
			params, _ = en.Points()
		}
		for _, t := range tgs {
			if en.Impact.Covers(t) {
				return template.New(en, t, params, nil)
			}
		}
		return template.New(en, tgs[0], params, nil)
	}
	name, target, params, err := template.ParseID(id)
	if err != nil {
		return template.Instance{}, err
	}
	if name != en.Name {
		return template.Instance{}, fmt.Errorf("instance %q is not of entry %s", id, en.Name)
	}
	for _, t := range tgs {
		if t.ID == target {
			return template.New(en, t, params, nil)
		}
	}
	return template.Instance{}, fmt.Errorf("no target %s of the map fits %s (%d targets fit)", target, en.Name, len(tgs))
}

// faultCheck implements `sdobench fault check --pack DIR [--targets T] [--out F] [NAME...]`:
// the offline check of fault families. It needs no cluster: the pack's static
// inventory (targets.json) is what a family binds to.
func faultCheck(args []string, w io.Writer) int {
	fs := flag.NewFlagSet("fault check", flag.ContinueOnError)
	dir := fs.String("pack", "", "app pack directory")
	tpath := fs.String("targets", "", "target inventory (default: <pack>/targets.json)")
	out := fs.String("out", "", "write the instance list (an instances file: sdobench suite --instances-file) here")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, faultUsage)
		return 2
	}
	p, err := apppack.Load(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *tpath == "" {
		*tpath = filepath.Join(p.Dir, "targets.json")
	}
	m := &targets.Map{}
	if err := readJSON(*tpath, m); err != nil {
		fmt.Fprintf(os.Stderr, "inventory: %v (a pack's static inventory is `sdobench targets --save`)\n", err)
		return 2
	}
	spec, err := journey.LoadSpec(p.JourneysPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	entries, finds := packEntries(p)
	if onboard.HasErrors(finds) { // a broken file: say which, before binding anything
		onboard.Print(w, finds)
		fmt.Fprintln(w, "fault check: errors")
		return 1
	}
	if err := template.LoadPack(p.Dir, p.Name); err != nil { // the registry the instances are built from
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	want, missing := map[string]bool{}, map[string]bool{}
	for _, n := range pos {
		want[n], missing[n] = true, true
	}
	var all []template.Instance
	n := 0
	for _, en := range entries {
		if len(want) > 0 && !want[en.Name] {
			continue
		}
		delete(missing, en.Name)
		n++
		reg, ok := template.Get(en.Name)
		if !ok { // a file name and an entry name that LoadPack did not register
			finds = append(finds, onboard.Finding{Level: onboard.Error, Where: en.Name, Msg: "the entry is not loaded"})
			continue
		}
		f := onboard.CheckFamily(reg, m, spec)
		finds = append(finds, f.Findings...)
		all = append(all, f.Instances...)
		fmt.Fprintf(w, "%s: %d instances\n", en.Name, len(f.Instances))
		for _, in := range f.Instances {
			fmt.Fprintf(w, "  %s\n", in.ID())
		}
		if f.Strongest != "" {
			fmt.Fprintf(w, "  admit on %s:\n", f.Target)
			fmt.Fprintf(w, "    admit --id %s   (strongest)\n", f.Strongest)
			if f.Mild != f.Strongest {
				fmt.Fprintf(w, "    admit --id %s   (mild)\n", f.Mild)
			}
			for _, x := range f.Extra {
				fmt.Fprintf(w, "    admit --id %s   (%s)\n", x.ID, x.Label)
			}
			if reg.Impact != nil {
				fmt.Fprintf(w, "  other targets of the match and the points between inherit the verdict while harm grows along the strength parameter\n")
			}
		}
	}
	for name := range missing {
		finds = append(finds, onboard.Finding{Level: onboard.Error, Where: name, Msg: "no such entry in " + filepath.Join(*dir, "faults")})
	}
	onboard.Print(w, finds)
	if *out != "" && !onboard.HasErrors(finds) {
		ib, _ := json.MarshalIndent(instanceFile{Namespace: m.Namespace, Instances: all, IDs: instanceIDs(all)}, "", "  ")
		if err := os.WriteFile(*out, append(ib, '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if onboard.HasErrors(finds) {
		fmt.Fprintf(w, "fault check: %d families, errors\n", n)
		return 1
	}
	fmt.Fprintf(w, "fault check: %d families, %d instances ok (%d warnings)\n", n, len(all), len(finds))
	return 0
}
