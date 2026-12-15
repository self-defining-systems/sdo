#!/usr/bin/env bash
# Usage: down.sh NAMESPACE
set -euo pipefail
NS=${1:?usage: down.sh NAMESPACE}
kubectl --context "${KUBE_CONTEXT:-kind-sdobench}" delete namespace "$NS" --ignore-not-found --wait=true
