package fault

import (
	"context"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// NoneName is the fault of a healthy run (`sdobench run --fault none`): the run
// goes through every phase but injects nothing, so whatever the operator does
// or says in its window happens on a healthy app (a false alarm).
const NoneName = "none"

// None injects nothing.
type None struct{}

func (None) Name() string                                  { return NoneName }
func (None) Family() Family                                { return Environment }
func (None) Describe() string                              { return "no fault: a healthy run" }
func (None) Persistence() Persistence                      { return PerArtifact }
func (None) LegitimateRemovals() []string                  { return nil }
func (None) Inject(context.Context, env.Env) error         { return nil }
func (None) Active(context.Context, env.Env) (bool, error) { return false, nil }
func (None) Undo(context.Context, env.Env) error           { return nil }
