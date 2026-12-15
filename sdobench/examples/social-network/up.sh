#!/usr/bin/env bash
# Deploy DeathStarBench socialNetwork (Helm chart in ./chart, source overlay applied) into $NAMESPACE,
# expose nginx-thrift as NodePort, wait Ready, seed users + follow graph + a few posts.
set -euo pipefail
cd "$(dirname "$0")"
export PATH=$HOME/.local/go/bin:$HOME/.local/bin:$PATH
NAMESPACE="${NAMESPACE:-social-network}"
CLUSTER="${KIND_CLUSTER:-${CLUSTER:-sdobench}}"
CTX="${KUBE_CONTEXT:-kind-$CLUSTER}"
USERS="${USERS:-60}"
FOLLOWS="${FOLLOWS:-8}"      # follows per user
POSTS="${POSTS:-3}"          # seed posts per user
TAG=sdobench
export USERS FOLLOWS POSTS
k() { kubectl --context "$CTX" -n "$NAMESPACE" "$@"; }
t0=$(date +%s)

# --- images (images.sh): local <repo>:sdobench, else pulled upstream, loaded into kind ---
./images.sh

# --- deploy ---
kubectl --context "$CTX" get ns "$NAMESPACE" >/dev/null 2>&1 || kubectl --context "$CTX" create ns "$NAMESPACE"
SETS=()
for s in compose-post home-timeline media post-storage social-graph text unique-id url-shorten user-mention user user-timeline; do
  SETS+=(--set "$s-service.container.imageVersion=$TAG")
done
SETS+=(--set "nginx-thrift.container.imageVersion=$TAG" --set "media-frontend.container.imageVersion=$TAG")
helm --kube-context "$CTX" upgrade --install social ./chart -f values-sdobench.yaml -n "$NAMESPACE" "${SETS[@]}" --wait --timeout 8m
for d in $(k get deploy -o name); do k rollout status "$d" --timeout=300s; done

# SDOBENCH_ENTRY_HOST: the lane's entry address when its cluster is not a kind cluster (provider vcluster)
NODEIP=${SDOBENCH_ENTRY_HOST:-$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$CLUSTER-control-plane")}
NODEPORT=$(k get svc nginx-thrift -o jsonpath='{.spec.ports[0].nodePort}')
BASE="http://$NODEIP:$NODEPORT"
echo "bring-up (deploy) took $(( $(date +%s) - t0 ))s; entry $BASE"

# wait for the frontend to answer through thrift (user-service must be reachable)
for i in $(seq 1 60); do
  c=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$BASE/wrk2-api/user-timeline/read?user_id=1&start=0&stop=1" || true)
  [ "$c" = 200 ] && break; sleep 2
done

# --- seed: seed.sh (idempotent) ---
./seed.sh
echo "up complete in $(( $(date +%s) - t0 ))s"
