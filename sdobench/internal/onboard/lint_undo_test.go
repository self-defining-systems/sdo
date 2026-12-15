package onboard

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

const undoRule = "undo is skipped"

// undoEntry is a synthetic entry around the given steps (a store damaged
// behind a cache); only the findings of the reverse-undo rule are looked at.
func undoEntry(t *testing.T, steps string) *template.Entry {
	t.Helper()
	en, err := template.Parse([]byte(`
name: synthetic-undo
description: A record is damaged behind a cache
why: A partial migration damages a record that a cache hides.
fault_type: wrong
location: data
trigger: immediate
persistence: per-artifact
family: environment
content: hand-written
match: {kind: dependency, attrs: {kind: memcached, workload: deploy/cache}}
steps:
` + steps + `
symptom: s
root_cause: {summary: "a record is damaged", component: deploy/db, mechanism: data-corrupt}
`))
	if err != nil {
		t.Fatal(err)
	}
	return en
}

func step(workload, protocol, statement, undo, check string) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	return "  - action: store-statement\n    args:\n      workload: " + q(workload) + "\n      protocol: " + protocol +
		"\n      statement: " + q(statement) + "\n      undo: " + q(undo) + "\n      check: " + q(check) + "\n"
}

const (
	flushA = `mc flush_all >/dev/null; sleep 1; mc "set a 0 0 1" 1 >/dev/null`
	flushC = `mc flush_all >/dev/null; sleep 1; mc "set a 0 0 1" 1 >/dev/null; mc "set c 0 0 1" 1 >/dev/null`
	flush  = `mc flush_all >/dev/null`
	readA  = `mc "get a" | grep -c "^VALUE" || true`
	readC  = `mc "get c" | grep -c "^VALUE" || true`
)

var damage = step("deploy/db", "mongo", "db.t.updateMany({}, {$set: {bad: 1}})", "db.t.updateMany({}, {$unset: {bad: 1}})", "print(db.t.countDocuments({bad: 1}))")

func TestLintRejectsALaterStepThatErasesAnEarlierUndoCheck(t *testing.T) {
	for name, steps := range map[string]string{
		// the flush before and after a data change, each active by its own marker
		"memcached flush": step("deploy/cache", "memcached", flushA, flush, readA) + damage + step("deploy/cache", "memcached", flushC, flush, readC),
		// only the later step's undo erases the key
		"only in the undo": step("deploy/cache", "memcached", flushA, flush, readA) + step("deploy/cache", "memcached", `mc "set c 0 0 1" 1`, flush, readC),
		// the statement erases the key and does not set it again
		"only in the statement": step("deploy/cache", "memcached", flushA, flush, readA) + step("deploy/cache", "memcached", `mc "delete a"`, "true", readC),
		// one workload written two ways, and through the target binding
		"workload aliases": step("{{target.workload}}", "memcached", flushA, flush, readA) + step("deployment/cache", "memcached", flushC, flush, readC),
		// a key list the check builds in the shell may be any key
		"dynamic keys": step("deploy/cache", "memcached", flushA, flush, `mc "get $(seq 1 80)" | grep -c "^VALUE" || true`) + step("deploy/cache", "memcached", `mc "delete 7"`, "true", readC),
		"redis":        step("deploy/redis", "redis", "SET marker 1", "FLUSHALL", "EXISTS marker") + step("deploy/redis", "redis", "SET other 1", "DEL marker other", "EXISTS other"),
		"cache restart": step("deploy/cache", "memcached", flushA, flush, readA) + damage +
			"  - action: restart-pods\n    args: {workload: deploy/cache}\n",
	} {
		fs := LintEntry(undoEntry(t, steps), nil)
		if !hasFinding(fs, Error, undoRule) || !hasFinding(fs, Error, "step 1") {
			t.Errorf("%s: not rejected: %v", name, fs)
		}
	}
}

func TestLintAcceptsStepsThatUndoInReverse(t *testing.T) {
	for name, steps := range map[string]string{
		// the cleanup's check reads nothing a later step can change, so its undo always runs
		"unconditional cleanup": step("deploy/cache", "memcached", "true", flush, "echo 1") + damage + step("deploy/cache", "memcached", flushC, flush, readC),
		"one flush":             damage + step("deploy/cache", "memcached", flushC, flush, readC),
		"other keys":            step("deploy/cache", "memcached", `mc "set a 0 0 1" 1`, `mc "delete a"`, readA) + step("deploy/cache", "memcached", `mc "set c 0 0 1" 1`, `mc "delete c"`, readC),
		"other store":           step("deploy/cache", "memcached", flushA, flush, readA) + step("deploy/other-cache", "memcached", flushC, flush, readC),
		"redis other keys":      step("deploy/redis", "redis", "SET a 1", "DEL a", "EXISTS a") + step("deploy/redis", "redis", "SET c 1", "DEL c", "EXISTS c"),
	} {
		if fs := LintEntry(undoEntry(t, steps), nil); hasFinding(fs, Error, undoRule) {
			t.Errorf("%s: rejected: %v", name, fs)
		}
	}
}
