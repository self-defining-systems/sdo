package onboard

import (
	"regexp"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// asideRE finds a statement that moves data aside under another name: a
// renamed collection, key, field, table or column, or a moved file.
var asideRE = regexp.MustCompile(`(?i)\$rename\b|\brename|\bmv\s|\bALTER\s+TABLE\s+\S+\s+CHANGE\b`)

// literalRE finds quoted literals in a statement (paired left to right; the
// short ones are skipped after pairing).
var literalRE = regexp.MustCompile(`'([^']*)'|"([^"]*)"`)

// destRE finds the new name of a moved file or a changed SQL column.
var destRE = regexp.MustCompile(`(?i)\bmv\s+(?:-\S+\s+)*\S+\s+([^\s;&|'"]+)|\bCHANGE\s+\S+\s+([^\s;'"]+)`)

// commandRE is a literal that names a command, not data (RENAME, TYPE).
var commandRE = regexp.MustCompile(`^[A-Z_]+$`)

// flushRE finds a statement that empties a cache.
var flushRE = regexp.MustCompile(`(?i)\bflush_all\b|\bFLUSHALL\b|\bFLUSHDB\b`)

// lintEffectChecks rejects a store-statement step whose check reads an
// artifact of the injection instead of the harm. A cache flush next to the
// damage must be momentary. A step that moves data aside and
// whose check reads a name the statement uses, unless the step says what the
// harm is (effect). The aside copy is an artifact: an operator who copies the
// data back and keeps the copy as a backup has repaired the fault, but a check
// that reads the copy still says it is in effect. The check may keep reading
// it (it guards Inject and Undo, so Undo removes it); Active reads effect.
func lintEffectChecks(fs *findings, en *template.Entry) {
	steps := stepsOf(en)
	for i, st := range steps {
		if st.Action != "store-statement" || st.Args["effect"] != nil || st.Args["momentary"] == true {
			continue
		}
		statement := strings.Join(strs(st.Args["statement"]), " ")
		// A cache flush next to the damage it makes show is an event: its
		// check can only be a marker that it ran, and an operator's own flush
		// removes the marker without repairing anything.
		if len(steps) > 1 && flushRE.MatchString(statement) && strings.TrimSpace(str(st.Args["check"])) != "echo 1" {
			fs.add(Error, en.Name, "step %d: the statement empties a cache and its check reads a marker of that, not the harm: an operator's own flush removes the marker and reads as a repair while the damage stays. Mark the step momentary: true (Active then reads the other steps)", i+1)
			continue
		}
		if !asideRE.MatchString(statement) {
			continue
		}
		check := strings.Join(strs(st.Args["check"]), " ")
		var lits []string
		for _, m := range literalRE.FindAllStringSubmatch(statement, -1) {
			lits = append(lits, m[1]+m[2])
		}
		sort.Slice(lits, func(a, b int) bool { return len(lits[a]) > len(lits[b]) }) // name the most specific
		var dests []string
		for _, m := range destRE.FindAllStringSubmatch(statement, -1) {
			dests = append(dests, m[1]+m[2])
		}
		for _, lit := range append(dests, lits...) {
			if len(lit) < 3 || commandRE.MatchString(lit) || !strings.Contains(check, lit) {
				continue
			}
			fs.add(Error, en.Name, "step %d: the statement moves data aside and the check reads %q, a name the statement uses: an operator who copies the data back and keeps the aside copy as a backup has repaired the fault, yet the check still reads in effect. Give `effect`: a statement that reads the harm itself (what the live name lacks); the check then only guards Inject and Undo", i+1, lit)
			break
		}
	}
}
