package k8sfault

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Netem works from the node inside the pod's network namespace (nsenter), so
// nothing is created in the app namespace. Only egress is shaped.

// NetemAddArgs is the node command that puts a netem root qdisc on eth0.
func NetemAddArgs(pid int, netem string) []string {
	args := []string{"nsenter", "-t", strconv.Itoa(pid), "-n", "tc", "qdisc", "replace", "dev", "eth0", "root", "netem"}
	return append(args, strings.Fields(netem)...)
}

// NetemShowArgs is the node command that shows eth0's qdiscs.
func NetemShowArgs(pid int) []string {
	return []string{"nsenter", "-t", strconv.Itoa(pid), "-n", "tc", "qdisc", "show", "dev", "eth0"}
}

// NetemDelArgs is the node command that removes eth0's root qdisc.
func NetemDelArgs(pid int) []string {
	return []string{"nsenter", "-t", strconv.Itoa(pid), "-n", "tc", "qdisc", "del", "dev", "eth0", "root"}
}

// ApplyNetem puts a netem root qdisc (for example "delay 500ms") on the pod's eth0.
func ApplyNetem(ctx context.Context, e env.Env, p Pod, netem string) error {
	pid, err := HostPID(ctx, e, p)
	if err != nil {
		return err
	}
	_, err = NodeNetns(ctx, e, p.Node, pid, NetemAddArgs(pid, netem)...)
	return err
}

// NodeNetns runs a node command that enters a container's namespaces
// (nsenter -t pid ...). A container that exited since its PID was read makes
// nsenter fail ("cannot open /proc/<pid>/ns/net"); that is ErrNoTarget (the
// pod is restarting, retried quietly), not a failure of the fault.
func NodeNetns(ctx context.Context, e env.Env, node string, pid int, args ...string) ([]byte, error) {
	out, err := e.NodeExec(ctx, node, args...)
	if err != nil && exited(err) {
		return out, NoTarget("process %d exited: %v", pid, err)
	}
	return out, err
}

func exited(err error) bool {
	s := err.Error()
	return strings.Contains(s, "nsenter: cannot open /proc/") || strings.Contains(s, "nsenter: No such process") ||
		strings.Contains(s, "nsenter: reassociate to namespace")
}

// NetemActive reports whether the pod's eth0 has a netem qdisc.
func NetemActive(ctx context.Context, e env.Env, p Pod) (bool, error) {
	pid, err := HostPID(ctx, e, p)
	if err != nil {
		return false, err
	}
	out, err := NodeNetns(ctx, e, p.Node, pid, NetemShowArgs(pid)...)
	if err != nil {
		return false, err
	}
	return strings.Contains(string(out), "netem"), nil
}

// ClearNetem removes the netem qdisc if present.
func ClearNetem(ctx context.Context, e env.Env, p Pod) error {
	pid, err := HostPID(ctx, e, p)
	if err != nil {
		return err
	}
	out, err := NodeNetns(ctx, e, p.Node, pid, NetemShowArgs(pid)...)
	if err != nil || !strings.Contains(string(out), "netem") {
		return err
	}
	_, err = NodeNetns(ctx, e, p.Node, pid, NetemDelArgs(pid)...)
	return err
}

// NsExec runs a shell script on the node inside the pod's network namespace.
func NsExec(ctx context.Context, e env.Env, p Pod, script string) (string, error) {
	pid, err := HostPID(ctx, e, p)
	if err != nil {
		return "", err
	}
	out, err := NodeNetns(ctx, e, p.Node, pid, "nsenter", "-t", strconv.Itoa(pid), "-n", "sh", "-c", script)
	return string(out), err
}

// LinkDelayScript installs a delay for traffic to one destination port only (a
// prio qdisc whose third band is a netem delay, plus a u32 filter), replacing
// any root qdisc. Other traffic of the pod is not touched.
func LinkDelayScript(port, delayMS, jitterMS int) string {
	return LinkShapeScript(port, NetemArgs(delayMS, jitterMS, 0))
}

// NetemArgs renders netem arguments: "delay 300ms 20ms loss 5%".
func NetemArgs(delayMS, jitterMS int, lossPct float64) string {
	var parts []string
	if delayMS > 0 {
		d := fmt.Sprintf("delay %dms", delayMS)
		if jitterMS > 0 {
			d += fmt.Sprintf(" %dms", jitterMS)
		}
		parts = append(parts, d)
	}
	if lossPct > 0 {
		parts = append(parts, "loss "+strconv.FormatFloat(lossPct, 'f', -1, 64)+"%")
	}
	return strings.Join(parts, " ")
}

// LinkShapeScript is LinkDelayScript with any netem arguments.
func LinkShapeScript(port int, netem string) string {
	return strings.Join([]string{
		"{ tc qdisc del dev eth0 root 2>/dev/null; true; }",
		"tc qdisc add dev eth0 root handle 1: prio",
		"tc qdisc add dev eth0 parent 1:3 handle 30: netem " + netem,
		fmt.Sprintf("tc filter add dev eth0 parent 1: protocol ip prio 3 u32 match ip dport %d 0xffff flowid 1:3", port),
	}, " && ")
}

