// Package connectionhold is the connection-hold action: a misbehaving client
// that holds idle connections to a dependency until it runs out of slots. The
// client is a static helper (./connflood, one protocol file each: postgres,
// mysql, redis) that sdobench builds, copies into the kind node holding the
// dependency's pod and runs inside that pod's network namespace, so no object
// is created in the app namespace. With evict it also ends other clients'
// sessions now and then, so their pools must reconnect into a full server.
// With connections left at 0 it holds until the server's own connection limit
// refuses it, whatever that limit is set to. Protocol tcp opens plain
// connections without a handshake (a Thrift or gRPC service, memcached); give
// it a connection count, since such a server may never refuse. Undo stops the helper on every node.
package connectionhold

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type connectionHold struct{}

func init() { action.Register(connectionHold{}) }

func (connectionHold) Spec() action.Spec {
	pmin, pmax := action.Range(1, 65535)
	cmin, cmax := action.Range(0, 10000)
	return action.Spec{
		Name:     "connection-hold",
		Describe: "a client inside the dependency pod's network namespace holds connections until the server is full",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "the dependency's workload ref"},
			{Name: "port", Type: action.Number, Min: pmin, Max: pmax, Integer: true, Required: true, Help: "the dependency's port inside its pod"},
			{Name: "protocol", Type: action.String, Enum: []string{targets.ProtoPostgres, targets.ProtoMySQL, targets.ProtoRedis, targets.ProtoTCP}, Required: true, Help: "wire protocol of the dependency; tcp holds plain idle connections (no handshake, nothing to evict) against any server"},
			{Name: "user", Type: action.String, Help: "user to log in as (postgres, mysql; redis: ignored)"},
			{Name: "database", Type: action.String, Help: "database to connect to (postgres, mysql; redis: database number, optional)"},
			{Name: "password_secret", Type: action.String, Help: "secret#key holding the password (empty: no password)"},
			{Name: "password_in", Type: action.String, Enum: []string{"value", "url"}, Default: "value", Help: "value: the key holds the password; url: the key holds a connection URL containing it"},
			{Name: "connections", Type: action.Number, Min: cmin, Max: cmax, Integer: true, Default: 0.0, Help: "connections to hold; 0 = until the server's own connection limit refuses more"},
			{Name: "evict", Type: action.Bool, Default: true, Help: "also end other clients' sessions every 2 s while full"},
		},
		Targets:     []string{targets.KindDependency},
		Requires:    "a postgres, mysql or redis dependency, or any TCP server (protocol tcp)",
		Blast:       action.BlastWorkload,
		Persistence: action.PerInstance, // the helper is tied to the pod's network namespace
		NodeLevel:   true,
	}
}

const helperPath = "/usr/local/bin/sdobench-connflood" // not under /tmp: node /tmp is noexec

func pidFile(ns, wl string) string {
	return "/run/sdobench-hold-" + k8sfault.Sanitize(ns+"-"+strings.ReplaceAll(wl, "/", "-")) + ".pid"
}

// startScript runs with `sh -c script password pidfile pid logfile flags...`.
// $0 is the script's own name slot (never touched by shift), so capturing
// pf/pid/log from $1..$3 leaves exactly 3 positional parameters to shift away
// before "$@" is the flags that follow: a mistaken "shift 4" here once ate the
// first flag's name, silently falling back to its default (masked for years
// because that default happened to match the one app this ran against).
const startScript = `export CONNFLOOD_PASSWORD="$0"; pf="$1"; pid="$2"; log="$3"; shift 3
nohup sh -c 'echo $$ > "$0"; pid="$1"; shift; exec nsenter -t "$pid" -n ` + helperPath + ` "$@"' "$pf" "$pid" "$@" > "$log" 2>&1 &
sleep 0.2; true`

// activeScript runs with `sh -c script pidfile podpid`: yes when the helper runs
// in the network namespace of the current pod.
const activeScript = `[ -f "$0" ] || { echo no; exit 0; }
p=$(cat "$0")
kill -0 "$p" 2>/dev/null || { echo no; exit 0; }
[ "$(readlink /proc/$p/ns/net)" = "$(readlink /proc/$1/ns/net)" ] && echo yes || echo no`

// stopScript runs with `sh -c script pidfile`; it stops the helper and removes
// the binary when no other helper remains on the node.
const stopScript = `if [ -f "$0" ]; then p=$(cat "$0"); kill "$p" 2>/dev/null; i=0
  while kill -0 "$p" 2>/dev/null && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done
  kill -9 "$p" 2>/dev/null; rm -f "$0"; fi
rm -f "${0%.pid}.log"
ls /run/sdobench-hold-*.pid >/dev/null 2>&1 || rm -f ` + helperPath + `; true`

