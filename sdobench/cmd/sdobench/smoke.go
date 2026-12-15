package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// A smoke definition (suites/smoke.yaml) is a fixed, versioned set of runs
// over several app packs: per app its lanes and a few fault instances, each
// with the operators to run on it. `sdobench smoke` runs one `sdobench suite`
// per app at once (each in DIR/<app>, resumable) and writes DIR/summary.md and
// DIR/summary.json; `sdobench smoke compare DIR...` lists grades that differ
// between runs.
type smokeDef struct {
	Version     int        `json:"version"`
	Description string     `json:"description"`
	Operators   []string   `json:"operators"` // default operators of a fault
	Flags       []string   `json:"flags"`     // extra `sdobench suite` flags for every app
	Apps        []smokeApp `json:"apps"`
}

type smokeApp struct {
	Name     string       `json:"name"` // results subdirectory; default the pack's name
	Pack     string       `json:"pack"` // path in the repository
	Prefix   string       `json:"prefix"`
	Lanes    int          `json:"lanes"`
	LanePods int          `json:"lane_pods"`
	Faults   []smokeFault `json:"faults"`
}

type smokeFault struct {
	ID        string   `json:"id"`
	Operators []string `json:"operators"`
	Note      string   `json:"note"`
}

func loadSmoke(path string) (*smokeDef, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var d smokeDef
	if err := apppack.Decode(b, &d); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if d.Version < 1 || len(d.Apps) == 0 {
		return nil, fmt.Errorf("%s: needs version and apps", path)
	}
	names := map[string]bool{}
	for i := range d.Apps {
		a := &d.Apps[i]
		if a.Pack == "" || a.Prefix == "" || a.Lanes < 1 || len(a.Faults) == 0 {
			return nil, fmt.Errorf("%s: app %d needs pack, prefix, lanes and faults", path, i+1)
		}
		if a.Name == "" {
			a.Name = filepath.Base(a.Pack)
		}
		if names[a.Name] {
			return nil, fmt.Errorf("%s: app name %s twice", path, a.Name)
		}
		names[a.Name] = true
		for j, f := range a.Faults {
			if _, _, _, err := template.ParseID(f.ID); err != nil {
				return nil, fmt.Errorf("%s: %s fault %d: %w", path, a.Name, j+1, err)
			}
			if len(f.Operators) == 0 {
				a.Faults[j].Operators = d.Operators
			}
		}
	}
	return &d, nil
}

// pairs is the app's --pairs value.
func (a smokeApp) pairs() string {
	var out []string
	for _, f := range a.Faults {
		for _, o := range f.Operators {
			out = append(out, f.ID+";"+o)
		}
	}
	return strings.Join(out, ",")
}

// namespaces are the app's lane namespaces.
func (a smokeApp) namespaces() []string {
	var out []string
	for i := 1; i <= a.Lanes; i++ {
		out = append(out, fmt.Sprintf("%s%d", a.Prefix, i))
	}
	return out
}

