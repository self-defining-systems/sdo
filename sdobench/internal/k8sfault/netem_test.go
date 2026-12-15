package k8sfault

import (
	"context"
	"errors"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// A container that exited between reading its PID and nsenter is "not
// running" (retried quietly), not a failed re-apply.
func TestNodeNetnsExitedContainerIsNoTarget(t *testing.T) {
	e := env.Env{}.WithRunner(func(context.Context, []byte, string, ...string) ([]byte, error) {
		return []byte("nsenter: cannot open /proc/585227/ns/net: No such file or directory"), errors.New("exit status 1")
	})
	_, err := NodeNetns(context.Background(), e, "n1", 585227, NetemShowArgs(585227)...)
	if !errors.Is(err, ErrNoTarget) {
		t.Fatalf("want ErrNoTarget, got %v", err)
	}
}

// tc prints netem times in its own units; Active must read them as values.
func TestNetemShownReadsTcUnits(t *testing.T) {
	for _, c := range []struct {
		shown, wrote string
	}{
		{"qdisc netem 800b: root refcnt 2 limit 1000 delay 5s", "delay 5000ms"},
		{"qdisc netem 800b: root refcnt 2 limit 1000 delay 1s", "delay 1000ms"},
		{"qdisc netem 800b: root refcnt 2 limit 1000 delay 300ms  20ms", "delay 300ms 20ms"},
		{"qdisc netem 800b: root refcnt 2 limit 1000 delay 1.5s  1s loss 20%", "delay 1500ms 1000ms loss 20%"},
		{"qdisc netem 800b: root refcnt 2 limit 1000 loss 0.5%", "loss 0.5%"},
		{"qdisc prio 1: root refcnt 2\nqdisc netem 30: parent 1:3 limit 1000 delay 5s", "delay 5000ms"},
	} {
		got, ok := NetemShown(c.shown, "netem")
		if !ok || !got.Same(NetemOf(c.wrote)) {
			t.Errorf("%q: got %+v ok=%v, want %+v", c.shown, got, ok, NetemOf(c.wrote))
		}
	}
	if got, _ := NetemShown("qdisc netem 800b: root refcnt 2 limit 1000 delay 300ms", "netem"); got.Same(NetemOf("delay 5000ms")) {
		t.Fatal("300ms must not match 5000ms")
	}
	if _, ok := NetemShown("qdisc noqueue 0: root refcnt 2", "netem"); ok {
		t.Fatal("no netem qdisc must not be found")
	}
	if got := TcShowNetem("delay 5000ms 20ms loss 5%"); got != "delay 5s  20ms loss 5%" {
		t.Fatalf("TcShowNetem = %q", got)
	}
}