func goArch(uname string) (string, error) {
	switch strings.TrimSpace(uname) {
	case "x86_64", "amd64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	}
	return "", fmt.Errorf("unsupported node architecture %q", strings.TrimSpace(uname))
}

func firstPod(ctx context.Context, e env.Env, c action.Call) (k8sfault.Pod, int, error) {
	ps, err := k8sfault.WorkloadPods(ctx, e, c.Args.Str("workload"), "")
	if err != nil {
		return k8sfault.Pod{}, 0, err
	}
	if len(ps) == 0 {
		return k8sfault.Pod{}, 0, k8sfault.NoTarget("no running pod of %s", c.Args.Str("workload"))
	}
	pid, err := k8sfault.HostPID(ctx, e, ps[0])
	return ps[0], pid, err
}

// Active is true when the helper runs in the current pod's network namespace.
// After the pod is replaced the old helper is stuck in the old namespace.
func (connectionHold) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	e = e.WithDefaults()
	p, pid, err := firstPod(ctx, e, c)
	if err != nil {
		return false, k8sfault.IgnoreGone(k8sfault.IgnoreNotFound(err))
	}
	out, err := e.NodeExec(ctx, p.Node, "sh", "-c", activeScript, pidFile(e.Namespace, c.Args.Str("workload")), strconv.Itoa(pid))
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == "yes", nil
}

// Inject starts the helper unless it already runs in the current pod.
func (h connectionHold) Inject(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	if on, err := h.Active(ctx, e, c); err != nil || on {
		return err
	}
	p, pid, err := firstPod(ctx, e, c)
	if err != nil {
		return err
	}
	out, err := e.NodeExec(ctx, p.Node, "uname", "-m")
	if err != nil {
		return err
	}
	arch, err := goArch(string(out))
	if err != nil {
		return err
	}
	bin, err := build(ctx, e, arch)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	// Stop a helper left in an older pod (on any node) so two never run side by side.
	if err := stop(ctx, e, c); err != nil {
		return err
	}
	if _, err := e.NodeExecStdin(ctx, p.Node, data, "sh", "-c",
		"cat > "+helperPath+".new && chmod 755 "+helperPath+".new && mv "+helperPath+".new "+helperPath); err != nil {
		return err
	}
	password := ""
	if ref := c.Args.Str("password_secret"); ref != "" {
		name, key, _ := strings.Cut(ref, "#")
		b64, err := e.Kubectl(ctx, "get", "secret", name, "-o", "jsonpath={.data."+key+"}")
		if err != nil {
			return err
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b64)))
		if err != nil {
			return err
		}
		password = string(raw)
		if c.Args.Str("password_in") == "url" {
			u, err := url.Parse(password)
			if err != nil {
				return fmt.Errorf("password_in url: %w", err)
			}
			password, _ = u.User.Password()
		}
	}
	pf := pidFile(e.Namespace, c.Args.Str("workload"))
	args := []string{"sh", "-c", startScript, password, pf, strconv.Itoa(pid), strings.TrimSuffix(pf, ".pid") + ".log",
		"-protocol", c.Args.Str("protocol"), "-addr", "127.0.0.1:" + strconv.Itoa(c.Args.Int("port")),
		"-user", c.Args.Str("user"), "-db", c.Args.Str("database"),
		"-max", strconv.Itoa(c.Args.Int("connections")), "-evict=" + strconv.FormatBool(c.Args.Bool("evict"))}
	_, err = e.NodeExec(ctx, p.Node, args...)
	return err
}

// build compiles the helper once per architecture into StateDir/bin.
func build(ctx context.Context, e env.Env, arch string) (string, error) {
	bin := filepath.Join(e.StateDir, "bin", "connflood-"+arch)
	if _, err := os.Stat(bin); err == nil {
		return bin, nil
	}
	root := e.RepoRoot
	if root == "" {
		root = "."
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	_, err := e.Exec(ctx, "env", "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch, "go", "build", "-C", root, "-o", bin, "./internal/actions/connectionhold/connflood")
	return bin, err
}

// Undo stops the helper on every node (the pod may have moved since Inject).
func (connectionHold) Undo(ctx context.Context, e env.Env, c action.Call) error {
	return stop(ctx, e.WithDefaults(), c)
}

func stop(ctx context.Context, e env.Env, c action.Call) error {
	out, err := e.Exec(ctx, "kubectl", "--context", e.KubeContext, "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range strings.Fields(string(out)) {
		_, err := e.NodeExec(ctx, n, "sh", "-c", stopScript, pidFile(e.Namespace, c.Args.Str("workload")))
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
