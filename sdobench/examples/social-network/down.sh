#!/usr/bin/env bash
set -euo pipefail
NAMESPACE="${NAMESPACE:-social-network}"
CTX="${KUBE_CONTEXT:-kind-sdobench}"
kubectl --context "$CTX" delete namespace "$NAMESPACE" --ignore-not-found --wait=true --timeout=300s
