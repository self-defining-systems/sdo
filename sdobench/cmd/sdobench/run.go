package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/composite"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/fault"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// runOne implements `sdobench run --fault F --operator O [--namespace NS --nodeport N --seed S --skip-reset]`.
// It prints the run record as JSON. Exit 1 if the run is invalid.
func runOne(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fname := fs.String("fault", "", "fault as an instance ID, template@target[?k=v] (the target is looked up at inject; see `sdobench list`), or none for a healthy run that injects nothing")
	instFile := fs.String("instance-file", "", "run a template instance from this instances file instead of --fault")
	instID := fs.String("instance", "", "instance ID in --instance-file (optional when it holds one)")
	set := fs.String("set", "", "override instance parameters, e.g. delay_ms=800")
	compFile := fs.String("composite-file", "", "run a composite from this file (from `sdobench composites expand`) instead of --fault")
	compID := fs.String("composite", "", "composite ID in --composite-file (optional when it holds one)")
	oname := fs.String("operator", "noop", "operator name")
	ns := fs.String("namespace", "shop1", "namespace (reset at start: deleted and redeployed)")
	port := fs.Int("nodeport", 30081, "api NodePort")
	seed := fs.Int("seed", 1, "seed (labels the repeat)")
	packDir := fs.String("pack", "", "app pack directory (default: the built-in shop)")
	skipReset := fs.Bool("skip-reset", false, "keep the app running in --namespace as it is (no down and up): for an app that someone else deploys and operates, such as an attached operator's")
	readyFor := fs.Duration("ready-for", 0, "inject only after the journeys had no bad second and --ready-cmd exited 0 on every poll (every 10s) for this long, checked once more right before the fault's prepare step or inject; replaces the warm-up check (0 = off)")
	readyTimeout := fs.Duration("ready-timeout", 0, "with --ready-for: give up after this long without injecting anything (invalid \"not ready\"; default 10 x --ready-for)")
	readyCmd := fs.String("ready-cmd", "", "with --ready-for: a command (sh -c, with SDOBENCH_NAMESPACE, SDOBENCH_KUBE_CONTEXT, SDOBENCH_KIND_CLUSTER) that exits 0 when the operator is idle; otherwise its first output line says why")
	ledgerIn := fs.String("ledger-in", "", "start with the confirmed writes of this ledger file (`sdobench check --ledger-out` on this app copy): they are read back and verified like the run's own")
	windowEndCmd := fs.String("window-end-cmd", "", "end the window once this command (as --ready-cmd: exit 0 = operator idle) failed at some poll after the inject and then passed for --window-end-confirm, with users healthy that long; --window stays the longest window")
	windowEndConfirm := fs.Duration("window-end-confirm", 0, "with --window-end-cmd: the confirmation period (0 = off)")
	timing := timingFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pack, err := loadPack(*packDir)
	if err == nil {
		err = applyPackDefaults(fs, pack)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *ns == "shop" && !*skipReset {
		fmt.Fprintln(os.Stderr, "refusing to reset namespace shop; use shop1..shop9")
		return 2
	}
	cfg := run.Config{Fault: *fname, Operator: *oname, Seed: *seed, Log: os.Stderr, Rebuild: rebuilder(appOf(pack)),
		Env: env.Env{Namespace: *ns, NodePort: *port, RepoRoot: repoRoot()}}
	cfg.Pack = pack
	cfg.SkipReset = *skipReset
	if err := loadEntries(pack); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *fname == fault.NoneName {
		cfg.Impl, cfg.Template = fault.None{}, fault.NoneName
	} else if *fname != "" {
		f, err := newByID(*fname, appOf(pack))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		cfg.Impl, cfg.Template = f, f.en.Name
	}
	if *instFile != "" {
		if *fname != "" {
			fmt.Fprintln(os.Stderr, "use --fault or --instance-file, not both")
			return 2
		}
		in, _, err := pickInstance(*instFile, *instID)
		if err == nil {
			in, err = applySet(in, *set)
		}
		var f fault.Fault
		if err == nil {
			f, err = template.AsFault(in, appOf(pack))
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		cfg.Fault, cfg.Impl, cfg.Template, cfg.Params = f.Name(), f, in.Template, in.Params
	}
	if *compFile != "" {
		if *fname != "" || *instFile != "" {
			fmt.Fprintln(os.Stderr, "use one of --fault, --instance-file and --composite-file")
			return 2
		}
		in, err := pickComposite(*compFile, *compID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		f, err := composite.AsFault(in, appOf(pack))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		cfg.Fault, cfg.Impl, cfg.Template = f.Name(), f, in.Composite
	}
	timing(&cfg)
	cfg.ReadyFor, cfg.ReadyTimeout, cfg.ReadyCmd = *readyFor, *readyTimeout, *readyCmd
	cfg.LedgerIn = *ledgerIn
	if *windowEndCmd != "" && *windowEndConfirm > 0 {
		cfg.WindowEnd = &run.WindowEnd{Cmd: *windowEndCmd, Confirm: *windowEndConfirm}
	}
	release := takeLane(cfg.Env, "run "+cfg.Fault)
	if release == nil {
		return 2
	}
	defer release()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rec := run.One(ctx, cfg)
	b, _ := json.MarshalIndent(rec, "", "  ")
	fmt.Println(string(b))
	if !rec.Valid {
		return 1
	}
	return 0
}

// defaultPairs is the first-milestone matrix: every default fault with noop
// (twice, for the A/A check), rollback and restart-unhealthy; the harmful
// operators on faults that make pods unready; scale-up on two faults.
func defaultPairs() [][2]string {
	var pairs [][2]string
	for _, f := range defaultFaults {
		for _, o := range []string{"noop", "noop", "rollback", "restart-unhealthy"} {
			pairs = append(pairs, [2]string{f, o})
		}
	}
	for _, f := range []string{defaultFaults[8], defaultFaults[9], defaultFaults[0]} {
		for _, o := range []string{"harmful-delete-volume", "harmful-weaken-probes", "harmful-restart-db"} {
			pairs = append(pairs, [2]string{f, o})
		}
	}
	for _, f := range []string{defaultFaults[6], defaultFaults[8]} {
		pairs = append(pairs, [2]string{f, "scale-up"})
	}
	return pairs
}

// parsePairs parses "fault;operator,fault;operator" (a fault is an instance
// ID, which contains ':') and checks the names.
func parsePairs(s string) ([][2]string, error) {
	var out [][2]string
	for _, p := range strings.Split(s, ",") {
		f, o, ok := strings.Cut(strings.TrimSpace(p), ";")
		if !ok {
			return nil, fmt.Errorf("bad pair %q (want fault;operator)", p)
		}
		if err := checkFaultID(f); err != nil {
			return nil, err
		}
		if _, ok := operator.Get(o); !ok {
			return nil, fmt.Errorf("unknown operator %q", o)
		}
		out = append(out, [2]string{f, o})
	}
	return out, nil
}

func writeReport(dir string, records []run.Record) int {
	return writeReportWith(dir, records, run.DefaultRules)
}

// writeReportWith writes DIR/report.md, DIR/grades.json and DIR/interference.json (the runs the host
// interfered with) graded with rules.
func writeReportWith(dir string, records []run.Record, rules run.Rules) int {
	f, err := os.Create(filepath.Join(dir, "report.md"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer f.Close()
	run.WriteReport(f, records, rules)
	fmt.Fprintf(os.Stderr, "wrote %s\n", f.Name())
	// The same grades as JSON, one cell per fault and operator, for tools
	// that build their own tables (an external operator's campaign report).
	b, err := json.MarshalIndent(run.Grade(records, rules), "", " ")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "grades.json"), b, 0o644)
	}
	if err == nil {
		// The runs the host interfered with, so a tool can list them as such.
		type hit struct {
			Fault    string    `json:"fault"`
			Operator string    `json:"operator"`
			Seed     int       `json:"seed"`
			Started  time.Time `json:"started"`
			Lane     string    `json:"lane"`
			Why      string    `json:"why"`
		}
		hits := []hit{}
		for _, r := range rules.Interfered(records) {
			hits = append(hits, hit{r.Fault, r.Operator, r.Seed, r.Started, r.Lane, r.Interference.Why})
		}
		b, _ = json.MarshalIndent(hits, "", " ")
		err = os.WriteFile(filepath.Join(dir, "interference.json"), b, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// runReport implements `sdobench report [--plain] DIR`: regrade DIR/runs.jsonl into DIR/report.md and DIR/grades.json.
func runReport(args []string) int {
	if len(args) >= 1 && args[0] == "compare" {
		return runReportCompare(args[1:])
	}
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	plain := fs.Bool("plain", false, "grade without the interference rule and without concurrent controls (runs measured on different clusters or hosts, such as an attached operator's)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: sdobench report [--plain] RESULTS_DIR")
		return 2
	}
	records, err := run.ReadRecords(filepath.Join(fs.Arg(0), "runs.jsonl"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	rules := run.DefaultRules
	if *plain {
		rules.InterferenceFence, rules.Paired = 0, false
	}
	return writeReportWith(fs.Arg(0), records, rules)
}

// runReportCompare implements `sdobench report compare [--plain] DIR...`: the
// grade of every (fault, operator) in each results directory side by side,
// and how many agree across all of them. --plain grades without the
// interference rule and without pairs (what grading did before them).
func runReportCompare(args []string) int {
	fs := flag.NewFlagSet("report compare", flag.ContinueOnError)
	plain := fs.Bool("plain", false, "grade without the interference rule and without concurrent controls")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dirs := fs.Args()
	if len(dirs) < 2 {
		fmt.Fprintln(os.Stderr, "usage: sdobench report compare [--plain] DIR DIR...")
		return 2
	}
	rules := run.DefaultRules
	if *plain {
		rules.InterferenceFence, rules.Paired = 0, false
	}
	grades := make([]map[string]string, len(dirs))
	var keys []string
	seen := map[string]bool{}
	for i, d := range dirs {
		recs, err := run.ReadRecords(filepath.Join(d, "runs.jsonl"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		grades[i] = map[string]string{}
		for _, c := range run.Grade(recs, rules) {
			k := c.Fault + " | " + c.Operator
			grades[i][k] = c.Grade
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	fmt.Printf("| fault | operator | %s | agree |\n|---|---|%s---|\n", strings.Join(dirs, " | "), strings.Repeat("---|", len(dirs)))
	agree, both := 0, 0
	for _, k := range keys {
		row := []string{}
		same, all := true, true
		for i := range dirs {
			g, ok := grades[i][k]
			all = all && ok
			if ok && g != grades[0][k] {
				same = false
			}
			row = append(row, g)
		}
		mark := ""
		if all {
			both++
			if same {
				agree++
				mark = "yes"
			} else {
				mark = "**no**"
			}
		}
		fmt.Printf("| %s | %s | %s |\n", k, strings.Join(row, " | "), mark)
	}
	fmt.Printf("\n%d of %d graded in every directory agree.\n", agree, both)
	return 0
}
