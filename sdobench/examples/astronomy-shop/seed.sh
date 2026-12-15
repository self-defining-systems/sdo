#!/usr/bin/env bash
# Brings a running copy back to serving (app.yaml `seed:`, `sdobench app seed`). The catalog is loaded by
# PostgreSQL's init script on the first start and the seed carts are written by the journeys' own setup,
# so there is no data to rebuild here: this only makes sure the shop answers as a healthy one does. An
# operator that re-deploys everything at once can leave services that started before their store or the
# flag service with a dead connection; restarting the Go/.NET/Node services (never the stores) clears that.
# Idempotent: it returns at once when the entry serves.
set -euo pipefail
NAMESPACE="${NAMESPACE:-astronomy-shop}"
CLUSTER="${KIND_CLUSTER:-${CLUSTER:-sdobench}}"
CTX="${KUBE_CONTEXT:-kind-$CLUSTER}"
GRACE="${SEED_GRACE:-20}"        # seconds a just-restarted app may take to serve before it counts as broken
POLLS="${SEED_POLLS:-60}"        # polls (SEED_POLL_SLEEP apart) for the app to serve after the restart
SLEEP="${SEED_POLL_SLEEP:-2}"
k() { kubectl --context "$CTX" -n "$NAMESPACE" "$@"; }
NODEIP=${SDOBENCH_ENTRY_HOST:-$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$CLUSTER-control-plane")}
NODEPORT=$(k get svc frontend-proxy -o jsonpath='{.spec.ports[?(@.port==8080)].nodePort}')
BASE="http://$NODEIP:$NODEPORT"

serving() {   # catalog (PostgreSQL), cart (valkey), recommendation, ad and shipping answer as a healthy shop does
  curl -s --max-time 5 "$BASE/api/products?currencyCode=USD" | grep OLJCESPC7Z >/dev/null &&
    curl -s --max-time 5 "$BASE/api/cart?sessionId=seed-check&currencyCode=USD" | grep '"items"' >/dev/null &&
    curl -s --max-time 5 "$BASE/api/recommendations?productIds=OLJCESPC7Z&currencyCode=USD" | grep '"id"' >/dev/null &&
    curl -s --max-time 5 "$BASE/api/data?contextKeys=binoculars" | grep redirectUrl >/dev/null
}

for d in $(k get deploy -o name); do k rollout status "$d" --timeout=300s >/dev/null; done

end=$(( $(date +%s) + GRACE ))
while :; do
  if serving; then echo "seed: the entry serves, nothing to do"; exit 0; fi
  [ "$(date +%s)" -ge "$end" ] && break
  sleep 1
done

echo "seed: the entry does not serve; restarting the services (not the stores)"
SVCS=$(k get deploy -o name | grep -vE '/(valkey-cart|postgresql|kafka|flagd)$')
for d in $SVCS; do k rollout restart "$d" >/dev/null; done
for d in $SVCS; do k rollout status "$d" --timeout=300s >/dev/null; done
for _ in $(seq 1 "$POLLS"); do
  if serving; then echo "seed: done"; exit 0; fi
  sleep "$SLEEP"
done
echo "seed: the entry still does not serve" >&2
exit 1
