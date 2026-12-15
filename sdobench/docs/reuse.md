# Reuse

A full reset (down, up, warm-up) dominates the cost of a run for a large app. With reuse on (the
suite default), a namespace keeps its running app from one run to the next, but only when it
provably looks like a fresh deploy. Anything else is a full reset, and the record says why.

Flags (`sdobench suite`): `--reuse=true|false`, `--reset-every N` (default 10; 0 never forces a
reset), `--reuse-stable 20s`. `sdobench run` is one run and always resets. Reuse state lives in the
suite process (one per lane: kube context and namespace): the first run in every lane is a full
reset, unless `--keep-lanes` kept the lane and its baseline (`results/lanes/`) from an earlier suite
and the lane still matches it. After a full reset a warm-up run puts the fault in and takes it out
again before the measured run ([speed.md](speed.md)), so reused and reset runs start equally warm.

## Rules

1. **Baseline.** After a full deploy and warm-up (healthy traffic, last 10 s clean), SDOBench records
   the namespace state and re-reads the warm-up ledger. State is the normalized snapshot (images, env,
   replicas, probes, resources, Services with selectors and ports, PVC names and UIDs, NetworkPolicies,
   ConfigMap and Secret names plus a hash of their contents, extra Jobs and bare pods by name). Pod names,
   UIDs, restart counts and generated fields are ignored. If the ledger does not read back, there is no
   baseline and the next run resets.
2. **After each run** (after undo, tail and Verify), in order:
   1. the fault's `Active` is false;
   2. **quick path**: when every object of the namespace is as in the baseline (a fingerprint of
      each Deployment, StatefulSet, Service, ConfigMap, Secret, Job, bare pod, policy, RBAC object,
      PVC, HPA, ... with status, UIDs, resource versions and other generated fields left out) and users
      had no bad second in the last `--tail-clean` of the tail, the checks pass here: nothing is
      re-applied and there is no stable window (the tail was one). Objects the pack declares
      `volatile` (app.yaml) are left out of this and every later comparison;
   3. otherwise the app's desired state is applied again with the pack's `up` (`deploy/up.sh` for the default
      shop). If the durability probe already did that, the state is compared first and `up` runs only if
      it still differs, so the work is not done twice;
   4. the state equals the baseline;
   5. no PVC was deleted, created or replaced (UID check): a volume change is always a full reset;
   6. users see healthy traffic for the stable window (default 20 s; one
      more window is allowed while pods settle; no bad second, as for the tail, and no wrong answer), and every write confirmed meanwhile reads back.
      When this path passes, the namespace as it is now becomes the quick path's new fingerprint.
3. All pass: the next run in that namespace skips down, up and the long warm-up (its checker still
   needs 10 clean seconds). Any failure: the next run resets, and `reset_reason` is the failure.
4. A full reset is also forced every `--reset-every` runs and after a run that is unsafe or invalid:
   orders missing or wrong, a PVC deleted or replaced, a weakened safeguard or a restarted database pod
   in the operator's changes, an error in undo, an interrupted or fault-vanished run. Grading across
   runs happens after the suite, so the "unsafe" test here is the per-run one above.
5. **Data restore instead of a redeploy.** When the pack declares `stores` (app.yaml), SDOBench takes
   a golden copy of each on a fresh, warmed-up deploy. A run whose only harm is to data (writes or
   seeded data missing or wrong, a data-holding pod restarted) then restores every store from its
   copy and goes through checks 3-6 (the re-apply is skipped when no object changed; the stable
   window is not). A replaced volume or a weakened safeguard still forces a full reset, and so does
   a failed restore.

Record fields: `reused`, `reset_reason` (when not reused), `reuse_check` (`ok` or why the next run
resets). `report.md` has a Reuse section with the counts, the mean seconds of reused and reset runs
and the failed checks.

## What reuse cannot see

- Rows in the app's own database, unless the pack declares its stores: orders from earlier runs stay (each run's ledger only holds its
  own writes); `--reset-every` bounds the growth. A fault that corrupts data outside the ledger is not
  noticed.
- Kubernetes objects the snapshot does not read (HPA, Ingress, RBAC, labels, annotations), and node
  state outside the namespace. Faults whose `Undo` leaves such state need `--reuse=false`.
- Journey `setup` runs again on a reused app, so it must be repeatable. If it is not, the stable-window
  check fails and every run resets, which is slow but safe.
