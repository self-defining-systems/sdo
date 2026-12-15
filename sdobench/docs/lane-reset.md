# Lane reset

A used lane goes back to the state it had when it was clean, in about the time the app needs to start, not the time
it needs to deploy and seed. Two verbs, both pack-agnostic (nothing here names an app):

```
sdobench app snapshot --pack DIR --namespace NS --dir GOLDEN   # once, on a clean, seeded app
sdobench app reset    --pack DIR --namespace NS --dir GOLDEN   # any number of times, after a run
```

The last stdout line is a JSON receipt (seconds per phase, objects and volumes compared, `match`). Exit 1 means the
reset did not end identical to the golden copy: the caller must rebuild the lane (nothing is half-trusted).

## What is saved

- **Objects.** The namespace's Deployments, StatefulSets, DaemonSets, Services, ConfigMaps, Secrets, CronJobs, Jobs,
  Ingresses, NetworkPolicies, HPAs, ServiceAccounts, Roles, RoleBindings, PodDisruptionBudgets and claims, normalized
  (identity, versions, status, controller annotations, owned objects, Helm release records and the pack's `volatile`
  objects left out) and hashed. `objects.json` holds them (Secret values too: mode 0600, keep it out of repositories).
- **Volumes.** Each claim becomes a tar file in the golden directory (`volumes/<claim>.tar`, mode 0600), written
  through a root helper pod that mounts the claim while the workloads that mount it are scaled to zero, plus a tree
  hash (file digests, modes, owners). Nothing stays in the namespace: a golden copy kept as extra claims showed up
  to an operator watching the namespace as unexplained drift. Streaming through `kubectl exec` works on any
  provider (kind and vcluster) and needs no copy-on-write filesystem; the hosts' ext4 has none and the volumes are
  small (about 200 MB for GitLab).

## What a reset does

1. Scale the workloads that mount a volume to zero and wait until no pod does.
2. Empty each volume and unpack its golden tar; compare the tree hash with the recorded one **before** anything
   starts. A difference fails the reset.
3. Diff the live objects against the golden ones: create what is gone, replace what differs (`replace --force`
   when the API refuses an in-place replace), delete what is extra. Deleted volume claims and Jobs cannot be
   recreated in place and fail the reset.
4. Wait until every workload has its replicas ready and updated, then until no pod was added, removed or restarted
   for a stable window (30 s): a restarted database makes its clients restart and flap for a while.
5. Fingerprint the objects again and compare every hash with the golden copy. A difference fails the reset.

Measured on the GitLab hard pack (kind, one worker): snapshot 44 s once; reset 103 s after env, ConfigMap, Service,
replica and database changes (12 s scale-down, 9 s copy, 1 s objects, 80 s for GitLab to become ready).
