#!/usr/bin/env bash
set -euo pipefail
NAMESPACE="${NAMESPACE:-train-ticket}"
CTX=(); [ -n "${KUBE_CONTEXT:-}" ] && CTX=(--context "$KUBE_CONTEXT")
kubectl "${CTX[@]}" delete namespace "$NAMESPACE" --ignore-not-found --wait=true --timeout=300s
