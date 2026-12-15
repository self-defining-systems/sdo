#!/usr/bin/env bash
# Deploys Train Ticket (46 upstream codewisdom/* images + single-instance mysql/nacos/rabbitmq).
set -euo pipefail
cd "$(dirname "$0")"
NAMESPACE="${NAMESPACE:-train-ticket}"
CTX=(); [ -n "${KUBE_CONTEXT:-}" ] && CTX=(--context "$KUBE_CONTEXT")
k() { kubectl "${CTX[@]}" -n "$NAMESPACE" "$@"; }
t0=$(date +%s); log() { echo "[up +$(( $(date +%s) - t0 ))s] $*"; }

kubectl "${CTX[@]}" get ns "$NAMESPACE" >/dev/null 2>&1 || kubectl "${CTX[@]}" create ns "$NAMESPACE"

log "infrastructure (mysql, nacos, rabbitmq)"
k apply -f manifests/infra.yaml
k rollout status statefulset/tsdb-mysql --timeout=300s
k rollout status deployment/nacos deployment/rabbitmq --timeout=300s 2>/dev/null || { k rollout status deployment/nacos --timeout=300s; k rollout status deployment/rabbitmq --timeout=300s; }

log "services (staged: core first, then batches of ${BATCH:-8})"
k apply -f manifests/secrets.yaml -f manifests/svc.yaml
# svc.yaml declares ts-ui-dashboard as NodePort with no nodePort: Kubernetes assigns it (parallel namespaces).
# First run: create the Deployments at 0 replicas and scale them up in stages, so 46 JVMs do not start at once
# (a JVM storm starves the probes on any host). Re-runs apply the manifest as-is (existing replicas are untouched).
if [ -z "$(k get deploy -o name 2>/dev/null | grep ts-auth-service || true)" ]; then
  sed 's/^  replicas: 1$/  replicas: 0/' manifests/deploy.yaml | k apply -f -
else
  k apply -f manifests/deploy.yaml
fi

wait_for() { for d in "$@"; do k scale "deploy/$d" --replicas=1 >/dev/null; done
  for d in "$@"; do k rollout status "deploy/$d" --timeout=600s >/dev/null || { diag; echo "deployment $d not ready" >&2; exit 1; }; done; }
diag() { echo "--- unready pods ---" >&2; k get pods --no-headers 2>/dev/null | awk '$2 !~ /^([0-9]+)\/\1$/ || $3 != "Running"' >&2 || true
  k get events --sort-by=.lastTimestamp 2>/dev/null | tail -n 15 >&2 || true; }

CORE="ts-auth-service ts-user-service ts-verification-code-service ts-config-service ts-station-service"
log "core services"
wait_for $CORE
REST=$(k get deploy -o name | sed 's#.*/##' | grep -v -x -e ts-ui-dashboard $(for c in $CORE; do printf -- '-e %s ' "$c"; done) | sort)
batch=(); for d in $REST ts-ui-dashboard; do
  batch+=("$d")
  if [ "${#batch[@]}" -ge "${BATCH:-8}" ]; then log "batch: ${batch[*]}"; wait_for "${batch[@]}"; batch=(); fi
done
[ "${#batch[@]}" -eq 0 ] || { log "batch: ${batch[*]}"; wait_for "${batch[@]}"; }
log "all pods Ready"

# Pods can be Ready (tcp probe) before registering in Nacos / seeding data: wait for the real API.
NODE_IP=${SDOBENCH_ENTRY_HOST:-$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "${KIND_CLUSTER:-sdobench}-control-plane")}   # SDOBENCH_ENTRY_HOST: a lane that is not a kind cluster
NODEPORT=$(k get svc ts-ui-dashboard -o jsonpath='{.spec.ports[0].nodePort}')
BASE="http://$NODE_IP:$NODEPORT"
deadline=$(( $(date +%s) + 900 ))
token=""
while [ -z "$token" ]; do
  [ "$(date +%s)" -lt "$deadline" ] || { diag; echo "login API never answered within 15 min" >&2; exit 1; }
  token=$(curl -s -m 10 -X POST "$BASE/api/v1/users/login" -H 'Content-Type: application/json' \
    -d '{"username":"fdse_microservice","password":"111111","verificationCode":"1234"}' \
    | python3 -c 'import sys,json
try: print(json.load(sys.stdin)["data"]["token"])
except Exception: pass' 2>/dev/null || true)
  [ -n "$token" ] || sleep 5
done
log "login works"
# travel query for a seeded route proves station/route/travel/basic/price/seat/... are registered
deadline=$(( $(date +%s) + 600 ))
while true; do
  out=$(curl -s -m 15 -X POST "$BASE/api/v1/travelservice/trips/left" -H "Authorization: Bearer $token" \
    -H 'Content-Type: application/json' \
    -d "{\"startPlace\":\"Shang Hai\",\"endPlace\":\"Su Zhou\",\"departureTime\":\"$(date -d '+3 days' +%F)\"}" || true)
  echo "$out" | grep '"status":1' >/dev/null && echo "$out" | grep 'tripId' >/dev/null && break
  [ "$(date +%s)" -lt "$deadline" ] || { diag; echo "trip query never answered within 10 min: $out" >&2; exit 1; }
  sleep 5
done
log "trip search works; ready at $BASE"