// runSmoke implements `sdobench smoke [--def F] [--out DIR] [--hosts H] [--apps a,b]
// [--baseline-cache DIR|off] [--keep-lanes] [-- extra suite flags]` and
// `sdobench smoke compare DIR...`.
func runSmoke(args []string) int {
	if len(args) > 0 && args[0] == "compare" {
		return smokeCompare(os.Stdout, args[1:])
	}
	var extra []string
	for i, a := range args {
		if a == "--" {
			args, extra = args[:i], args[i+1:]
			break
		}
	}
	fs := flag.NewFlagSet("smoke", flag.ContinueOnError)
	defPath := fs.String("def", "suites/smoke.yaml", "smoke definition")
	outDir := fs.String("out", "", "results directory (default results/smoke-v<version>); the same command again resumes it")
	hosts := fs.String("hosts", "local", "where the lanes run (as for sdobench suite): local, or HOST:/path with `sdobench host setup` done")
	only := fs.String("apps", "", "only these apps (comma-separated names)")
	cache := fs.String("baseline-cache", "", "as for sdobench suite (\"off\" runs every noop and screen)")
	keep := fs.Bool("keep-lanes", false, "leave the lanes running and warm at the end")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	root := repoRoot()
	p := *defPath
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	def, err := loadSmoke(p)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	apps := def.Apps
	if *only != "" {
		apps = nil
		for _, a := range def.Apps {
			if contains(splitList(*only), a.Name) {
				apps = append(apps, a)
			}
		}
	}
	dir := *outDir
	if dir == "" {
		dir = filepath.Join(root, "results", fmt.Sprintf("smoke-v%d", def.Version))
	}
	if dir, err = filepath.Abs(dir); err != nil || os.MkdirAll(dir, 0o755) != nil {
		fmt.Fprintln(os.Stderr, "smoke: cannot make", dir)
		return 1
	}
	// One smoke at a time per results directory.
	lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err == nil {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "smoke: %s is in use by another smoke run (%v)\n", dir, err)
		return 1
	}
	defer lock.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := smokeRoom(ctx, apps, splitList(*hosts)); err != nil {
		fmt.Fprintln(os.Stderr, "smoke:", err)
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "smoke v%d: %d apps, results in %s\n", def.Version, len(apps), dir)
	start := time.Now()
	walls := map[string]float64{}
	codes := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, a := range apps {
		wg.Add(1)
		go func(a smokeApp) {
			defer wg.Done()
			sargs := []string{"suite", "--pack", a.Pack, "--namespace-prefix", a.Prefix, "--lanes", fmt.Sprint(a.Lanes),
				"--lane-pods", fmt.Sprint(a.LanePods), "--pairs", a.pairs(), "--out", filepath.Join(dir, a.Name), "--hosts", *hosts,
				fmt.Sprintf("--keep-lanes=%v", *keep)}
			if *cache != "" {
				sargs = append(sargs, "--baseline-cache", *cache)
			}
			sargs = append(append(sargs, def.Flags...), extra...)
			code := smokeChild(ctx, self, root, filepath.Join(dir, a.Name), a.Name, sargs)
			mu.Lock()
			walls[a.Name], codes[a.Name] = time.Since(start).Seconds(), code
			mu.Unlock()
		}(a)
	}
	wg.Wait()
	status := 0
	for _, c := range codes {
		if c != 0 {
			status = 1
		}
	}
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "smoke: interrupted; run the same command again to resume")
		return 1
	}
	sum := summarize(def, apps, dir, walls, time.Since(start).Seconds())
	if err := writeSummary(dir, sum); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "smoke: done in %s; %s\n", time.Since(start).Round(time.Second), filepath.Join(dir, "summary.md"))
	return status
}

