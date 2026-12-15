package onboard

import (
	"strings"
	"testing"
)

const effectRule, flushRule = "moves data aside", "empties a cache"

func ruleHits(t *testing.T, steps, rule string) int {
	t.Helper()
	n := 0
	for _, f := range LintEntry(undoEntry(t, steps), nil) {
		if strings.Contains(f.Msg, rule) {
			n++
		}
	}
	return n
}

func TestLintRejectsACheckThatReadsTheAsideCopy(t *testing.T) {
	for name, steps := range map[string]string{
		"renamed collection": step("deploy/db", "mongo", `db.getCollection("t").renameCollection("t_old")`,
			`db.getCollection("t_old").drop()`, `print(db.getCollectionNames().indexOf("t_old") >= 0 ? 1 : 0)`),
		"renamed field": step("deploy/db", "mongo", `db.t.updateMany({}, {$rename: {a: "a_legacy"}})`,
			`db.t.updateMany({}, {$rename: {a_legacy: "a"}})`, `print(db.t.countDocuments({a_legacy: {$exists: true}}))`),
		"moved file": step("deploy/db", "shell", `mv /data/f /data/f.prev`, `mv /data/f.prev /data/f`, `[ -f /data/f.prev ] && echo 1 || echo 0`),
	} {
		if n := ruleHits(t, steps, effectRule); n != 1 {
			t.Errorf("%s: %d findings, want 1", name, n)
		}
		withEffect := strings.Replace(steps, "      check:", "      effect: 'print(1)'\n      check:", 1)
		if n := ruleHits(t, withEffect, effectRule); n != 0 {
			t.Errorf("%s with effect: %d findings, want 0", name, n)
		}
	}
	// the check reads the harm (the live key's type), not the stashed copy
	typeCheck := step("deploy/db", "redis", `RENAME 1 bak:1`, `RENAME bak:1 1`, `TYPE 1`)
	if n := ruleHits(t, typeCheck, effectRule); n != 0 {
		t.Errorf("a check that reads the live name: %d findings, want 0", n)
	}
}

func TestLintRejectsAFlushMarkerStep(t *testing.T) {
	steps := damage + step("deploy/cache", "memcached", flushA, flush, readA)
	if n := ruleHits(t, steps, flushRule); n != 1 {
		t.Errorf("%d findings, want 1", n)
	}
	momentary := strings.Replace(steps, "      check: '"+readA, "      momentary: true\n      check: '"+readA, 1)
	if n := ruleHits(t, momentary, flushRule); n != 0 {
		t.Errorf("momentary flush: %d findings, want 0", n)
	}
	// a flush on undo only (statement 'true', check 'echo 1') is not an event of the inject
	undoOnly := damage + step("deploy/cache", "memcached", "true", flush, "echo 1")
	if n := ruleHits(t, undoOnly, flushRule); n != 0 {
		t.Errorf("undo-only flush: %d findings, want 0", n)
	}
}
