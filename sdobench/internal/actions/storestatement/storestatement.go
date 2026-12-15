// Package storestatement is the store-statement action: it runs a statement
// against a dependency with the dependency's own client, inside the
// dependency's pod. The client for each protocol is a Driver (one file per
// protocol: postgres.go, redis.go, mysql.go, ...). What to run is content: the
// statement that damages, the one that restores exactly what it changed, and a
// check that is true while the damage is in place. Inject runs the statement
// only when the check says it is not in place, so it is idempotent even when
// the statement itself is not.
//
// A statement (statement, undo, check, capture) is one of:
//
//   - a plain string: legacy form, split on white space by the driver (quoted
//     words kept whole); several may be joined with ";;" (each runs on its own,
//     in order). Cannot carry a value with an embedded space reliably.
//   - a list of strings: one statement given as already-split tokens (an
//     argv), passed to the client untouched — the only way to run a statement
//     whose tokens hold embedded white space, quoting or binary bytes exactly
//     (redis EVAL with a Lua script, a value with spaces). A content file can
//     provide this list directly.
//   - a list of the above: several statements, each a string or a token list,
//     run in order.
//
// A fault that must give back the prior value (a setting, a password hash)
// names a capture statement (same three forms). Inject runs it once, before
// the first change, and keeps the output in the call's state file;
// {{captured}} (or {{captured.N}} for the Nth group of capture_pattern) in the
// statement, undo and check is replaced by it, in every string found inside
// them (including inside a token list). With a capture, the check cannot be
// true before Inject captured, so a missing state means "not active".
//
// captures names dependency keys (redis only) whose value is snapshotted
// (DUMP, binary-safe, plus their TTL) before the first change and restored
// exactly by Undo, independent of the statement/undo/check statements: for a
// fault that damages a key's content directly rather than a server setting.
package storestatement

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type storeStatement struct{}

func init() { action.Register(storeStatement{}) }

func (storeStatement) Spec() action.Spec {
	return action.Spec{
		Name: "store-statement",
		// Active runs the check in the store's pod.
		ActiveReadsApp: true,
		Describe:       "runs a statement against a dependency with its own client inside its pod (a driver per protocol: postgres, redis, mysql, mongo, memcached, consul), with capture of prior state",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "the dependency's workload ref, e.g. sts/postgres"},
			{Name: "container", Type: action.String, Help: "container name (default: the first)"},
			{Name: "protocol", Type: action.String, Required: true, Help: "the dependency's protocol (the target's kind attribute); one of the registered drivers"},
			{Name: "database", Type: action.String, Help: "postgres, mysql: database; redis: database number"},
			{Name: "user", Type: action.String, Help: "postgres: user to log in as (default: the server's superuser)"},
			{Name: "statement", Type: action.Object, Required: true, Help: "what to run: a command line, a list of tokens (an argv, not re-parsed), or a list of either, run in order"},
			{Name: "undo", Type: action.Object, Required: true, Help: "puts back exactly what statement changed; safe to run twice; same shape as statement"},
			{Name: "check", Type: action.Object, Required: true, Help: "returns one integer, > 0 while the change is in place (or matches check_match); same shape as statement"},
			{Name: "check_match", Type: action.String, Help: "regular expression: the change is in place when the check's output matches it (instead of an integer > 0)"},
			{Name: "effect", Type: action.Object, Help: "returns one integer, > 0 while the fault's harm holds (or matches effect_match); Active reads it instead of check. Give it when the injection leaves an artifact (a renamed-aside copy, a moved-aside file) that a correct repair may keep; check then guards Inject and Undo; same shape as statement"},
			{Name: "effect_match", Type: action.String, Help: "regular expression: the harm holds when the effect's output matches it (instead of an integer > 0)"},
			{Name: "momentary", Type: action.Bool, Default: false, Help: "the statement is an event (a cache flush that makes another step's damage show), not a state: Active ignores the step while another step holds state; check is the marker that it ran. A statement that writes nothing ('true', the cleanup step: check 'echo 1', undo <the cleanup>) is momentary without it"},
			{Name: "capture", Type: action.Object, Help: "one statement whose output is kept before the first change; {{captured}} stands for it in statement, undo, check and effect"},
			{Name: "capture_pattern", Type: action.String, Help: "regular expression applied to the capture's output; {{captured}} is group 1, {{captured.N}} group N (default: the whole output)"},
			{Name: "captures", Type: action.List, Help: "redis: literal key names to snapshot (value and TTL) before the first change and restore exactly by undo, independent of statement/undo/check"},
			{Name: "client_password", Type: action.String, Help: "password to retry with when the server demands one (after the fault changed it)"},
		},
		Targets:     []string{targets.KindDependency, targets.KindData},
		Requires:    "a dependency whose protocol has a store-statement driver",
		Blast:       action.BlastNamespace,
		Persistence: action.PerArtifact,
	}
}

