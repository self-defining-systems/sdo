#!/usr/bin/env bash
# Deploy astronomy-shop into $NAMESPACE (idempotent). sdobench runs it with NAMESPACE, KUBE_CONTEXT and
# KIND_CLUSTER set; use $CTX for every kubectl call (the current context may be another cluster).
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
NAMESPACE="${NAMESPACE:-astronomy-shop}"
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
# From data/ (two upstream files at the pinned commit, see NOTICE). Created, not applied from a file: the
# flag ConfigMap holds the whole flag file as one data key, and a re-run of up leaves a ConfigMap an operator or a fault changed as it is (apply would put the file back).
k -n "$NAMESPACE" get cm postgresql-init >/dev/null 2>&1 \
  || k -n "$NAMESPACE" create cm postgresql-init --from-file=init.sql="$HERE/data/init.sql"
k -n "$NAMESPACE" get cm flagd-config >/dev/null 2>&1 \
  || k -n "$NAMESPACE" create cm flagd-config --from-file=demo.flagd.json="$HERE/data/demo.flagd.json"
# Applied in file-name order: number stores before the services that use them. No namespace
# and no fixed nodePort in the manifests (parallel namespaces would collide).
for f in "$HERE"/manifests/*.yaml; do
  k -n "$NAMESPACE" apply -f "$f"
done
k -n "$NAMESPACE" wait --for=condition=Available deploy --all --timeout="$TIMEOUT"
for s in $(k -n "$NAMESPACE" get sts -o name); do k -n "$NAMESPACE" rollout status "$s" --timeout="$TIMEOUT"; done

# Ready means a real request works end to end (seed data loaded, every dependency reached).
# /api/products crosses frontend, product-catalog and PostgreSQL; /api/cart crosses frontend, cart and valkey.
READY_PATH="/api/products?currencyCode=USD"
READY_CART_PATH="/api/cart?sessionId=up-check&currencyCode=USD"
NODE_IP="${SDOBENCH_ENTRY_HOST:-$(k get node -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')}"
NP="$(k -n "$NAMESPACE" get svc frontend-proxy -o jsonpath='{.spec.ports[?(@.port==8080)].nodePort}')"
URL="http://$NODE_IP:$NP"
for i in $(seq 1 150); do
  if curl -fsS -m 5 "$URL$READY_PATH" | grep OLJCESPC7Z >/dev/null && curl -fsS -m 5 "$URL$READY_CART_PATH" | grep '"items"' >/dev/null; then echo "astronomy-shop ready at $URL"; exit 0; fi
  sleep 2
done
echo "astronomy-shop: not functional at $URL$READY_PATH" >&2; exit 1