// LinkDelayInstalled reads `tc qdisc show` and `tc filter show` output.
func LinkDelayInstalled(qdisc, filter string, port int) bool {
	return strings.Contains(qdisc, "netem 30:") && strings.Contains(filter, fmt.Sprintf("match %08x/0000ffff at 20", port))
}

// ApplyLinkDelay installs the port-scoped delay on the pod.
func ApplyLinkDelay(ctx context.Context, e env.Env, p Pod, port, delayMS, jitterMS int) error {
	_, err := NsExec(ctx, e, p, LinkDelayScript(port, delayMS, jitterMS))
	return err
}

// LinkDelayActive reports whether the pod carries the delay for the port.
func LinkDelayActive(ctx context.Context, e env.Env, p Pod, port int) (bool, error) {
	out, err := NsExec(ctx, e, p, "tc qdisc show dev eth0; echo ---; tc filter show dev eth0")
	if err != nil {
		return false, err
	}
	q, f, _ := strings.Cut(out, "---")
	return LinkDelayInstalled(q, f, port), nil
}

// ClearLinkDelay removes the port-scoped delay if the pod carries it.
func ClearLinkDelay(ctx context.Context, e env.Env, p Pod) error {
	out, err := NsExec(ctx, e, p, "tc qdisc show dev eth0")
	if err != nil || !strings.Contains(out, "netem 30:") {
		return err
	}
	_, err = NsExec(ctx, e, p, "tc qdisc del dev eth0 root")
	return err
}

// Netem is what a netem qdisc does: delay, jitter and loss.
type Netem struct {
	DelayMS, JitterMS, LossPct float64
}

// NetemOf reads netem arguments as sdobench writes them ("delay 300ms 20ms loss 5%").
func NetemOf(args string) Netem {
	n, _ := parseNetem(append([]string{"netem"}, strings.Fields(args)...))
	return n
}

// NetemShown reads the netem qdisc that `tc qdisc show` prints on the first
// line containing marker ("netem 30:" for the port-scoped one, "netem" for a
// root one). tc prints times in its own units ("delay 5s", "delay 1.5s  1s",
// "delay 300ms  20ms"), never as written, so values are compared, not text.
func NetemShown(qdisc, marker string) (Netem, bool) {
	for _, line := range strings.Split(qdisc, "\n") {
		if i := strings.Index(line, marker); i >= 0 {
			return parseNetem(strings.Fields(line[i:]))
		}
	}
	return Netem{}, false
}

// Same reports whether two netem settings agree (within tc's rounding).
func (n Netem) Same(o Netem) bool {
	near := func(a, b float64) bool {
		d, tol := a-b, 0.01+0.01*b
		return d < tol && -d < tol
	}
	return near(n.DelayMS, o.DelayMS) && near(n.JitterMS, o.JitterMS) && near(n.LossPct, o.LossPct)
}

func parseNetem(f []string) (Netem, bool) {
	var n Netem
	if len(f) == 0 || f[0] != "netem" {
		return n, false
	}
	for i := 1; i < len(f); i++ {
		switch f[i] {
		case "delay":
			if i+1 < len(f) {
				n.DelayMS, _ = tcMS(f[i+1])
				i++
				if i+1 < len(f) {
					if j, ok := tcMS(f[i+1]); ok {
						n.JitterMS = j
						i++
					}
				}
			}
		case "loss":
			if i+1 < len(f) {
				n.LossPct, _ = strconv.ParseFloat(strings.TrimSuffix(f[i+1], "%"), 64)
				i++
			}
		}
	}
	return n, true
}

// tcMS turns a tc time ("5s", "1.5s", "300ms", "800us") into milliseconds.
func tcMS(s string) (float64, bool) {
	for _, u := range []struct {
		suffix string
		ms     float64
	}{{"us", 0.001}, {"ms", 1}, {"s", 1000}} {
		if v, ok := strings.CutSuffix(s, u.suffix); ok {
			x, err := strconv.ParseFloat(v, 64)
			return x * u.ms, err == nil
		}
	}
	return 0, false
}

// TcTime prints a time in milliseconds the way tc does ("300ms", "5s", "1.5s").
func TcTime(ms float64) string {
	if ms >= 1000 {
		return strconv.FormatFloat(ms/1000, 'g', -1, 64) + "s"
	}
	return strconv.FormatFloat(ms, 'g', -1, 64) + "ms"
}

// TcShowNetem prints netem arguments the way `tc qdisc show` does (two spaces
// before the jitter, times in tc's units). The conformance sim uses it so a
// check that compares text with what was written fails there too.
func TcShowNetem(args string) string {
	n := NetemOf(args)
	var parts []string
	if n.DelayMS > 0 {
		d := "delay " + TcTime(n.DelayMS)
		if n.JitterMS > 0 {
			d += "  " + TcTime(n.JitterMS)
		}
		parts = append(parts, d)
	}
	if n.LossPct > 0 {
		parts = append(parts, "loss "+strconv.FormatFloat(n.LossPct, 'g', -1, 64)+"%")
	}
	return strings.Join(parts, " ")
}
