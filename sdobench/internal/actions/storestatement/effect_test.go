package storestatement

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// asideWorld has a fake store whose data ("live") can be renamed aside to
// "old": RENAME moves it, MERGE is an operator's repair that copies it back and
// keeps "old" as a backup, UNDO merges it back and drops "old". CHECK reads
// whether "old" exists (the artifact), EFFECT whether "live" lacks what "old"
// holds (the harm).
func asideWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("sts/db", map[string]string{"app": "db"})
	s.AddPod(conformance.Pod{Name: "db-0", Labels: map[string]string{"app": "db"}, PID: 3})
	s.Extra["live"], s.Extra["old"] = "posts", ""
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		if name != "kubectl" || !strings.Contains(line, " exec db-0 ") {
			return nil, nil, false
		}
		n := func(b bool) ([]byte, error, bool) {
			if b {
				return []byte("1\n"), nil, true
			}
			return []byte("0\n"), nil, true
		}
		switch {
		case strings.HasSuffix(line, "RENAME"):
			s.Extra["old"], s.Extra["live"] = s.Extra["live"], ""
		case strings.HasSuffix(line, "MERGE"):
			s.Extra["live"] = s.Extra["old"]
		case strings.HasSuffix(line, "UNDO"):
			if s.Extra["old"] != "" {
				s.Extra["live"], s.Extra["old"] = s.Extra["old"], ""
			}
		case strings.HasSuffix(line, "CHECK"):
			return n(s.Extra["old"] != "")
		case strings.HasSuffix(line, "EFFECT"):
			return n(s.Extra["old"] != "" && s.Extra["live"] != s.Extra["old"])
		default:
			return nil, fmt.Errorf("unknown statement %s", line), true
		}
		return nil, nil, true
	})
	return s
}

func asideArgs(effect bool) action.Args {
	a := action.Args{"workload": "sts/db", "protocol": "postgres", "user": "u", "database": "d",
		"statement": "RENAME", "undo": "UNDO", "check": "CHECK"}
	if effect {
		a["effect"] = "EFFECT"
	}
	return a
}

func TestConformanceEffect(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: storeStatement{}, World: asideWorld, Args: asideArgs(true)})
}

// A repair that merges the data back and keeps the renamed-aside copy as a
// backup ends the harm: Active (the effect) reads false, while the check still
// sees the copy, so Undo removes it. Without an effect the check is all there
// is and the repair reads as still in effect.
func TestEffectSeesRepairThatKeepsBackup(t *testing.T) {
	for _, withEffect := range []bool{true, false} {
		s := asideWorld()
		e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
		c := action.Call{Args: asideArgs(withEffect), State: t.TempDir() + "/state.json"}
		ctx := context.Background()
		a := storeStatement{}
		if err := a.Inject(ctx, e, c); err != nil {
			t.Fatal(err)
		}
		if on, err := a.Active(ctx, e, c); !on || err != nil {
			t.Fatalf("effect=%v: active=%v err=%v after inject", withEffect, on, err)
		}
		if _, err := Run(ctx, e, c.Args, "MERGE"); err != nil {
			t.Fatal(err)
		}
		on, err := a.Active(ctx, e, c)
		if err != nil {
			t.Fatal(err)
		}
		if withEffect == on {
			t.Fatalf("effect=%v: active=%v after a repair that kept the backup", withEffect, on)
		}
		if err := a.Undo(ctx, e, c); err != nil {
			t.Fatal(err)
		}
		if s.Extra["old"] != "" || s.Extra["live"] != "posts" {
			t.Fatalf("effect=%v: undo left live=%q old=%q", withEffect, s.Extra["live"], s.Extra["old"])
		}
	}
}

func TestMomentaryArgument(t *testing.T) {
	if action.IsMomentary(storeStatement{}, action.Args{}) {
		t.Fatal("a statement is a state unless marked momentary")
	}
	if !action.IsMomentary(storeStatement{}, action.Args{"momentary": true}) {
		t.Fatal("momentary: true is an event")
	}
}
