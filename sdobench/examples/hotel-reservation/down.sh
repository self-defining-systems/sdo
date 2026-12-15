#!/usr/bin/env bash
set -euo pipefail
export PATH=$HOME/.local/go/bin:$HOME/.local/bin:$PATH
NAMESPACE="${NAMESPACE:-hotel-reservation}"
CTX="${KUBE_CONTEXT:-kind-${KIND_CLUSTER:-sdobench}}"
kubectl --context "$CTX" delete ns "$NAMESPACE" --ignore-not-found --wait=true --timeout=300s
