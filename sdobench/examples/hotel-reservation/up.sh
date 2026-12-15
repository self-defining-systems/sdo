#!/usr/bin/env bash
# Deploy DeathStarBench hotelReservation into $NAMESPACE (idempotent).
set -euo pipefail
export PATH=$HOME/.local/go/bin:$HOME/.local/bin:$PATH
HERE="$(cd "$(dirname "$0")" && pwd)"
NAMESPACE="${NAMESPACE:-hotel-reservation}"
CTX="${KUBE_CONTEXT:-kind-${KIND_CLUSTER:-sdobench}}"
TIMEOUT="${WAIT_TIMEOUT:-300s}"
k() { kubectl --context "$CTX" "$@"; }

# 1. app images: build from source if absent, then make sure kind nodes have them. The manifests name the pinned
# content tag; a build of another source (HOTEL_SRC, HOTEL_IMAGE) has its own tag, which the apply below puts in.
"$HERE/images.sh"
PINNED=sdobench/hotel:dsb-6ecb09706140-99651371
IMAGE="$("$HERE/images.sh" --list)"   # the app image is the first line (no early-exit pipe under pipefail)
IMAGE=${IMAGE%%$'\n'*}
apply() { sed "s|image: $PINNED\$|image: $IMAGE|" "$1" | k -n "$NAMESPACE" apply -f -; }

# 2. namespace + staged rollout (infra -> backend services -> frontend)
k get ns "$NAMESPACE" >/dev/null 2>&1 || k create ns "$NAMESPACE"
apply "$HERE/manifests/00-infra.yaml"
k -n "$NAMESPACE" wait --for=condition=Available deploy --all --timeout="$TIMEOUT"
apply "$HERE/manifests/10-services.yaml"
k -n "$NAMESPACE" wait --for=condition=Available deploy --all --timeout="$TIMEOUT"
apply "$HERE/manifests/20-frontend.yaml"
k -n "$NAMESPACE" wait --for=condition=Available deploy --all --timeout="$TIMEOUT"

# 3. data is seeded by each service on first start (cmd/*/db.go). Wait until a
# real request works end to end (search + user check through all dependencies).
NODE_IP="${SDOBENCH_ENTRY_HOST:-$(k get node -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')}"
NP="$(k -n "$NAMESPACE" get svc frontend -o jsonpath='{.spec.ports[0].nodePort}')"
URL="http://$NODE_IP:$NP"
for i in $(seq 1 90); do
  if curl -fsS -m 5 "$URL/hotels?inDate=2015-04-09&outDate=2015-04-10&lat=38.0235&lon=-122.095" | grep FeatureCollection >/dev/null \
     && curl -fsS -m 5 "$URL/user?username=Cornell_30&password=0000000000" | grep "Login successfully" >/dev/null; then
    echo "hotel ready at $URL"; exit 0
  fi
  sleep 2
done
echo "hotel: app did not become functional" >&2; exit 1
