package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/onboard"
)

type undoFake struct {
	undoErr, readErr error
	left             bool
}

func (f undoFake) Undo(context.Context, env.Env) error { return f.undoErr }
func (f undoFake) ResidueActive(context.Context, env.Env) (bool, error) {
	return f.left, f.readErr
}

// A residue read that fails is not a clean undo: it is recorded and counts as
// state left, so admission and check-instance do not pass it.
func TestUndoTrialFailedResidueReadIsNotClean(t *testing.T) {
	var tr onboard.Trial
	undoTrial(context.Background(), env.Env{}, undoFake{readErr: errors.New("kubectl: timeout")}, &tr)
	if !tr.ActiveAfterUndo || !strings.Contains(tr.UndoError, "kubectl: timeout") {
		t.Fatalf("failed read: active_after_undo=%v undo_error=%q, want true and the error", tr.ActiveAfterUndo, tr.UndoError)
	}
	tr = onboard.Trial{}
	undoTrial(context.Background(), env.Env{}, undoFake{undoErr: errors.New("undo broke"), readErr: errors.New("read broke")}, &tr)
	if !strings.Contains(tr.UndoError, "undo broke") || !strings.Contains(tr.UndoError, "read broke") {
		t.Fatalf("both errors must be kept: %q", tr.UndoError)
	}
	tr = onboard.Trial{}
	undoTrial(context.Background(), env.Env{}, undoFake{left: true}, &tr)
	if !tr.ActiveAfterUndo || tr.UndoError != "" {
		t.Fatalf("step left: %+v", tr)
	}
	tr = onboard.Trial{}
	undoTrial(context.Background(), env.Env{}, undoFake{}, &tr)
	if tr.ActiveAfterUndo || tr.UndoError != "" {
		t.Fatalf("clean undo: %+v", tr)
	}
}
