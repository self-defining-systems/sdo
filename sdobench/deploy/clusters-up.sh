#!/usr/bin/env bash
# Create several small kind clusters PREFIX1..PREFIXN for app copies (idempotent).
#
#   deploy/clusters-up.sh PREFIX N [WORKERS]           # e.g. deploy/clusters-up.sh fzg 4 2
#
# Many small clusters instead of one big one: one cluster's kubelets and containerd
# saturate long before the host's CPU does (docs/speed.md, "Copies"). No host port
# mappings (several clusters on one host would collide); lanes reach their entry
# through the control-plane container IP. maxPods 250 per node.
#
# Images: SEED_FROM=<kind node container> copies every image that node has into each
# new node (containerd export/import keeps digest references, which `kind load` does
# not), so pinned-by-digest images never need the registry again.
set -euo pipefail
PREFIX=${1:?usage: clusters-up.sh PREFIX N [WORKERS]}
N=${2:?usage: clusters-up.sh PREFIX N [WORKERS]}
WORKERS=${3:-2}
cfg=$(mktemp)
trap 'rm -f "$cfg"' EXIT
{
  echo "kind: Cluster"
  echo "apiVersion: kind.x-k8s.io/v1alpha4"
  echo "kubeadmConfigPatches:"
  echo "  - |"
  echo "    kind: KubeletConfiguration"
  echo "    maxPods: 250"
  echo "nodes:"
  echo "  - role: control-plane"
  for _ in $(seq 1 "$WORKERS"); do echo "  - role: worker"; done
} >"$cfg"
pids=()
for i in $(seq 1 "$N"); do
  name=$PREFIX$i
  if kind get clusters 2>/dev/null | grep -x "$name" >/dev/null; then
    echo "kind cluster $name already exists"
    continue
  fi
  (kind create cluster --name "$name" --config "$cfg" --wait 180s >/dev/null 2>&1 && echo "created $name" || echo "FAILED $name") &
  pids+=($!)
  sleep 5 # kind creates are heavy on docker; stagger them
done
for p in "${pids[@]}"; do wait "$p" || true; done
if [ -n "${SEED_FROM:-}" ]; then
  refs=$(docker exec "$SEED_FROM" ctr -n k8s.io images ls -q | grep -v '^sha256:' | grep -v '^registry.k8s.io/\|^docker.io/kindest/')
  for i in $(seq 1 "$N"); do
    for node in $(kind get nodes --name "$PREFIX$i"); do
      [ "$node" = "$SEED_FROM" ] && continue
      missing=""
      have=$(docker exec "$node" ctr -n k8s.io images ls -q)
      for r in $refs; do grep -qxF "$r" <<<"$have" || missing="$missing $r"; done
      [ -z "$missing" ] && continue
      echo "seeding $node with$(wc -w <<<"$missing") images"
      # shellcheck disable=SC2086
      docker exec "$SEED_FROM" ctr -n k8s.io images export --platform linux/amd64 - $missing |
        docker exec -i "$node" ctr -n k8s.io images import --platform linux/amd64 - >/dev/null &
    done
  done
  wait
fi
for i in $(seq 1 "$N"); do
  kubectl --context "kind-$PREFIX$i" wait --for=condition=Ready nodes --all --timeout=180s >/dev/null && echo "kind-$PREFIX$i ready"
done
