#!/usr/bin/env bash
# Create the kind cluster "sdobench" (idempotent). An existing cluster is brought to the
# repo's settings where that can be done in place: maxPods 250 on every node.
set -euo pipefail
cd "$(dirname "$0")"
NAME=${KIND_CLUSTER:-sdobench}
CTX=kind-$NAME
if kind get clusters 2>/dev/null | grep -x "$NAME" >/dev/null; then
  echo "kind cluster $NAME already exists"
else
  kind create cluster --name "$NAME" --config kind.yaml --wait 120s
fi
# A cluster made before kind.yaml raised maxPods has the kubelet default of 110: raise it in
# place (a kubelet restart keeps the running pods).
for n in $(kind get nodes --name "$NAME"); do
  if ! docker exec "$n" grep -qx 'maxPods: 250' /var/lib/kubelet/config.yaml; then
    docker exec "$n" sh -c 'sed -i "/^maxPods:/d" /var/lib/kubelet/config.yaml && echo "maxPods: 250" >> /var/lib/kubelet/config.yaml && systemctl restart kubelet'
    echo "node $n: maxPods set to 250, kubelet restarted"
  fi
done
for i in $(seq 1 60); do
  [ "$(kubectl --context "$CTX" get nodes -o jsonpath='{range .items[*]}{.status.allocatable.pods}{" "}{end}' | tr ' ' '\n' | grep -cvx '250\|')" = 0 ] && break
  sleep 2
done
kubectl --context "$CTX" wait --for=condition=Ready nodes --all --timeout=120s
kubectl --context "$CTX" get nodes
