package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/appreset"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// runAppReset implements `sdobench app snapshot|reset --dir GOLDEN`: the golden copy of a clean app (objects and
// volumes), and the in-place return to it. The last stdout line is the receipt (JSON). Exit 1: the reset did not
// end identical to the golden copy; the lane must be rebuilt.
func runAppReset(ctx context.Context, verb string, e env.Env, p *apppack.Pack, dir, freshFile string) int {
	if dir == "" {
		fmt.Fprintln(os.Stderr, "--dir is required")
		return 2
	}
	o := appreset.Options{Dir: dir, Volatile: p.Volatile, Stores: p.Stores, Log: func(s string) { fmt.Fprintln(os.Stderr, s) }}
	if freshFile != "" && verb == "snapshot" {
		var f appreset.Fingerprint
		if b, err := os.ReadFile(freshFile); err != nil {
			fmt.Fprintln(os.Stderr, "fresh fingerprint:", err)
			return 1
		} else if err := json.Unmarshal(b, &f); err != nil {
			fmt.Fprintln(os.Stderr, "fresh fingerprint:", err)
			return 1
		}
		o.Fresh = &f
	}
	if verb == "verify" {
		if err := appreset.Verify(ctx, e, o); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(`{"mode":"verify","match":true}`)
		return 0
	}
	do := appreset.Snapshot
	if verb == "reset" {
		do = appreset.Reset
	}
	rec, err := do(ctx, e, o)
	b, _ := json.Marshal(rec)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Println(string(b))
		return 1
	}
	fmt.Println(string(b))
	return 0
}

// runAppFingerprint implements `sdobench app fingerprint`: the stores' fingerprint (appreset.Fingerprint) as JSON on
// stdout, written to --out, and compared with --against (exit 1 and the differences on stderr).
func runAppFingerprint(ctx context.Context, e env.Env, p *apppack.Pack, out, against string) int {
	live, err := appreset.Take(ctx, e, p.Stores)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	b, _ := json.MarshalIndent(live, "", " ")
	if out != "" {
		if err := os.WriteFile(out, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	fmt.Println(string(b))
	if against == "" {
		return 0
	}
	var ref appreset.Fingerprint
	raw, err := os.ReadFile(against)
	if err == nil {
		err = json.Unmarshal(raw, &ref)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "reference fingerprint:", err)
		return 1
	}
	if diff := ref.Differences(live, p.Stores); len(diff) > 0 {
		fmt.Fprintln(os.Stderr, "the data stores differ from the reference: "+strings.Join(diff, "; "))
		return 1
	}
	return 0
}