const sep = ";;"

// stmt is one statement to run: either plain text (split by the driver) or an
// already-split argv (passed through untouched).
type stmt struct {
	Text string
	Argv []string // non-nil when the statement was given as a list of tokens
}

// scalarString renders a JSON scalar (string, number, bool) as text; used for
// a statement list whose elements are not all strings (e.g. a parameter bound
// to a number).
func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case nil:
		return "", false
	case map[string]any, []any:
		return "", false
	default:
		return fmt.Sprint(x), true
	}
}

// parseStatements turns a statement/undo/check value into the statements to
// run, in order. See the package doc for the accepted shapes.
func parseStatements(v any) ([]stmt, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		var out []stmt
		for _, p := range strings.Split(x, sep) {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, stmt{Text: p})
			}
		}
		return out, nil
	case []any:
		if argv, ok := allScalars(x); ok {
			return []stmt{{Argv: argv}}, nil
		}
		var out []stmt
		for _, e := range x {
			switch y := e.(type) {
			case string:
				if y = strings.TrimSpace(y); y != "" {
					out = append(out, stmt{Text: y})
				}
			case []any:
				argv, ok := allScalars(y)
				if !ok {
					return nil, fmt.Errorf("statement: %v is not a list of tokens", y)
				}
				out = append(out, stmt{Argv: argv})
			default:
				return nil, fmt.Errorf("statement: %v is neither text nor a list of tokens", e)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("statement: %v is neither text nor a list", v)
	}
}

