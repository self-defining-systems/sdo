# deploy

Kubernetes manifests and scripts for the shop on a local kind cluster `sdobench`
(1 control-plane + 2 workers; host ports 127.0.0.1:30080-30089 map to the same NodePorts).
Requires `kind`, `docker`, `kubectl`. Context is `kind-sdobench`.

```bash
deploy/cluster-up.sh          # create the cluster (idempotent)
deploy/build.sh               # build sdobench/shop:<content hash> and load it into kind
deploy/up.sh shop 30080       # deploy a copy into namespace "shop", api on 127.0.0.1:30080
deploy/up.sh shop2 30081      # more copies side by side, one NodePort (30080..30089) each
deploy/down.sh shop2          # delete a namespace
deploy/cluster-down.sh        # delete the cluster
```

`k8s/*.yaml` are plain manifests; `up.sh` substitutes `__NAMESPACE__`, `__NODEPORT__` and `__IMAGE__`
(`sdobench/shop:` plus a hash of `app/shop`, see `lib.sh`; rerun `build.sh` after changing the app).
Bad builds (the `build-and-deploy-patched-image` action, with a diff from `examples/shop/faults/`) get
the same kind of tag, a hash of the patched source, so an image tag does not tell a bad build from a good one.
Each namespace gets Postgres (StatefulSet, 1Gi PVC, synthetic password in a Secret), Redis,
api x2 and worker x1, labelled `app=postgres|redis|api|worker`. Re-run `build.sh` and then
`kubectl -n NS rollout restart deploy/api deploy/worker` after code changes.

## Audit log

The API server writes audit events (JSON lines) inside the control-plane node at
`/var/log/kubernetes/audit.log`: `docker exec sdobench-control-plane tail /var/log/kubernetes/audit.log`.
Policy is `audit-policy.yaml`: Metadata for most requests, RequestResponse for writes in namespaces
`shop`, `shop1`..`shop9`; leases, events, node reads and health probes are dropped.
`kind.yaml` uses a relative path for the policy, so create the cluster via `cluster-up.sh`
(it runs from `deploy/`).

## Lane limits

`kind-lane.sh` gives a lane's nodes their own cores and memory when the bench sets `SDOBENCH_LANE_CPUSET`, `SDOBENCH_LANE_MEMORY` and
`SDOBENCH_LANE_SLICE` (docs/bench.md, "Lane limits"): `lane-docker-shim/docker` adds them to the `docker run` of `kind create`,
`lane-limits.sh apply NAME` sets them on an existing lane's nodes, and `host/` is the optional root helper that reserves the cores
while a measured run is active (its README says how a human installs it).

## Lane providers

`kind-lane.sh` makes a lane as a kind cluster. `vcluster-lane.sh` makes it as a virtual cluster on a shared host cluster
(`up NAME KUBECONFIG`, `down NAME`, `evidence-pull ...`), `shared-registry.sh` is that cluster's image registry; see
docs/bench.md, "Lane providers".
