package main

import (
	"flag"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// --active-every sets the sample interval; 0 turns sampling off; a suite
// passes every run flag on to its workers.
func TestActiveEveryFlag(t *testing.T) {
	for args, want := range map[string]time.Duration{"": run.DefaultActiveEvery, "--active-every=30s": 30 * time.Second, "--active-every=0": -1} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		apply := timingFlags(fs)
		var argv []string
		if args != "" {
			argv = []string{args}
		}
		if err := fs.Parse(argv); err != nil {
			t.Fatal(err)
		}
		var cfg run.Config
		apply(&cfg)
		if cfg.ActiveEvery != want {
			t.Errorf("%q: ActiveEvery %s, want %s", args, cfg.ActiveEvery, want)
		}
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	timingFlags(fs)
	for _, n := range runFlagNames {
		if fs.Lookup(n) == nil {
			t.Errorf("runFlagNames lists %q, which timingFlags does not define", n)
		}
	}
	fs.VisitAll(func(f *flag.Flag) {
		found := false
		for _, n := range runFlagNames {
			found = found || n == f.Name
		}
		if !found {
			t.Errorf("timingFlags defines %q, which a suite does not pass on (runFlagNames)", f.Name)
		}
	})
}