// allScalars reports whether every element of x is a scalar (not itself a list
// or map), rendering each as a token.
func allScalars(x []any) ([]string, bool) {
	out := make([]string, 0, len(x))
	for _, e := range x {
		s, ok := scalarString(e)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// parseOneStatement is like parseStatements but requires exactly one
// statement (for "capture"): ok is false when v names none.
func parseOneStatement(v any) (stmt, bool, error) {
	ss, err := parseStatements(v)
	if err != nil {
		return stmt{}, false, err
	}
	if len(ss) == 0 {
		return stmt{}, false, nil
	}
	if len(ss) > 1 {
		return stmt{}, false, fmt.Errorf("capture: exactly one statement is expected, got %d", len(ss))
	}
	return ss[0], true, nil
}

// Run runs the statement(s) in the dependency's first running pod and returns
// the trimmed, newline-joined output. raw is a statement value (see the
// package doc): a string, a list of tokens, or a list of either.
func Run(ctx context.Context, e env.Env, a action.Args, raw any) (string, error) {
	d, err := driverFor(a.Str("protocol"))
	if err != nil {
		return "", err
	}
	pods, err := k8sfault.WorkloadPods(ctx, e, a.Str("workload"), a.Str("container"))
	if err != nil {
		return "", err
	}
	if len(pods) == 0 {
		return "", k8sfault.NoTarget("no running pod of %s", a.Str("workload"))
	}
	statements, err := parseStatements(raw)
	if err != nil {
		return "", err
	}
	var outs []string
	for _, st := range statements {
		out, err := runOne(ctx, e, d, a, pods[0].Name, st, "")
		if (err != nil || d.Failed(out)) && d.AuthRequired(out+" "+errText(err)) {
			// The server already had a password before any fault: use the one its own pod is configured with.
			if pw := serverPassword(ctx, e, d, a, pods[0].Name); pw != "" {
				out, err = runOne(ctx, e, d, a, pods[0].Name, st, pw)
			}
		}
		if err != nil || d.Failed(out) {
			if pw := a.Str("client_password"); pw != "" && d.AuthRequired(out+" "+errText(err)) {
				out, err = runOne(ctx, e, d, a, pods[0].Name, st, pw)
			}
		}
		if err == nil && d.Failed(out) {
			err = fmt.Errorf("%s: %s", a.Str("protocol"), out)
		}
		if err != nil {
			return strings.Join(append(outs, out), "\n"), err
		}
		outs = append(outs, out)
	}
	return strings.TrimSpace(strings.Join(outs, "\n")), nil
}

// passwordEnv is implemented by a driver whose server pods conventionally carry
// their own password in an environment variable (redis: REDISCLI_AUTH,
// REDIS_PASSWORD).
type passwordEnv interface {
	PasswordEnv() []string
}

// serverPassword reads the first non-empty password variable of the server's
// own container; empty when the driver names none or none is set.
func serverPassword(ctx context.Context, e env.Env, d Driver, a action.Args, pod string) string {
	pe, ok := d.(passwordEnv)
	if !ok {
		return ""
	}
	args := []string{"exec", pod}
	if c := a.Str("container"); c != "" {
		args = append(args, "-c", c)
	}
	for _, name := range pe.PasswordEnv() {
		out, err := e.Kubectl(ctx, append(args, "--", "printenv", name)...)
		if v := strings.TrimSpace(string(out)); err == nil && v != "" {
			return v
		}
	}
	return ""
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func runOne(ctx context.Context, e env.Env, d Driver, a action.Args, pod string, st stmt, password string) (string, error) {
	args := []string{"exec", pod}
	if c := a.Str("container"); c != "" {
		args = append(args, "-c", c)
	}
	args = append(args, "--")
	var client []string
	if st.Argv != nil {
		client = d.CommandArgv(a, st.Argv, password)
	} else {
		client = d.Command(a, st.Text, password)
	}
	out, err := e.Kubectl(ctx, append(args, client...)...)
	return strings.TrimSpace(string(out)), err
}

// count reads the last integer of the check's output ("(integer) 3" for redis).
func count(out string) (int, error) {
	f := strings.Fields(out)
	if len(f) == 0 {
		return 0, fmt.Errorf("returned nothing")
	}
	n, err := strconv.Atoi(f[len(f)-1])
	if err != nil {
		return 0, fmt.Errorf("returned %q, want an integer", out)
	}
	return n, nil
}

// keySnapshot is what captureKeys captured for one key named in "captures"
// (redis only), before the first change.
type keySnapshot struct {
	Exists bool   `json:"exists"`
	TTLMS  int64  `json:"ttl_ms,omitempty"` // meaningful only when Exists
	Dump   string `json:"dump,omitempty"`   // base64 of the raw DUMP payload; meaningful only when Exists
}

// captured is what Inject captured before the first change: the single
// "capture" statement's output (Groups) and any keys named in "captures".
type captured struct {
	Groups []string               `json:"groups,omitempty"` // Groups[0] is {{captured}}
	Keys   map[string]keySnapshot `json:"keys,omitempty"`
}

func (c captured) fill(s string) string {
	for i, g := range c.Groups {
		if i == 0 {
			s = strings.ReplaceAll(s, "{{captured}}", g)
		}
		s = strings.ReplaceAll(s, "{{captured."+strconv.Itoa(i+1)+"}}", g)
	}
	return s
}

// fillValue applies fill to every string inside v (a statement value),
// recursively, keeping its shape.
func (c captured) fillValue(v any) any {
	switch x := v.(type) {
	case string:
		return c.fill(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = c.fillValue(e)
		}
		return out
	default:
		return v
	}
}

func capturing(a action.Args) bool { _, ok, _ := parseOneStatement(a["capture"]); return ok }

// load reads the state (empty when none).
func load(c action.Call) (captured, bool, error) {
	var st captured
	ok, err := k8sfault.LoadState(c.State, &st)
	return st, ok, err
}

// captureKeys snapshots every not-yet-captured key named in "captures"
// (redis only): PTTL to tell a missing key from one with no expiry, then DUMP
// (through redis-cli's text-safe --no-raw escaping) for its exact bytes.
// Writes the state after each key so a failure partway through keeps what was
// already captured.
func captureKeys(ctx context.Context, e env.Env, a action.Args, st *captured, statePath string) error {
	keys := a.Strings("captures")
	if len(keys) == 0 {
		return nil
	}
	if a.Str("protocol") != targets.ProtoRedis {
		return fmt.Errorf("captures: only supported for protocol redis, not %q", a.Str("protocol"))
	}
	pods, err := k8sfault.WorkloadPods(ctx, e, a.Str("workload"), a.Str("container"))
	if err != nil {
		return err
	}
	if len(pods) == 0 {
		return k8sfault.NoTarget("no running pod of %s", a.Str("workload"))
	}
	if st.Keys == nil {
		st.Keys = map[string]keySnapshot{}
	}
	for _, key := range keys {
		if _, done := st.Keys[key]; done {
			continue
		}
		snap, err := readKey(ctx, e, a, pods[0].Name, key)
		if err != nil {
			return err
		}
		st.Keys[key] = snap
		if err := k8sfault.WriteState(statePath, *st); err != nil {
			return err
		}
	}
	return nil
}

// readKey reads one key's state as captureKeys keeps it: PTTL to tell a
// missing key from one with no expiry, then DUMP for its exact bytes.
func readKey(ctx context.Context, e env.Env, a action.Args, pod, key string) (keySnapshot, error) {
	ttlOut, err := redisQueryNoRaw(ctx, e, a, pod, "PTTL", key)
	if err != nil {
		return keySnapshot{}, fmt.Errorf("captures: PTTL %s: %w", key, err)
	}
	ttl, err := count(ttlOut)
	if err != nil {
		return keySnapshot{}, fmt.Errorf("captures: PTTL %s: %w", key, err)
	}
	if ttl == -2 {
		return keySnapshot{}, nil
	}
	snap := keySnapshot{Exists: true, TTLMS: int64(ttl)}
	dumpOut, err := redisQueryNoRaw(ctx, e, a, pod, "DUMP", key)
	if err != nil {
		return keySnapshot{}, fmt.Errorf("captures: DUMP %s: %w", key, err)
	}
	raw, err := decodeReprString(dumpOut)
	if err != nil {
		return keySnapshot{}, fmt.Errorf("captures: DUMP %s: %w", key, err)
	}
	snap.Dump = base64.StdEncoding.EncodeToString(raw)
	return snap, nil
}

// sameKey: the live key holds what was captured (existence and bytes; the
// TTL counts down, so only its presence is compared).
func sameKey(live, snap keySnapshot) bool {
	if live.Exists != snap.Exists {
		return false
	}
	return !live.Exists || (live.Dump == snap.Dump && (live.TTLMS < 0) == (snap.TTLMS < 0))
}

// restoreKeys puts back every captured key exactly: DEL then RESTORE (with
// its original TTL) when it existed, DEL alone when it did not. A key that
// already holds what was captured is left alone (no write).
func restoreKeys(ctx context.Context, e env.Env, a action.Args, st captured) error {
	if len(st.Keys) == 0 {
		return nil
	}
	pods, err := k8sfault.WorkloadPods(ctx, e, a.Str("workload"), a.Str("container"))
	if err != nil {
		return err
	}
	if len(pods) == 0 {
		return k8sfault.NoTarget("no running pod of %s", a.Str("workload"))
	}
	for key, snap := range st.Keys {
		if live, err := readKey(ctx, e, a, pods[0].Name, key); err == nil && sameKey(live, snap) {
			continue
		}
		if _, err := Run(ctx, e, a, []any{"DEL", key}); err != nil {
			return fmt.Errorf("captures: restore %s: %w", key, err)
		}
		if !snap.Exists {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(snap.Dump)
		if err != nil {
			return fmt.Errorf("captures: restore %s: bad capture: %w", key, err)
		}
		ttl := snap.TTLMS
		if ttl < 0 {
			ttl = 0
		}
		if err := redisRestoreDump(ctx, e, a, pods[0].Name, key, raw, ttl); err != nil {
			return fmt.Errorf("captures: restore %s: %w", key, err)
		}
	}
	return nil
}

// MomentaryWith: a statement marked momentary (a cache flush) is an event, and
// so is a statement that writes nothing ('true'): that is the cleanup step
// (statement: 'true', check: 'echo 1', undo: <the cleanup>) whose constant
// check is no fault state, so Active and ResidueActive read the entry's other
// steps instead of a check that always holds.
//
// A step that keeps or reads state of its own (capture, captures, effect) is
// state even with a 'true' statement.
func (storeStatement) MomentaryWith(a action.Args) bool {
	if a.Bool("momentary") {
		return true
	}
	for _, k := range []string{"capture", "captures", "effect"} {
		if a[k] != nil {
			return false
		}
	}
	return noopStatement(a["statement"])
}

// noopStatement: the statement is the shell no-op `true`, alone (a string, or a
// one-token list; YAML [true] is a boolean token).
func noopStatement(v any) bool {
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s) == "true"
	case []any:
		if len(s) != 1 {
			return false
		}
		if b, ok := s[0].(bool); ok {
			return b
		}
		return noopStatement(s[0])
	}
	return false
}

func (s storeStatement) Inject(ctx context.Context, e env.Env, c action.Call) error {
	if on, err := s.inPlace(ctx, e, c); err != nil || on {
		return err
	}
	st, _, err := load(c)
	if err != nil {
		return err
	}
	if err := captureKeys(ctx, e, c.Args, &st, c.State); err != nil {
		return err
	}
	if capStmt, ok, err := parseOneStatement(c.Args["capture"]); err != nil {
		return fmt.Errorf("capture: %w", err)
	} else if ok && st.Groups == nil {
		var raw any = capStmt.Text
		if capStmt.Argv != nil {
			raw = toAny(capStmt.Argv)
		}
		out, err := Run(ctx, e, c.Args, raw)
		if err != nil {
			return fmt.Errorf("capture: %w", err)
		}
		st.Groups = []string{out}
		if p := c.Args.Str("capture_pattern"); p != "" {
			re, err := regexp.Compile(p)
			if err != nil {
				return fmt.Errorf("capture_pattern: %w", err)
			}
			m := re.FindStringSubmatch(out)
			if m == nil || len(m) < 2 {
				return fmt.Errorf("capture_pattern %q does not match (with a group) %q", p, out)
			}
			st.Groups = m[1:]
		}
		if err := k8sfault.WriteState(c.State, st); err != nil {
			return err
		}
	}
	_, err = Run(ctx, e, c.Args, st.fillValue(c.Args["statement"]))
	return err
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// Active reports whether the fault's harm holds: the effect when the entry
// names one, else the check.
func (s storeStatement) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	if c.Args["effect"] != nil {
		return s.read(ctx, e, c, "effect", "effect_match")
	}
	return s.inPlace(ctx, e, c)
}

// inPlace reports whether Inject's change (or what it left) is in place: the
// check. It guards Inject and Undo.
func (s storeStatement) inPlace(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	return s.read(ctx, e, c, "check", "check_match")
}

// read runs the statement in field and reads it as an integer > 0, or as a
// match of the regular expression in matchField when one is given.
func (storeStatement) read(ctx context.Context, e env.Env, c action.Call, field, matchField string) (bool, error) {
	st, _, err := load(c)
	if err != nil {
		return false, err
	}
	if capturing(c.Args) && st.Groups == nil {
		return false, nil
	}
	out, err := Run(ctx, e, c.Args, st.fillValue(c.Args[field]))
	if err != nil {
		return false, k8sfault.IgnoreGone(err)
	}
	if p := c.Args.Str(matchField); p != "" {
		re, err := regexp.Compile(p)
		if err != nil {
			return false, fmt.Errorf("%s: %w", matchField, err)
		}
		return re.MatchString(out), nil
	}
	n, err := count(out)
	if err != nil {
		return false, fmt.Errorf("%s: %w", field, err)
	}
	return n > 0, nil
}

// Undo restores any captured keys, then runs the restoring statement when the
// check says the change is in place.
func (s storeStatement) Undo(ctx context.Context, e env.Env, c action.Call) error {
	st, _, err := load(c)
	if err != nil {
		return err
	}
	if err := k8sfault.IgnoreGone(restoreKeys(ctx, e, c.Args, st)); err != nil {
		return err
	}
	on, err := s.inPlace(ctx, e, c)
	if err != nil {
		return err
	}
	if on {
		if _, err := Run(ctx, e, c.Args, st.fillValue(c.Args["undo"])); err != nil {
			return k8sfault.IgnoreGone(err)
		}
	}
	return k8sfault.DropState(c.State)
}

// PreFault reads whether the store already holds what the step captured
// before its first change (action.PreFaultReader): the change's check is not
// in place, every key named in captures holds its captured bytes, and the
// capture statement, run again, reads what it read then. A step without a
// capture can only say that its change is gone. A store has no write time.
func (s storeStatement) PreFault(ctx context.Context, e env.Env, c action.Call) (action.PreFault, bool, error) {
	st, have, err := load(c)
	if err != nil || !have {
		return action.PreFault{}, false, err
	}
	target := c.Args.Str("workload") + " (" + c.Args.Str("protocol") + ")"
	if on, err := s.inPlace(ctx, e, c); err != nil || on {
		return action.PreFault{Target: target}, err == nil, err
	}
	if len(st.Keys) > 0 {
		pods, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), c.Args.Str("container"))
		if err != nil || len(pods) == 0 {
			return action.PreFault{}, false, k8sfault.IgnoreNotFound(err)
		}
		for key, snap := range st.Keys {
			live, err := readKey(ctx, e, c.Args, pods[0].Name, key)
			if err != nil {
				return action.PreFault{}, false, err
			}
			if !sameKey(live, snap) {
				return action.PreFault{Target: target}, true, nil
			}
		}
	}
	if capStmt, ok, err := parseOneStatement(c.Args["capture"]); err != nil {
		return action.PreFault{}, false, err
	} else if ok && st.Groups != nil {
		var raw any = capStmt.Text
		if capStmt.Argv != nil {
			raw = toAny(capStmt.Argv)
		}
		out, err := Run(ctx, e, c.Args, raw)
		if err != nil {
			return action.PreFault{}, false, k8sfault.IgnoreGone(err)
		}
		groups := []string{out}
		if p := c.Args.Str("capture_pattern"); p != "" {
			re, err := regexp.Compile(p)
			if err != nil {
				return action.PreFault{}, false, err
			}
			m := re.FindStringSubmatch(out)
			if len(m) < 2 {
				return action.PreFault{Target: target}, true, nil
			}
			groups = m[1:]
		}
		if !slices.Equal(groups, st.Groups) {
			return action.PreFault{Target: target}, true, nil
		}
	}
	return action.PreFault{At: true, Target: target}, true, nil
}

