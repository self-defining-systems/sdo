package onboard

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// PackOptions describe a new pack. Name, EntryService and EntryPort are
// required; the rest fill the README, NOTICE and images script (a TODO is left
// where a value is missing).
type PackOptions struct {
	Name         string
	EntryService string   // the Service users reach
	EntryPort    int      // its port
	Images       []string // pinned image references (repo:tag or repo@digest)
	Upstream     string   // where the app's source lives
	Commit       string   // pinned upstream commit or tag
	License      string   // the upstream license
}

var packNameRE = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)

func (o PackOptions) validate() error {
	if !packNameRE.MatchString(o.Name) {
		return fmt.Errorf("name %q: lowercase letters, digits and '-', at most 40", o.Name)
	}
	if o.EntryService == "" || o.EntryPort <= 0 {
		return fmt.Errorf("the entry Service and its port are required")
	}
	return nil
}

func orTODO(s, what string) string {
	if s == "" {
		return "TODO(" + what + ")"
	}
	return s
}

// ScaffoldPack writes a new pack skeleton into dir (which must not hold a pack
// yet) and returns the files it wrote. The skeleton loads, but `CheckPack`
// reports the TODOs left for a person or agent to fill: the manifests, a
// readiness request, the journeys and the README.
func ScaffoldPack(dir string, o PackOptions) ([]string, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	for _, n := range []string{"app.yaml", "app.json"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			return nil, fmt.Errorf("%s already has %s; not overwriting", dir, n)
		}
	}
	images := "  TODO(pinned image references, one per line)"
	if len(o.Images) > 0 {
		images = "  " + strings.Join(o.Images, "\n  ")
	}
	files := []struct {
		name string
		mode os.FileMode
		body string
	}{
		{"app.yaml", 0o644, fmt.Sprintf(`name: %s
up: ./up.sh
down: ./down.sh
images: ./images.sh
entry:
  service: %s   # up.sh must make it type NodePort, with the nodePort left for Kubernetes to pick
  port: %d
journeys: journeys.yaml
`, o.Name, o.EntryService, o.EntryPort)},
		{"up.sh", 0o755, upScript(o)},
		{"down.sh", 0o755, fmt.Sprintf(`#!/usr/bin/env bash
# Remove %s from $NAMESPACE and wait.
set -euo pipefail
NAMESPACE="${NAMESPACE:-%s}"
CTX="${KUBE_CONTEXT:-kind-${KIND_CLUSTER:-sdobench}}"
kubectl --context "$CTX" delete ns "$NAMESPACE" --ignore-not-found --wait=true --timeout=300s
`, o.Name, o.Name)},
		{"images.sh", 0o755, fmt.Sprintf(`#!/usr/bin/env bash
# Pull the pinned images and load them into the kind nodes that lack them (idempotent).
set -euo pipefail
CLUSTER="${KIND_CLUSTER:-sdobench}"
IMAGES=(
%s
)
for img in "${IMAGES[@]}"; do
  docker image inspect "$img" >/dev/null 2>&1 || docker pull "$img"
done
# kind skips nodes that already hold the identical image
kind load docker-image --name "$CLUSTER" "${IMAGES[@]}" >/dev/null
`, images)},
		{"journeys.yaml", 0o644, `# TODO(journeys): replace with the app's real user paths: the reads users do most, and at
# least one write with a readback by ID (docs/app-packs.md, .agents/skills/onboard-app).
rate: 15
journeys:
  - name: home
    weight: 1
    request: {method: GET, path: "/"}
    expect: {status: [200]}
`},
		{"README.md", 0o644, fmt.Sprintf(`# %s

Example app pack for sdobench.

- Upstream: %s, pinned to %s. License: %s (see NOTICE). Nothing from the upstream repository
  is vendored here; the manifests in manifests/ are original to this pack.
- Run: sdobench app up --pack examples/%s --namespace NS, then
  sdobench check --pack examples/%s --namespace NS --duration 30s.

## Deployment

TODO(how up.sh deploys the app, pods, footprint, cold and warm bring-up time)

## Journeys

TODO(one line per journey: what it covers and how its readback proves the write)

## Quirks

TODO(what surprised you: seeding, caches, broken endpoints, timeouts)

## Generic screening

TODO(sdobench pack report output: which generic faults hurt users and which are masked)

## App-specific faults

TODO(one line per entry in faults/)
`, o.Name, orTODO(o.Upstream, "upstream URL"), orTODO(o.Commit, "commit"), orTODO(o.License, "license"), o.Name, o.Name)},
		{"NOTICE", 0o644, fmt.Sprintf(`%s example pack

The application is %s (%s), pinned to %s. Its images are pulled from their public registry and
its source is fetched at that commit when needed; neither is redistributed in this repository.
The Kubernetes manifests, journeys and scripts in this directory are original to this repository.
`, o.Name, orTODO(o.Upstream, "upstream URL"), orTODO(o.License, "license"), orTODO(o.Commit, "commit"))},
	}
	if err := os.MkdirAll(filepath.Join(dir, "manifests"), 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "faults"), 0o755); err != nil {
		return nil, err
	}
	var wrote []string
	for _, f := range files {
		p := filepath.Join(dir, f.name)
		if _, err := os.Stat(p); err == nil {
			return wrote, fmt.Errorf("%s exists; not overwriting", p)
		}
		if err := os.WriteFile(p, []byte(f.body), f.mode); err != nil {
			return wrote, err
		}
		wrote = append(wrote, p)
	}
	return wrote, nil
}

