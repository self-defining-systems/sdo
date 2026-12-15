#!/usr/bin/env bash
# Brings the app back to serving on a running copy (app.yaml `seed:`). The Go services register with consul once, at
# startup, and consul keeps the registrations in memory (the mongo stores are on volumes, the caches refill). An
# operator that re-deploys the app restarts every workload at once, services and consul in no order, and the entry
# then answers 500 although every pod is Ready. Idempotent: it returns at once when the entry serves; otherwise it
# restarts the Go services (not consul, which holds what they register) and waits for the journeys' reads again.
set -euo pipefail
NAMESPACE="${NAMESPACE:-hotel-reservation}"
CLUSTER="${KIND_CLUSTER:-${CLUSTER:-sdobench}}"
CTX="${KUBE_CONTEXT:-kind-$CLUSTER}"
GRACE="${SEED_GRACE:-20}"          # seconds a just-restarted app may take to serve before it counts as broken
POLLS="${SEED_POLLS:-60}"          # polls (2 s apart by default) for the app to serve after the restart
SLEEP="${SEED_POLL_SLEEP:-2}"
k() { kubectl --context "$CTX" -n "$NAMESPACE" "$@"; }
NODEIP=${SDOBENCH_ENTRY_HOST:-$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$CLUSTER-control-plane")}
NODEPORT=$(k get svc frontend -o jsonpath='{.spec.ports[0].nodePort}')
BASE="http://$NODEIP:$NODEPORT"

serving() {   # search (geo, rate, reservation, profile), recommendations and a login all answer as a healthy app does
  curl -s --max-time 5 "$BASE/hotels?inDate=2015-04-12&outDate=2015-04-20&lat=38.02&lon=-122.09" | grep FeatureCollection >/dev/null &&
    curl -s --max-time 5 "$BASE/recommendations?require=dis&lat=38.02&lon=-122.09" | grep FeatureCollection >/dev/null &&
    curl -s --max-time 5 "$BASE/user?username=Cornell_30&password=0000000000" | grep "Login successfully" >/dev/null
}

for d in $(k get deploy -o name); do k rollout status "$d" --timeout=300s >/dev/null; done

end=$(( $(date +%s) + GRACE ))
while :; do
  if serving; then echo "seed: the entry serves, nothing to do"; exit 0; fi
  [ "$(date +%s)" -ge "$end" ] && break
  sleep 1
done

echo "seed: the entry does not serve; restarting the services so that they register with consul again"
for d in $(k get deploy -o name | grep -v '/consul$' | grep -vE '/(mongodb|memcached|jaeger)'); do k rollout restart "$d" >/dev/null; done
for d in $(k get deploy -o name | grep -v '/consul$' | grep -vE '/(mongodb|memcached|jaeger)'); do k rollout status "$d" --timeout=300s >/dev/null; done
for _ in $(seq 1 "$POLLS"); do
  if serving; then echo "seed: done"; exit 0; fi
  sleep "$SLEEP"
done
echo "seed: the entry still does not serve" >&2
exit 1