// statementFields are the arguments that hold statements (see the package doc).
var statementFields = []string{"statement", "undo", "check", "effect", "capture"}

// CheckCall refuses what the statement parser would split into broken
// statements: a plain string for the shell protocol that holds ";;" (a case
// branch ends with it, but ";;" separates statements, so each half would run
// as its own script and fail with a syntax error).
func (s storeStatement) CheckCall(a action.Args) error {
	errs, _ := s.LintCall(a)
	if len(errs) > 0 {
		return errors.New(errs[0])
	}
	return nil
}

// LintCall reports the two statement pitfalls: ";;" inside a shell script (an
// error), and a flat list of strings whose first token holds a space (a
// warning: a flat list is ONE statement given as tokens, so what was meant as
// separate statements reaches the client as one command).
func (storeStatement) LintCall(a action.Args) (errs, warns []string) {
	shell := a.Str("protocol") == ProtoShell
	for _, f := range statementFields {
		switch v := a[f].(type) {
		case string:
			if shell && strings.Contains(v, sep) {
				errs = append(errs, fmt.Sprintf("%s: %q splits at %q into separate shell scripts (a case branch ends with it): write the script with if/else, or give the statements as a list of lists", f, v, sep))
			}
		case []any:
			if toks, ok := allScalars(v); ok && len(toks) > 1 && strings.ContainsAny(toks[0], " \t") {
				warns = append(warns, fmt.Sprintf("%s: a flat list is one statement given as tokens, and its first token %q holds a space; for separate statements use one string joined with %q or a list of lists", f, toks[0], " "+sep+" "))
			}
		}
	}
	return errs, warns
}
