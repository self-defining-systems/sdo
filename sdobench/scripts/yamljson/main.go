// Command yamljson prints, for each file argument, the value the repository's
// own YAML reader (apppack.Decode) produces, one JSON object per line:
// {"path": ..., "value": ...} or {"path": ..., "error": ...}. scripts/check-yaml.py
// compares it with a standard YAML 1.2 reader so the two never disagree silently.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
)

type result struct {
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
	Error string `json:"error,omitempty"`
}

func main() {
	enc := json.NewEncoder(os.Stdout)
	for _, p := range os.Args[1:] {
		r := result{Path: p}
		b, err := os.ReadFile(p)
		if err == nil {
			err = apppack.Decode(b, &r.Value)
		}
		if err != nil {
			r.Error = err.Error()
		}
		if err := enc.Encode(r); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}
