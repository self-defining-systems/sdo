package run

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// The ready gate (Config.ReadyFor): a run injects only into an app whose
// journeys had no bad second, and whose ReadyCmd (an attached operator's own
// "am I idle?" command) exited 0 on every poll, for the whole ReadyFor span.
// The gate is polled once more right before the fault's prepare step, or
// right before the inject when there is none, so nothing between the gate and
// the inject (a snapshot, the churn plan) goes unchecked. A gate that does not
// pass within ReadyTimeout injects nothing: the run is invalid InvalidNotReady.

// InvalidNotReady marks a run whose app or operator never passed the ready gate.
const InvalidNotReady = "not ready"

// readyPoll is how often the gate looks (a var for tests).
var readyPoll = 10 * time.Second

// readyCmdTimeout bounds one ReadyCmd call; a call that takes longer is busy.
const readyCmdTimeout = time.Minute

// maxReadyMisses caps the misses a record keeps (the first ones and the last).
const maxReadyMisses = 40

// ReadyGate is what the gate saw (Record.Ready).
type ReadyGate struct {
	For     float64 `json:"for_seconds"`
	Command string  `json:"command,omitempty"`
	Waited  float64 `json:"waited_seconds"` // from the gate's start until it passed (or gave up)
	// CheckedAt is the last poll that passed: right before the prepare step or the inject.
	CheckedAt time.Time   `json:"checked_at,omitempty"`
	Misses    []ReadyMiss `json:"misses,omitempty"`
}

// ReadyMiss is a poll that did not pass, merged with the identical polls right after it.
type ReadyMiss struct {
	At    time.Time `json:"at"`
	Why   string    `json:"why"`
	Times int       `json:"times"`
}

type readyGate struct {
	cfg  Config
	chk  traffic
	log  func(string, ...any)
	rec  *ReadyGate
	last time.Time // end of the span the previous poll checked
}

func newReadyGate(cfg Config, chk traffic, log func(string, ...any)) *readyGate {
	return &readyGate{cfg: cfg, chk: chk, log: log, rec: &ReadyGate{For: cfg.ReadyFor.Seconds(), Command: cfg.ReadyCmd}, last: time.Now()}
}

// poll checks the journeys since the previous poll and runs the command once;
// it returns why the app is not ready ("" when it is).
func (g *readyGate) poll(ctx context.Context) string {
	now := time.Now()
	var why []string
	// At least one poll interval back: the final poll may come right after
	// the gate passed, a span too short to hold a request.
	from := g.last
	if now.Sub(from) < readyPoll {
		from = now.Add(-readyPoll)
	}
	s := checker.Impact(g.chk.Results().Buckets, from, now)
	switch {
	case s.Requests == 0:
		why = append(why, "journeys: no requests")
	case s.BadSeconds > 0:
		why = append(why, fmt.Sprintf("journeys: %d bad seconds", s.BadSeconds))
	}
	if g.cfg.ReadyCmd != "" {
		if w := runReadyCmd(ctx, g.cfg.Env, g.cfg.ReadyCmd); w != "" {
			why = append(why, "operator: "+w)
		}
	}
	g.last = now
	w := strings.Join(why, "; ")
	if w != "" {
		g.miss(now, w)
	}
	return w
}

func (g *readyGate) miss(at time.Time, why string) {
	m := g.rec.Misses
	if n := len(m); n > 0 && m[n-1].Why == why {
		m[n-1].Times++
		return
	}
	if len(m) >= maxReadyMisses {
		m = append(m[:maxReadyMisses/2], m[len(m)-maxReadyMisses/2+1:]...)
	}
	g.rec.Misses = append(m, ReadyMiss{At: at, Why: why, Times: 1})
}

// wait polls until the gate held for ReadyFor, or fails after ReadyTimeout.
func (g *readyGate) wait(ctx context.Context) error {
	start := time.Now()
	defer func() { g.rec.Waited = time.Since(start).Seconds() }()
	g.log("ready gate: journeys clean%s for %s (at most %s)", map[bool]string{true: " and the ready command idle", false: ""}[g.cfg.ReadyCmd != ""], g.cfg.ReadyFor, g.cfg.ReadyTimeout)
	var green time.Time
	last := ""
	for {
		if !sleep(ctx, readyPoll) {
			return ctx.Err()
		}
		from := g.last
		why := g.poll(ctx)
		if why == "" {
			if green.IsZero() {
				green = from
			}
			if time.Since(green) >= g.cfg.ReadyFor {
				g.rec.CheckedAt = g.last
				return nil
			}
		} else {
			green = time.Time{}
			if why != last {
				g.log("ready gate: %s", why)
			}
		}
		last = why
		if time.Since(start) >= g.cfg.ReadyTimeout {
			return fmt.Errorf("not ready for %s within %s: %s", g.cfg.ReadyFor, g.cfg.ReadyTimeout, last)
		}
	}
}

// final is the last poll, right before the prepare step or the inject.
func (g *readyGate) final(ctx context.Context) error {
	if why := g.poll(ctx); why != "" {
		return fmt.Errorf("not ready at the final check before the inject: %s", why)
	}
	g.rec.CheckedAt = g.last
	return nil
}

// runReadyCmd runs cmd with `sh -c` and the lane in its environment. It
// returns "" on exit 0, else the first line of its output (or how it failed).
func runReadyCmd(ctx context.Context, e env.Env, cmd string) string {
	e = e.WithDefaults()
	ctx, cancel := context.WithTimeout(ctx, readyCmdTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, "sh", "-c", cmd)
	c.Env = append(os.Environ(), "SDOBENCH_NAMESPACE="+e.Namespace, "SDOBENCH_KUBE_CONTEXT="+e.KubeContext, "SDOBENCH_KIND_CLUSTER="+e.KindCluster)
	var out bytes.Buffer
	c.Stdout = &out
	env.KillGroup(c)
	err := c.Run()
	if err == nil {
		return ""
	}
	line := ""
	if sc := bufio.NewScanner(&out); sc.Scan() {
		line = strings.TrimSpace(sc.Text())
	}
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return fmt.Sprintf("ready command timed out after %s", readyCmdTimeout)
	case line != "":
		return line
	case errors.As(err, &ee):
		return fmt.Sprintf("ready command exit %d", ee.ExitCode())
	default:
		return "ready command: " + err.Error()
	}
}