// smokeChild runs one app's suite, its output to DIR/suite.log and, with the
// app's name in front, to stderr. The child gets SIGTERM if this process dies,
// so it undoes its fault rather than living on.
func smokeChild(ctx context.Context, self, root, dir, name string, args []string) int {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	logf, err := os.OpenFile(filepath.Join(dir, "suite.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer logf.Close()
	fmt.Fprintf(logf, "=== %s %s\n", time.Now().Format(time.RFC3339), strings.Join(args, " "))
	cmd := exec.Command(self, args...)
	cmd.Dir = root
	w := io.MultiWriter(logf, &prefixWriter{w: os.Stderr, prefix: "[" + name + "] "})
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = cmd.Process.Signal(syscall.SIGTERM) // the suite undoes its faults and stops
		err = <-done
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return 1
	}
	return 0
}

// smokeRoom checks that every host's cluster has room for all apps' lanes at
// once (each suite only checks its own, and they start together).
func smokeRoom(ctx context.Context, apps []smokeApp, hosts []string) error {
	need := 0
	var skip []string
	for _, a := range apps {
		need += a.Lanes * a.LanePods
		skip = append(skip, a.namespaces()...)
	}
	if need == 0 {
		return nil
	}
	if len(hosts) == 0 {
		hosts = []string{"local"}
	}
	for _, h := range hosts {
		name, path, _ := strings.Cut(h, ":")
		var room int
		var err error
		if name == "local" {
			room, err = clusterRoom(ctx, "kind-sdobench", skip)
		} else {
			if path == "" {
				path = "~/sdobench"
			}
			room, err = remoteRoom(ctx, name, path, "sdobench", skip)
		}
		if err != nil {
			return fmt.Errorf("pod room on %s: %w", name, err)
		}
		if room < need {
			return fmt.Errorf("%s: the lanes need %d pods, the cluster has room for %d (raise maxPods with deploy/cluster-up.sh, or fewer lanes)", name, need, room)
		}
		fmt.Fprintf(os.Stderr, "smoke: %s has room for %d pods, the lanes need %d\n", name, room, need)
	}
	return nil
}

// smokeSummary is summary.json: what a smoke run did, per app.
type smokeSummary struct {
	Version     int                    `json:"version"`
	WallSeconds float64                `json:"wall_seconds"`
	Apps        map[string]*appSummary `json:"apps"`
}

type appSummary struct {
	WallSeconds float64            `json:"wall_seconds"`
	Jobs        int                `json:"jobs"`
	Ran         int                `json:"ran"` // run by this smoke (not from the cache)
	FromCache   int                `json:"from_cache"`
	Invalid     []string           `json:"invalid,omitempty"` // "fault / operator seed N: reason: error"
	Retried     int                `json:"retried"`
	Leftovers   []string           `json:"node_leftovers,omitempty"`
	Grades      map[string]string  `json:"grades"` // "fault ; operator" -> grade, or "masked"
	MeanPhase   map[string]float64 `json:"mean_phase_seconds"`
	MeanRun     float64            `json:"mean_run_seconds"`
	EarlyStops  int                `json:"early_stops"`
	ResetsDone  int                `json:"resets"`
	Reused      int                `json:"reused"`
}

func summarize(def *smokeDef, apps []smokeApp, dir string, walls map[string]float64, wall float64) smokeSummary {
	sum := smokeSummary{Version: def.Version, WallSeconds: wall, Apps: map[string]*appSummary{}}
	for _, a := range apps {
		as := &appSummary{WallSeconds: walls[a.Name], Grades: map[string]string{}, MeanPhase: map[string]float64{}}
		sum.Apps[a.Name] = as
		for _, f := range a.Faults {
			as.Jobs += len(f.Operators) + 1 // + the screen
		}
		recs, err := run.ReadRecords(filepath.Join(dir, a.Name, "runs.jsonl"))
		if err != nil {
			as.Invalid = append(as.Invalid, "no results: "+err.Error())
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, a.Name, "retried.jsonl")); err == nil {
			as.Retried = strings.Count(string(b), "\n")
		}
		var phases run.Timing
		masked := map[string]bool{}
		for _, r := range recs {
			if r.Kind == run.KindScreen && r.Valid && r.BadSeconds() == 0 {
				masked[r.Fault] = true
			}
			if !r.Valid {
				as.Invalid = append(as.Invalid, fmt.Sprintf("%s / %s seed %d: %s: %s", r.Fault, r.Operator, r.Seed, r.InvalidReason, firstLineOf(r.Error)))
			}
			for _, l := range r.NodeLeftovers {
				as.Leftovers = append(as.Leftovers, r.Fault+": "+l)
			}
			if r.FromCache {
				as.FromCache++
				continue
			}
			as.Ran++
			as.MeanRun += r.Seconds
			if r.Stop != "" {
				as.EarlyStops++
			}
			if r.Reused {
				as.Reused++
			} else {
				as.ResetsDone++
			}
			phases.Add(r.Timing)
		}
		if as.Ran > 0 {
			as.MeanRun /= float64(as.Ran)
			for _, ph := range phases.Phases() {
				as.MeanPhase[ph.Name] = ph.Seconds / float64(as.Ran)
			}
		}
		for _, c := range run.Grade(recs, run.DefaultRules) {
			g := c.Grade
			if fl := c.Flags(); len(fl) > 0 {
				g += " + " + strings.Join(fl, ", ")
			}
			as.Grades[c.Fault+" ; "+c.Operator] = g
		}
		for _, f := range a.Faults {
			if masked[f.ID] {
				for _, o := range f.Operators {
					if o != "noop" {
						as.Grades[f.ID+" ; "+o] = "masked"
					}
				}
			}
		}
	}
	return sum
}

func firstLineOf(s string) string {
	first, _, _ := strings.Cut(s, "\n")
	if len(first) > 300 {
		first = first[:300] + "..."
	}
	return first
}

