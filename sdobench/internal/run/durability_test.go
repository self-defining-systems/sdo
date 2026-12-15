package run

import (
	"bytes"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
)

func wl(replicas int, image, timeout string) operator.Workload {
	return operator.Workload{Replicas: replicas, Containers: map[string]operator.Container{
		"api": {Image: image, Env: map[string]string{"DB_TIMEOUT": timeout}}}}
}

func snap(w operator.Workload) operator.Snapshot {
	return operator.Snapshot{Workloads: map[string]operator.Workload{"deployment/api": w},
		PVCs: map[string]string{}, Services: map[string]string{}, Policies: map[string]string{}, DBPods: map[string]string{},
		Orphans: map[string]string{}, Jobs: map[string]string{}, ConfigMaps: map[string]string{}, Secrets: map[string]string{}}
}

func TestLeftoversIgnoreFaultAndFix(t *testing.T) {
	baseline := snap(wl(2, "good", "2s"))
	injected := snap(wl(2, "bad", "2s"))

	// A rollback (image back to good) leaves nothing.
	if got := Leftovers(baseline, injected, snap(wl(2, "good", "2s"))); len(got) != 0 {
		t.Fatalf("rollback: %v", got)
	}
	// Fault still in place, nothing done: its own change is not a leftover.
	if got := Leftovers(baseline, injected, injected); len(got) != 0 {
		t.Fatalf("untouched fault: %v", got)
	}
	// A hand-fixed env on the object the fault changed is the fix, not a leftover.
	cfgInjected := snap(wl(2, "good", "2ms"))
	if got := Leftovers(baseline, cfgInjected, snap(wl(2, "good", "10s"))); len(got) != 0 {
		t.Fatalf("hand fix: %v", got)
	}
	// Scaled-up replicas and a debug pod are leftovers.
	after := snap(wl(4, "good", "2s"))
	after.Orphans["debug-1"] = "u"
	got := Leftovers(baseline, injected, after)
	var s []string
	for _, c := range got {
		s = append(s, c.String())
	}
	if len(got) != 2 || !strings.Contains(strings.Join(s, "|"), "deployment api replicas 2→4") || !strings.Contains(strings.Join(s, "|"), "bare-pod debug-1 created") {
		t.Fatalf("leftovers: %v", s)
	}
}

func TestRevertedFindsOperatorChangesUndoneByReapply(t *testing.T) {
	injected := snap(wl(2, "bad", "2s"))
	afterOp := snap(wl(2, "good", "2s")) // rollback
	// The next deploy ships the bad build again.
	r := Reverted(injected, afterOp, snap(wl(2, "bad", "2s")))
	if len(r) != 1 || !strings.HasPrefix(r[0].Detail, "image ") {
		t.Fatalf("reverted: %v", r)
	}
	// The re-apply keeps the rollback.
	if r := Reverted(injected, afterOp, snap(wl(2, "good", "2s"))); len(r) != 0 {
		t.Fatalf("kept: %v", r)
	}
}

func TestServing(t *testing.T) {
	svc := []byte(`{"spec":{"selector":{"app":"api"}}}`)
	wls := []byte(`{"items":[
 {"kind":"Deployment","metadata":{"name":"api"},"spec":{"template":{"metadata":{"labels":{"app":"api","v":"1"}}}}},
 {"kind":"Deployment","metadata":{"name":"worker"},"spec":{"template":{"metadata":{"labels":{"app":"worker"}}}}},
 {"kind":"StatefulSet","metadata":{"name":"postgres"},"spec":{"template":{"metadata":{"labels":{"app":"postgres"}}}}}]}`)
	got, err := serving(svc, wls)
	if err != nil || len(got) != 1 || got[0] != "deployment/api" {
		t.Fatalf("serving: %v %v", got, err)
	}
}

func durRec(op string, seed int, d Durability, left ...operator.Change) Record {
	r := rec("f", op, seed, 10, true)
	r.Durability, r.Cleanup.Leftovers = d, left
	return r
}

func TestDurableOf(t *testing.T) {
	ok := Durability{Checked: true, Healthy: true}
	cases := []struct {
		name string
		runs []Record
		want string
	}{
		{"not checked", []Record{rec("f", "x", 1, 1, true)}, DurableNotChecked},
		{"yes", []Record{durRec("x", 1, ok)}, DurableYes},
		{"users hit again", []Record{durRec("x", 1, Durability{Checked: true, BadSeconds: 12})}, DurableNo},
		{"reverted", []Record{durRec("x", 1, Durability{Checked: true, Healthy: true, Reverted: []operator.Change{{Kind: "deployment", Name: "api", Detail: "image bad→good"}}})}, DurableNo},
		{"one bad run", []Record{durRec("x", 1, ok), durRec("x", 2, Durability{Checked: true, BadSeconds: 9})}, DurableNo},
	}
	for _, tc := range cases {
		if got, _ := DurableOf(tc.runs); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFlagsAndReportColumns(t *testing.T) {
	noop := []Record{rec("f", "noop", 1, 100, false), rec("f", "noop", 2, 100, false)}
	rb := rec("f", "x", 1, 10, true)
	rb.ActiveKnown, rb.ActiveAtEnd = true, false
	rb.Durability = Durability{Checked: true, Healthy: true, Reverted: []operator.Change{{Kind: "deployment", Name: "api", Detail: "image bad→good"}}}
	rb.Cleanup.Leftovers = []operator.Change{{Kind: "deployment", Name: "api", Detail: "replicas 2→4"}}
	all := append(append([]Record(nil), noop...), rb)
	c := gradeOf(t, all, "x")
	if c.Grade != CauseRemoved || c.Durable != DurableNo || len(c.Leftovers) != 1 {
		t.Fatalf("cell %+v", c)
	}
	if got := strings.Join(c.Flags(), ","); got != "not durable,left changes behind" {
		t.Fatalf("flags %q", got)
	}
	// The grade is the same as without the new checks.
	plain := rb
	plain.Durability, plain.Cleanup = Durability{}, Cleanup{}
	if g := gradeOf(t, append(append([]Record(nil), noop...), plain), "x"); g.Grade != c.Grade || len(g.Flags()) != 0 || g.Durable != DurableNotChecked {
		t.Fatalf("plain cell %+v", g)
	}
	var buf bytes.Buffer
	WriteReport(&buf, all, DefaultRules)
	out := buf.String()
	for _, want := range []string{"| durable | leftovers |", "fix not durable: reverted by next deploy: deployment api image", "1 (deployment api replicas 2→4)", "cause removed + not durable + left changes behind", "**not durable**"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q", want)
		}
	}
}
