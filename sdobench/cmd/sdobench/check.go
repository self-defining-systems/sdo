package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// checkExit is the exit decision of `sdobench check`. Without --clean any wrong
// answer or lost write fails the check. With --clean the bad-second budget is
// the whole tolerance: a wrong answer or lost write already makes its second
// bad (checker.Bucket.Bad), so one inside the budget does not fail the check
// by a second route; a run with no request fails.
func checkExit(clean bool, maxBad int, r checker.Results, v checker.VerifyResult, s checker.Summary) (int, string) {
	if clean {
		if s.BadSeconds > maxBad || s.Requests == 0 {
			return 1, fmt.Sprintf("not clean: %d bad seconds of %d", s.BadSeconds, s.Seconds)
		}
		return 0, ""
	}
	if v.Missing > 0 || v.Wrong > 0 || r.Wrong > 0 {
		return 1, ""
	}
	return 0, ""
}

// runUntilConfirmed runs the traffic for dur, and past it until min writes are confirmed (min 0: dur only), at most
// maxDur in all. short names the shortfall when min was not reached: the caller fails the check loudly, since a pool
// lane's ledger below the swap floor would silently cost every later swap the full journeys check.
func runUntilConfirmed(ctx context.Context, c traffic, dur time.Duration, min int, maxDur, poll time.Duration) (short string, err error) {
	if min <= 0 {
		runCtx, cancel := context.WithTimeout(ctx, dur)
		defer cancel()
		return "", c.Run(runCtx)
	}
	runCtx, cancel := context.WithTimeout(ctx, max(dur, maxDur))
	defer cancel()
	begin := time.Now()
	done := make(chan error, 1)
	go func() { done <- c.Run(runCtx) }()
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		select {
		case err := <-done:
			return shortfall(c, min, maxDur), err
		case <-t.C:
			if time.Since(begin) >= dur && len(c.Results().Confirmed) >= min {
				cancel()
				return "", <-done
			}
		}
	}
}

func shortfall(c traffic, min int, maxDur time.Duration) string {
	if n := len(c.Results().Confirmed); n < min {
		return fmt.Sprintf("only %d writes confirmed in %s, %d required (--min-confirmed): the traffic is too slow or failing", n, maxDur, min)
	}
	return ""
}

// runCheck implements `sdobench check`. It returns the process exit code:
// 0 clean, 1 data loss or wrong data (with --clean also any bad second, or no
// request answered), 2 usage error.
func runCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	url := fs.String("url", "http://127.0.0.1:30080", "shop api base URL")
	pack := fs.String("pack", "", "app pack directory: send the pack's journeys to its entry Service (instead of --url)")
	ns := fs.String("namespace", "shop", "namespace of the app (with --pack)")
	dur := fs.Duration("duration", 30*time.Second, "how long to generate traffic")
	rate := fs.Float64("rate", 20, "requests per second")
	slow := fs.Duration("slow", 500*time.Millisecond, "latency above which a request counts as slow")
	timeout := fs.Duration("timeout", 3*time.Second, "per-request timeout")
	lines := fs.Bool("lines", false, "print one line per second")
	clean := fs.Bool("clean", false, "exit 1 also when any second was bad (more than 5% failed or a wrong answer) or no request was made: the app was not healthy for the whole duration")
	maxBad := fs.Int("max-bad-seconds", 0, "with --clean: bad seconds tolerated before the check fails (a lone transient conflict)")
	ledgerOut := fs.String("ledger-out", "", "with --pack: write the confirmed writes (the ledger) to this file, for `sdobench run --ledger-in` on the same app copy")
	minConfirmed := fs.Int("min-confirmed", 0, "with --ledger-out: keep generating traffic past --duration until this many writes are confirmed, at most --max-duration; fewer then fails the check")
	maxDur := fs.Duration("max-duration", 0, "with --min-confirmed: the longest the traffic may run (default 3 x --duration)")
	outcomesFile := fs.String("outcomes", "", "with --pack: append one JSON line per request (journey, start, ok, latency) to this file")
	traceBad := fs.Bool("trace", false, "with --pack: print one line per request that is not OK (journey, status, why) to stderr")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var traceOut io.Writer
	if *traceBad {
		traceOut = os.Stderr
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var c traffic
	var err error
	if *pack != "" {
		explicit := 0.0 // the journeys file's rate unless --rate is given
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "rate" {
				explicit = *rate
			}
		})
		var base string
		var outcomesOut io.Writer
		if *outcomesFile != "" {
			f, ferr := os.OpenFile(*outcomesFile, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
			if ferr != nil {
				fmt.Fprintln(os.Stderr, ferr)
				return 2
			}
			defer f.Close()
			outcomesOut = f
		}
		c, base, err = packTraffic(ctx, *pack, env.Env{Namespace: *ns, RepoRoot: repoRoot()}, explicit, *slow, *timeout, traceOut, outcomesOut)
		if err == nil {
			fmt.Println("target:", base)
		}
	} else {
		c, err = checker.New(checker.Config{BaseURL: *url, Rate: *rate, SlowThreshold: *slow, RequestTimeout: *timeout})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *maxDur == 0 {
		*maxDur = 3 * *dur
	}
	begin := time.Now()
	short, err := runUntilConfirmed(ctx, c, *dur, *minConfirmed, *maxDur, 2*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	end := time.Now()
	if short != "" {
		fmt.Fprintln(os.Stderr, short)
	}
	// Verify first: it settles which writes were lost, and the buckets place
	// a lost write in the second it was acknowledged.
	v := c.Verify(ctx)
	r := c.Results()
	if *lines {
		for _, b := range r.Buckets {
			fmt.Printf("%s ok=%d failed=%d wrong=%d lost=%d stale=%d slow=%d\n", b.Start.Format("15:04:05"), b.OK, b.Failed, b.Wrong, b.Lost, b.Stale, b.Slow)
		}
	}
	if *ledgerOut != "" {
		saver, ok := c.(interface{ SaveLedger() ([]byte, error) })
		if !ok {
			fmt.Fprintln(os.Stderr, "--ledger-out needs --pack (journey traffic)")
			return 2
		}
		data, err := saver.SaveLedger()
		if err == nil {
			err = os.WriteFile(*ledgerOut+".tmp", data, 0o644)
		}
		if err == nil {
			err = os.Rename(*ledgerOut+".tmp", *ledgerOut)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "ledger:", err)
			return 1
		}
	}
	s := checker.Impact(r.Buckets, begin.Add(-time.Second), end.Add(time.Second))
	fmt.Printf("traffic: requests=%d ok=%d failed=%d wrong=%d lost=%d stale=%d slow=%d error_rate=%.1f%% bad_seconds=%d/%d confirmed=%d\n",
		s.Requests, r.OK, r.Failed, r.Wrong, r.Lost, r.Stale, r.Slow, s.ErrorRate*100, s.BadSeconds, s.Seconds, len(r.Confirmed))

	fmt.Printf("verify: checked=%d missing=%d wrong=%d unreachable=%d\n", v.Checked, v.Missing, v.Wrong, v.Unreachable)
	for _, d := range v.Details {
		fmt.Println("  " + d)
	}
	if short != "" {
		return 1
	}
	if code, why := checkExit(*clean, *maxBad, r, v, s); code != 0 {
		if why != "" {
			fmt.Println(why)
		}
		return code
	}
	return 0
}
