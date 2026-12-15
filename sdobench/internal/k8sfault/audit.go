package k8sfault

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// The node audit looks for fault state that lives on the kind nodes rather
// than in the namespace, where a snapshot of Kubernetes objects cannot see it:
// a netem qdisc in a pod's network namespace, an io.max limit or a frozen
// cgroup on a container, a connection-hold helper still running, a shm filler
// file. Nothing of this kind belongs to a lane between runs; finding any means
// an undo did not run (a killed process) or did not finish.
//
// Not covered: a CPU limit written to cpu.max (it equals a legitimate limit
// in form) and a lowered RLIMIT_NOFILE (apps set their own).

// auditScript runs on a node with `sh -c script namespace clean holdprefix shmfile`.
// It prints one line per finding ("kind pod detail") and, with clean=1,
// removes what it found.
const auditScript = `ns="$0"; clean="$1"; hold="$2"; shm="$3"
for id in $(crictl ps -q --label io.kubernetes.pod.namespace="$ns" 2>/dev/null); do
  pid=$(crictl inspect -o go-template --template '{{.info.pid}}' "$id" 2>/dev/null)
  case "$pid" in ''|0|*[!0-9]*) continue;; esac
  pod=$(crictl inspect -o go-template --template '{{index .status.labels "io.kubernetes.pod.name"}}' "$id" 2>/dev/null)
  if nsenter -t "$pid" -n tc qdisc show dev eth0 2>/dev/null | grep -q netem; then
    echo "netem $pod eth0"
    [ "$clean" = 1 ] && nsenter -t "$pid" -n tc qdisc del dev eth0 root 2>/dev/null
  fi
  cg=/sys/fs/cgroup$(awk -F: '$1=="0"{print $3}' /proc/$pid/cgroup 2>/dev/null)
  if [ -s "$cg/io.max" ]; then
    echo "io.max $pod $(tr '\n' ' ' < "$cg/io.max")"
    if [ "$clean" = 1 ]; then
      awk '{print $1" rbps=max wbps=max riops=max wiops=max"}' "$cg/io.max" | while read -r l; do echo "$l" > "$cg/io.max"; done
    fi
  fi
  if [ "$(cat "$cg/cgroup.freeze" 2>/dev/null)" = 1 ]; then
    echo "frozen $pod cgroup.freeze=1"
    [ "$clean" = 1 ] && echo 0 > "$cg/cgroup.freeze"
  fi
  d=$(crictl inspect -o go-template --template '{{range .info.runtimeSpec.mounts}}{{if eq .destination "/dev/shm"}}{{.source}}{{end}}{{end}}' "$id" 2>/dev/null)
  if [ -n "$d" ] && [ -e "$d/$shm" ]; then
    echo "shm $pod $shm"
    [ "$clean" = 1 ] && rm -f "$d/$shm"
  fi
done
for pf in /run/sdobench-hold-"$hold"*.pid; do
  [ -f "$pf" ] || continue
  p=$(cat "$pf")
  if kill -0 "$p" 2>/dev/null; then
    echo "helper - connection-hold pid $p ($pf)"
    [ "$clean" = 1 ] && kill -9 "$p" 2>/dev/null
  fi
  [ "$clean" = 1 ] && rm -f "$pf" "${pf%.pid}.log"
done
true`

// ShmFile is the shm filler's file name (shmfill.File; repeated here so the
// audit does not import an action).
const ShmFile = "shm_leaked_segment"

var noNodesNote sync.Once

// AuditNodes lists node-side fault state left on the pods of e.Namespace, as
// "node: kind pod detail" lines, sorted. With clean it also removes it.
func AuditNodes(ctx context.Context, e env.Env, clean bool) ([]string, error) {
	e = e.WithDefaults()
	if !e.HasNodes() {
		noNodesNote.Do(func() {
			fmt.Fprintf(os.Stderr, "node audit skipped: %v; node-level fault residue is not checked on this lane\n", env.ErrNoNodes)
		})
		return nil, nil
	}
	out, err := e.Exec(ctx, "kubectl", "--context", e.KubeContext, "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return nil, err
	}
	flag := "0"
	if clean {
		flag = "1"
	}
	var found []string
	var errs []error
	for _, n := range strings.Fields(string(out)) {
		res, err := e.NodeExec(ctx, n, "sh", "-c", auditScript, e.Namespace, flag, Sanitize(e.Namespace+"-"), ShmFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("node %s: %w", n, err))
			continue
		}
		for _, l := range strings.Split(string(res), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				found = append(found, n+": "+l)
			}
		}
	}
	sort.Strings(found)
	return found, errors.Join(errs...)
}
