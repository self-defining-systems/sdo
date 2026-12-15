package main

import (
	"fmt"
	"os"

	"github.com/self-defining-systems/sdo/sdobench/internal/benchview"
)

// runViewCheck implements `sdobench view-check DIR`: check an operator's
// collected directory (BENCH_OUT) against the view contract (sdobench.view/v1).
// Exit 0 when DIR has a view with no problem (or no view.json at all), 1 otherwise.
func runViewCheck(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: sdobench view-check DIR   (the collected directory holding view.json)")
		return 2
	}
	dir := args[0]
	v, probs, err := benchview.Load(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "view-check:", err)
		return 1
	}
	if v == nil && len(probs) == 0 {
		fmt.Printf("%s: no %s (the operator shows no panels)\n", dir, benchview.File)
		return 0
	}
	for _, p := range probs {
		fmt.Println(p.String())
	}
	if v != nil {
		for _, p := range v.Panels {
			if p.Type != benchview.PanelTranscript {
				continue
			}
			if _, err := benchview.LoadTranscript(dir, v, p.File, 1<<30); err != nil {
				fmt.Printf("panel %s: %v\n", p.Title, err)
				probs = append(probs, benchview.Problem{Where: p.Title, Why: err.Error()})
			}
		}
		fmt.Printf("%s: %d summary values, %d events, %d panels, %d hidden globs, %d problems\n", dir, len(v.Summary), len(v.Events), len(v.Panels), len(v.Hide), len(probs))
	}
	if len(probs) > 0 {
		return 1
	}
	return 0
}