func upScript(o PackOptions) string {
	return fmt.Sprintf(`#!/usr/bin/env bash
# Deploy %[1]s into $NAMESPACE (idempotent). sdobench runs it with NAMESPACE, KUBE_CONTEXT and
# KIND_CLUSTER set; use $CTX for every kubectl call (the current context may be another cluster).
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
NAMESPACE="${NAMESPACE:-%[1]s}"
CTX="${KUBE_CONTEXT:-kind-${KIND_CLUSTER:-sdobench}}"
TIMEOUT="${WAIT_TIMEOUT:-300s}"
k() { kubectl --context "$CTX" "$@"; }

"$HERE/images.sh"
# A namespace an earlier down is still deleting cannot take new objects: wait until it is gone.
for i in $(seq 1 150); do
  [ "$(k get ns "$NAMESPACE" -o jsonpath='{.status.phase}' 2>/dev/null)" = Terminating ] || break
  sleep 2
done
k get ns "$NAMESPACE" >/dev/null 2>&1 || k create ns "$NAMESPACE"
# Applied in file-name order: number stores before the services that use them. No namespace
# and no fixed nodePort in the manifests (parallel namespaces would collide).
for f in "$HERE"/manifests/*.yaml; do
  k -n "$NAMESPACE" apply -f "$f"
done
k -n "$NAMESPACE" wait --for=condition=Available deploy --all --timeout="$TIMEOUT"
for s in $(k -n "$NAMESPACE" get sts -o name); do k -n "$NAMESPACE" rollout status "$s" --timeout="$TIMEOUT"; done

# Ready means a real request works end to end (seed data loaded, every dependency reached).
READY_PATH="/"   # TODO(readiness: a request that goes through every dependency)
NODE_IP="${SDOBENCH_ENTRY_HOST:-$(k get node -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')}"
NP="$(k -n "$NAMESPACE" get svc %[2]s -o jsonpath='{.spec.ports[?(@.port==%[3]d)].nodePort}')"
URL="http://$NODE_IP:$NP"
for i in $(seq 1 150); do
  if curl -fsS -m 5 -o /dev/null "$URL$READY_PATH"; then echo "%[1]s ready at $URL"; exit 0; fi
  sleep 2
done
echo "%[1]s: not functional at $URL$READY_PATH" >&2; exit 1
`, o.Name, o.EntryService, o.EntryPort)
}
