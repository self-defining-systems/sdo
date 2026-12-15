#!/usr/bin/env bash
# Deploys the shop into $NAMESPACE with deploy/up.sh. The NodePort follows the namespace:
# "shop" -> 30080, "shopK" -> 30080+K (K = 1..9), any other namespace -> a port Kubernetes
# picks (reached on the node IP). Set NODEPORT to override.
set -euo pipefail
NS=${NAMESPACE:?NAMESPACE is required}
HERE=$(cd "$(dirname "$0")" && pwd)
if [[ -z ${NODEPORT:-} ]]; then
  case $NS in
    shop) NODEPORT=30080 ;;
    shop[1-9]) NODEPORT=$((30080 + ${NS#shop})) ;;
    *) NODEPORT=auto ;;
  esac
fi
exec "$HERE/../../deploy/up.sh" "$NS" "$NODEPORT"
