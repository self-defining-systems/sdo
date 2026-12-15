#!/usr/bin/env bash
# Deploy blueprint-hotel into $NAMESPACE (idempotent). sdobench runs it with NAMESPACE, KUBE_CONTEXT and
# KIND_CLUSTER set; use $CTX for every kubectl call (the current context may be another cluster).
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
NAMESPACE="${NAMESPACE:-blueprint-hotel}"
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
# Applied in file-name order: stores before the services that seed and read them, the entry last. No namespace
# and no fixed nodePort in the manifests (parallel namespaces would collide). The services are not waited on
# between files: one that starts before its store answers retries by restarting.
for f in "$HERE"/manifests/*.yaml; do
  k -n "$NAMESPACE" apply -f "$f"
done
k -n "$NAMESPACE" wait --for=condition=Available deploy --all --timeout="$TIMEOUT"

# Ready means real requests work end to end (the services seed their MongoDB stores themselves when they start, so
# an empty store is not ready): a search crosses frontend, search, geo, rate, reserv and profile (caches and stores);
# a recommendation crosses recomd; a login crosses user, whose users are loaded from MongoDB at start.
SEARCH_PATH="/SearchHandler?customerName=up-check&inDate=2015-04-12&outDate=2015-04-20&lat=37.7835&lon=-122.41&locale=en"
RECOMMEND_PATH="/RecommendHandler?lat=37.7835&lon=-122.41&require=rate&locale=en"
LOGIN_PATH="/UserHandler?username=Cornell_0&password=0000000000"
NODE_IP="${SDOBENCH_ENTRY_HOST:-$(k get node -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')}"
NP="$(k -n "$NAMESPACE" get svc frontend-service -o jsonpath='{.spec.ports[?(@.port==2000)].nodePort}')"
URL="http://$NODE_IP:$NP"
for i in $(seq 1 150); do
  if curl -fsS -m 5 "$URL$SEARCH_PATH" | grep 'Hotel Zetta' >/dev/null \
     && curl -fsS -m 5 "$URL$RECOMMEND_PATH" | grep 'St. Regis' >/dev/null \
     && curl -fsS -m 5 "$URL$LOGIN_PATH" | grep 'Login successful' >/dev/null; then echo "blueprint-hotel ready at $URL"; exit 0; fi
  sleep 2
done
echo "blueprint-hotel: not functional at $URL" >&2; exit 1