func writeSummary(dir string, sum smokeSummary) error {
	b, _ := json.MarshalIndent(sum, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), b, 0o644); err != nil {
		return err
	}
	var w strings.Builder
	fmt.Fprintf(&w, "# Smoke v%d\n\nWall clock %s.\n\n", sum.Version, (time.Duration(sum.WallSeconds) * time.Second).String())
	fmt.Fprintf(&w, "| app | wall | jobs | ran | cached | invalid | retried | node leftovers | early stops | resets / reused | mean s/run |\n|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, name := range sortedKeys(sum.Apps) {
		a := sum.Apps[name]
		fmt.Fprintf(&w, "| %s | %s | %d | %d | %d | %d | %d | %d | %d | %d / %d | %.0f |\n", name, (time.Duration(a.WallSeconds) * time.Second).String(),
			a.Jobs, a.Ran, a.FromCache, len(a.Invalid), a.Retried, len(a.Leftovers), a.EarlyStops, a.ResetsDone, a.Reused, a.MeanRun)
	}
	fmt.Fprintf(&w, "\n## Mean seconds per phase\n\n| app |")
	var names []string
	for _, ph := range (run.Timing{}).Phases() {
		names = append(names, ph.Name)
		fmt.Fprintf(&w, " %s |", ph.Name)
	}
	fmt.Fprintf(&w, "\n|---|%s\n", strings.Repeat("---|", len(names)))
	for _, name := range sortedKeys(sum.Apps) {
		fmt.Fprintf(&w, "| %s |", name)
		for _, n := range names {
			fmt.Fprintf(&w, " %.0f |", sum.Apps[name].MeanPhase[n])
		}
		fmt.Fprintln(&w)
	}
	for _, name := range sortedKeys(sum.Apps) {
		a := sum.Apps[name]
		fmt.Fprintf(&w, "\n## %s\n\n", name)
		for _, k := range sortedKeys(a.Grades) {
			fmt.Fprintf(&w, "- %s: **%s**\n", k, a.Grades[k])
		}
		for _, x := range a.Invalid {
			fmt.Fprintf(&w, "- invalid: %s\n", x)
		}
		for _, x := range a.Leftovers {
			fmt.Fprintf(&w, "- node leftover: %s\n", x)
		}
	}
	return os.WriteFile(filepath.Join(dir, "summary.md"), []byte(w.String()), 0o644)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// smokeCompare prints, for each graded (app, fault, operator), its grade in
// every run, and lists the ones whose grade differs. Exit status 1 on a flip.
func smokeCompare(w io.Writer, dirs []string) int {
	// --def F: compare only the faults F lists (runs made with an older version
	// of the definition hold faults it dropped).
	var only map[string]bool
	if len(dirs) > 1 && dirs[0] == "--def" {
		def, err := loadSmoke(dirs[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		only = map[string]bool{}
		for _, a := range def.Apps {
			for _, f := range a.Faults {
				only[a.Name+"|"+f.ID] = true
			}
		}
		dirs = dirs[2:]
	}
	if len(dirs) < 2 {
		fmt.Fprintln(os.Stderr, "usage: sdobench smoke compare [--def suites/smoke.yaml] DIR DIR...")
		return 2
	}
	grades := map[string][]string{}
	for i, d := range dirs {
		var s smokeSummary
		b, err := os.ReadFile(filepath.Join(d, "summary.json"))
		if err == nil {
			err = json.Unmarshal(b, &s)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", d, err)
			return 2
		}
		for app, a := range s.Apps {
			for k, g := range a.Grades {
				fault, _, _ := strings.Cut(k, " ; ")
				if only != nil && !only[app+"|"+fault] {
					continue
				}
				key := app + " | " + k
				if grades[key] == nil {
					grades[key] = make([]string, len(dirs))
				}
				grades[key][i] = g
			}
		}
	}
	flips := 0
	for _, k := range sortedKeys(grades) {
		gs := grades[k]
		same := true
		for _, g := range gs {
			same = same && g == gs[0]
		}
		mark := "  "
		if !same {
			mark, flips = "!=", flips+1
		}
		fmt.Fprintf(w, "%s %s: %s\n", mark, k, strings.Join(gs, " | "))
	}
	fmt.Fprintf(w, "%d of %d grades differ between runs\n", flips, len(grades))
	if flips > 0 {
		return 1
	}
	return 0
}
