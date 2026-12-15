#!/usr/bin/env bash
# Deploy sock-shop into $NAMESPACE (idempotent). sdobench runs it with NAMESPACE, KUBE_CONTEXT and
# KIND_CLUSTER set; use $CTX for every kubectl call (the current context may be another cluster).
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
NAMESPACE="${NAMESPACE:-sock-shop}"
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
READY_PATH="/catalogue?size=1"   # front-end -> catalogue -> catalogue-db (seeded socks)
NODE_IP="${SDOBENCH_ENTRY_HOST:-$(k get node -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')}"
NP="$(k -n "$NAMESPACE" get svc front-end -o jsonpath='{.spec.ports[?(@.port==80)].nodePort}')"
URL="http://$NODE_IP:$NP"
for i in $(seq 1 150); do
  if curl -fsS -m 5 -o /dev/null "$URL$READY_PATH"; then echo "sock-shop ready at $URL"; exit 0; fi
  sleep 2
done
echo "sock-shop: not functional at $URL$READY_PATH" >&2; exit 1
