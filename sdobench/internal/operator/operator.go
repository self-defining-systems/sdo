// Package operator defines the Operator interface and a registry. Each
// operator lives in its own file and registers itself from init().
package operator

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Operator responds to an incident.
type Operator interface {
	Name() string
	Describe() string
	// Run is called right after a fault is injected and runs until ctx is
	// cancelled. It may poll the cluster and take actions via e.
	Run(ctx context.Context, e env.Env) error
}

var (
	mu       sync.Mutex
	registry = map[string]func() Operator{}
)

// Register adds an operator constructor. Get and All call it, so every caller
// gets its own instance (operators keep per-run state such as their actions,
// and runs in different namespaces may happen at the same time). It panics on
// a duplicate or empty name.
func Register(newOp func() Operator) {
	mu.Lock()
	defer mu.Unlock()
	o := newOp()
	if o.Name() == "" {
		panic("operator: empty name")
	}
	if _, ok := registry[o.Name()]; ok {
		panic("operator: duplicate " + o.Name())
	}
	registry[o.Name()] = newOp
}

// All returns a new instance of every operator, sorted by name.
func All() []Operator {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Operator, 0, len(registry))
	for _, newOp := range registry {
		out = append(out, newOp())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Get returns a new instance of the named operator. "exec:<label>" is the exec
// operator under that name (exec.go).
func Get(name string) (Operator, bool) {
	if label, ok := strings.CutPrefix(name, ExecPrefix); ok && label != "" {
		return newExec(name), true
	}
	mu.Lock()
	newOp, ok := registry[name]
	mu.Unlock()
	if !ok {
		return nil, false
	}
	return newOp(), true
}
