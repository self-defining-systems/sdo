package onboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/actions/storestatement"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// lintUndoChecks rejects an entry whose later step can erase what an earlier
// store-statement step's check reads. Undo runs the steps last first and a
// store-statement undo runs only while its check holds, so the earlier step is
// then skipped and what it repairs stays broken: a cache flush that was to run
// after the data is restored, with a marker key a later flush erased.
//
// Covered: key-value stores (memcached, redis), a later statement or undo that
// flushes or deletes a key the check reads, and a restart of a memcached,
// which drops every key.
func lintUndoChecks(fs *findings, en *template.Entry) {
	steps := stepsOf(en)
	for i, st := range steps {
		if st.Action != "store-statement" || st.Args["check"] == nil {
			continue
		}
		store, protocol := stepStore(en, st), bound(en, str(st.Args["protocol"]))
		if protocol != targets.ProtoMemcached && protocol != targets.ProtoRedis {
			continue
		}
		for j, other := range steps {
			if j == i {
				continue
			}
			// What of step j happens between step i's inject and its undo: its
			// statement when it runs after step i, its undo when it is undone first.
			ranAfter, undoneBefore := startsAfter(steps, j, i), j > i
			var how []string
			if other.Action == "store-statement" {
				if stepStore(en, other) != store {
					continue
				}
				for _, part := range []struct {
					name string
					runs bool
				}{{"statement", ranAfter}, {"undo", undoneBefore}} {
					if !part.runs {
						continue
					}
					if cmd, ok := storestatement.Erases(protocol, st.Args["check"], other.Args[part.name]); ok {
						how = append(how, fmt.Sprintf("%s (%q)", part.name, cmd))
					}
				}
			} else if protocol == targets.ProtoMemcached && (ranAfter || undoneBefore) && restarts(en, other, store) {
				how = append(how, other.Action+" (restarts the cache, which drops every key)")
			}
			if len(how) > 0 {
				fs.add(Error, en.Name, "step %d: step %d's %s can erase what its check reads on %s, so on undo (last step first) the check reads false and step %d's undo is skipped: what it repairs stays broken. For a cleanup that must run whenever the fault is undone, write statement: 'true', check: 'echo 1', undo: <the cleanup> (a cleanup step: momentary, not fault state)",
					i+1, j+1, strings.Join(how, " and "), store, i+1)
			}
		}
	}
}

func str(v any) string { s, _ := v.(string); return s }

// bound resolves the bindings that name the store from the entry's match, so
// that "{{target.workload}}" and the workload written out are one store.
func bound(en *template.Entry, s string) string {
	workload := str(en.Match.Attrs["workload"])
	id := str(en.Match.ID)
	if parts := strings.Split(id, ":"); workload == "" && len(parts) > 2 && parts[0] == targets.KindDependency {
		workload = parts[1]
	}
	for binding, v := range map[string]string{"{{target.workload}}": workload, "{{target.kind}}": str(en.Match.Attrs["kind"])} {
		if v != "" {
			s = strings.ReplaceAll(s, binding, v)
		}
	}
	return s
}

// stepStore is the workload a step acts on, in one spelling.
func stepStore(en *template.Entry, st template.Step) string {
	ref := bound(en, str(st.Args["workload"]))
	if w := action.WorkloadOf(ref); w != "" {
		return w
	}
	return ref
}

// restarts reports whether a step replaces or restarts the store's pods.
func restarts(en *template.Entry, st template.Step, store string) bool {
	a, ok := action.Get(st.Action)
	if !ok {
		return false
	}
	for _, m := range action.FootprintOf(a, action.Args(st.Args)) {
		on := bound(en, m.On)
		if w := action.WorkloadOf(on); w != "" {
			on = w
		}
		if (m.Kind == action.Restarts || m.Kind == action.Rollout) && on == store {
			return true
		}
	}
	return false
}

// startsAfter: step j starts after step i (a later `after`, or the same one
// and a later place). An `after` that binds a parameter counts as a delay.
func startsAfter(steps []template.Step, j, i int) bool {
	delay := func(s string) time.Duration {
		if s == "" {
			return 0
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			return time.Nanosecond
		}
		return d
	}
	a, b := delay(steps[j].After), delay(steps[i].After)
	return a > b || (a == b && j > i)
}
