#!/usr/bin/env bash
# Usage: up.sh NAMESPACE NODEPORT   (NODEPORT in 30080..30089, or auto: Kubernetes picks one)
# Renders deploy/k8s/*.yaml (substituting __NAMESPACE__ and __NODEPORT__) and applies it.
# Ports 30080..30089 are mapped to localhost by deploy/kind.yaml; an auto port is
# reached on the node IP (the app pack path does that).
set -euo pipefail
NS=${1:?usage: up.sh NAMESPACE NODEPORT}
PORT=${2:?usage: up.sh NAMESPACE NODEPORT}
if ! [[ $PORT =~ ^3008[0-9]$ || $PORT == auto ]]; then echo "NODEPORT must be 30080..30089 or auto" >&2; exit 2; fi
PORTSUB="s/__NODEPORT__/$PORT/g"
[[ $PORT == auto ]] && PORTSUB='s/, nodePort: __NODEPORT__//g'

HERE=$(cd "$(dirname "$0")" && pwd)
source "$HERE/lib.sh"
IMG=sdobench/shop:$(tree_hash "$HERE/../app/shop")
docker image inspect "$IMG" >/dev/null 2>&1 || { echo "image $IMG not built: run deploy/build.sh" >&2; exit 1; }
cd "$HERE/k8s"
K="kubectl --context ${KUBE_CONTEXT:-kind-sdobench}"
for f in namespace postgres redis api worker; do cat "$f.yaml"; echo '---'; done |
  sed -e "s/__NAMESPACE__/$NS/g" -e "$PORTSUB" -e "s#__IMAGE__#$IMG#g" | $K apply -f -
for d in statefulset/postgres deployment/redis deployment/api deployment/worker; do
  $K -n "$NS" rollout status "$d" --timeout=240s
done
echo "shop up: namespace=$NS http://127.0.0.1:$PORT"
