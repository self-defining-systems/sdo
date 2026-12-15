package deploy_test

// Tests of kind-lane.sh up on a cluster that already exists: a sound one is adopted as is, a half-made one (its control
// plane never finished kubeadm, or its API server does not answer) is deleted and made anew instead of reused.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stateKind is a kind whose cluster "lane" exists until it is deleted and again once it is created ($STUB_DIR/gone).
const stateKind = `#!/usr/bin/env bash
echo "kind $*" >> "$STUB_LOG"
case "$1 $2" in
  "get clusters") [ -e "$STUB_DIR/gone" ] || echo lane; exit 0 ;;
  "get nodes") [ -e "$STUB_DIR/gone" ] || printf 'lane-control-plane\nlane-worker\n'; exit 0 ;;
  "get kubeconfig") echo "current-context: kind-lane"; exit 0 ;;
  "delete cluster") : > "$STUB_DIR/gone"; exit 0 ;;
  "create cluster")
    rm -f "$STUB_DIR/gone"
    while [ $# -gt 0 ]; do [ "$1" = --kubeconfig ] && : > "$2"; shift; done
    exit 0 ;;
esac
`

// laneDocker answers the evidence-mount inspect and fails the admin.conf test while $STUB_DIR/no-admin exists.
const laneDocker = `#!/usr/bin/env bash
echo "docker $*" >> "$STUB_LOG"
case "$1" in
  inspect) case "$*" in *bench-evidence*) printf '%s' "$STUB_MOUNT" ;; *) echo "img sha256:id" ;; esac ;;
  exec) case "$*" in *admin.conf*) [ ! -e "$STUB_DIR/no-admin" ] || exit 1 ;; esac ;;
  run) case "$*" in *fzkernelcheck*) exit 0 ;; esac ;;
esac
exit 0
`

// laneKubectl fails /readyz while $STUB_DIR/api-down exists.
const laneKubectl = `#!/usr/bin/env bash
case "$*" in *readyz*) [ ! -e "$STUB_DIR/api-down" ] || exit 1 ;; esac
cat >/dev/null
`

func laneEnv(t *testing.T) *env {
	e := setup(t)
	for name, body := range map[string]string{"kind": stateKind, "docker": laneDocker, "kubectl": laneKubectl} {
		if err := os.WriteFile(filepath.Join(e.dir, "bin", name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *env) upExisting() string {
	e.t.Helper()
	out, err := e.run(e.with("KIND_NODE_PRELOAD=", "KIND_LANE_API_TIMEOUT=1"), "kind-lane.sh", "up", "lane", filepath.Join(e.dir, "kube", "lane"), filepath.Join(e.dir, "ev"))
	if err != nil {
		e.t.Fatalf("up: %v\n%s\nlog:\n%s", err, out, e.log())
	}
	return out
}

func TestLaneUpRecreatesAHalfMadeCluster(t *testing.T) {
	for _, c := range []struct{ name, marker, why string }{
		{"no admin.conf", "no-admin", "never finished kubeadm (no /etc/kubernetes/admin.conf on lane-control-plane)"},
		{"API server silent", "api-down", "did not answer /readyz within 1s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := laneEnv(t)
			os.WriteFile(filepath.Join(e.dir, c.marker), nil, 0o644)
			// the broken state is the old cluster's: the new one is sound
			os.WriteFile(filepath.Join(e.dir, "bin", "kind"), []byte(strings.Replace(stateKind, `"delete cluster") :`, `"delete cluster") rm -f "$STUB_DIR/`+c.marker+`"; :`, 1)), 0o755)
			out := e.upExisting()
			if !strings.Contains(out, "exists but is not usable: its") || !strings.Contains(out, c.why) {
				t.Fatalf("no reason given:\n%s", out)
			}
			log := e.log()
			del, create := strings.Index(log, "kind delete cluster --name lane"), strings.Index(log, "kind create cluster --name lane")
			if del < 0 || create < del {
				t.Fatalf("want delete then create:\n%s", log)
			}
		})
	}
}

func TestLaneUpAdoptsASoundCluster(t *testing.T) {
	e := laneEnv(t)
	e.upExisting()
	if log := e.log(); strings.Contains(log, "delete cluster") || strings.Contains(log, "create cluster") {
		t.Fatalf("a sound cluster was not adopted as is:\n%s", log)
	}
}
