#!/usr/bin/env bash
# Remove astronomy-shop from $NAMESPACE and wait.
set -euo pipefail
NAMESPACE="${NAMESPACE:-astronomy-shop}"
CTX="${KUBE_CONTEXT:-kind-${KIND_CLUSTER:-sdobench}}"
kubectl --context "$CTX" delete ns "$NAMESPACE" --ignore-not-found --wait=true --timeout=300s
