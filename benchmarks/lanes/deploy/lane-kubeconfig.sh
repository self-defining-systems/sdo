#!/usr/bin/env bash
# Write a kubeconfig that can do everything inside one namespace and nothing outside it,
# for an operator that runs one app copy (lane). Idempotent.
#
#   deploy/lane-kubeconfig.sh CONTEXT NAMESPACE OUT [DURATION]   # DURATION default 168h
#
# Namespace-scoped: a ServiceAccount sdobench-operator, bound in the namespace (RoleBinding) to
# the built-in "admin" ClusterRole. Nothing cluster-scoped is created.
set -euo pipefail
CTX=${1:?usage: lane-kubeconfig.sh CONTEXT NAMESPACE OUT [DURATION]}
NS=${2:?}
OUT=${3:?}
DUR=${4:-168h}
k() { kubectl --context "$CTX" -n "$NS" "$@"; }
k get sa sdobench-operator >/dev/null 2>&1 || k create sa sdobench-operator >/dev/null
k get rolebinding sdobench-operator >/dev/null 2>&1 ||
  k create rolebinding sdobench-operator --clusterrole=admin --serviceaccount="$NS:sdobench-operator" >/dev/null
TOKEN=$(k create token sdobench-operator --duration="$DUR")
SERVER=$(kubectl config view --raw -o jsonpath="{.clusters[?(@.name==\"$CTX\")].cluster.server}")
CA=$(kubectl config view --raw -o jsonpath="{.clusters[?(@.name==\"$CTX\")].cluster.certificate-authority-data}")
umask 077
cat >"$OUT" <<YAML
apiVersion: v1
kind: Config
clusters:
- name: $CTX
  cluster: {server: "$SERVER", certificate-authority-data: "$CA"}
users:
- name: sdobench-operator@$NS
  user: {token: "$TOKEN"}
contexts:
- name: $CTX-$NS
  context: {cluster: $CTX, user: sdobench-operator@$NS, namespace: $NS}
current-context: $CTX-$NS
YAML
echo "$OUT"
