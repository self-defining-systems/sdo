#!/usr/bin/env bash
# Remove the GitLab release and its namespace (PVCs go with the namespace).
set -euo pipefail
NAMESPACE="${NAMESPACE:-gitlab}"
CTX="${KUBE_CONTEXT:-kind-${KIND_CLUSTER:-${SDOBENCH_KIND_CLUSTER:-sdobench}}}"
helm --kube-context "$CTX" -n "$NAMESPACE" uninstall gitlab --no-hooks >/dev/null 2>&1 || true
kubectl --context "$CTX" delete namespace "$NAMESPACE" --ignore-not-found --wait=true --timeout=600s
