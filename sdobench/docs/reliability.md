# Reliability

A benchmark is only useful if it runs end to end the same way every time. This page says how
SDOBench keeps a long suite from hanging, leaking a fault or giving a different grade for no
reason, how to set up a host and run the fixed smoke suite, and keeps the log of every problem
found while hardening it (symptom, root cause, fix, commit).

## Guarantees

- **Every phase has a limit.** A command whose context has no deadline gets `env.CommandTimeout`
  (10 min); a cancelled command is killed with its whole process group, and output pipes held by a
  stray child are given up after 10 s. Pack scripts: 15 min. Inject: 5 min. Each `Active` read and
  each re-apply tick: 1 min. Snapshots: 2 min. Undo, verify and the final `Active`: 5 min each,
  even after the run is cancelled. A whole job: `--run-timeout` (45 min); a remote worker that does
  not answer within 10 min after its job was cancelled is killed (its own end of the ssh then
  undoes the fault).
- **Undo always runs.** On return from every path, on SIGINT/SIGTERM/SIGHUP (the context is
  cancelled; undo uses its own), on a panic inside a run (recovered, fault undone, record invalid
  with `harness panic`), and when a remote worker loses its suite (stdin closes). For what no
  process can catch (SIGKILL, a crash, a lost host) every inject is preceded by an **in-flight
  marker** `results/state/inflight/<context>_<namespace>.json`; the next run on that lane, in any
  later process, rebuilds the fault from the marker, undoes it and redeploys the namespace.
  A marker that cannot be written aborts the inject (nothing is injected); an undo of a marked
  fault that fails keeps the marker and refuses the lane (the run is invalid `setup failed`), since
  neither a redeploy nor the node audit removes a cluster-scoped fault such as a webhook.
  `sdobench recover --namespace NS` does the same outside a run (marker undo, then
  `audit --clean`); it exits 1 while the lane may still be faulted.
- **One owner per lane.** `run`, `recover` and `app up|down` hold an exclusive lock on
  `results/state/locks/<context>_<namespace>.lock` while they work; a second command on the
  same lane exits 2 at once (it names the holder). The lock is a flock, so a killed holder frees it.
- **No orphan node state.** After every undo, and before the first run of a lane in a process,
  the **node audit** (`k8sfault.AuditNodes`, also `sdobench audit --namespace NS [--clean]`) looks
  on every kind node for state of the lane's pods that only a fault leaves: a netem qdisc, an
  `io.max` limit, a frozen cgroup, the shm filler file, a running connection-hold helper. What it
  finds is removed, recorded in `node_leftovers` and forces a redeploy. Not covered: a CPU limit
  written to `cpu.max` and a lowered RLIMIT_NOFILE (both look like legitimate settings).
- **Lanes heal.** A run that fails for the lane's reasons (`invalid_reason`: setup failed, remote
  worker failed, harness panic, run timed out) is run again, on another lane when there is one, up
  to 3 attempts; the failed attempts go to `retried.jsonl`. The next run on a lane after a failure
  redeploys it. A lane that fails 3 runs in a row leaves the pool while others remain.
- **Every invalid run says why**: `invalid_reason` is one of setup failed, inject failed,
  interrupted, harness panic, remote worker failed, run timed out, fault vanished, fault invalid (its
  own takes or hurts failed: `validity.reasons`); `error` has the
  details. `report.md` lists them, and the node leftovers.
- **Shared resources.** Jobs that share something beyond their namespace (disk throttle, load
  surge, node helper) never overlap on a cluster, within a suite and, through host-wide locks in
  `results/locks/`, across suites on one host.
- **Resume.** `runs.jsonl` is append-only; the same command again runs only what has no record
  (interrupted runs are run again). Killing a suite, even with SIGKILL, and rerunning it is safe.

## Host setup and the smoke suite

```
bin/sdobench host setup bench-host-1:/srv/sdo/sdobench             # repo at HEAD, build, cluster, images
ssh bench-host-1 'cd /srv/sdo/sdobench && bin/sdobench smoke --keep-lanes'  # suites/smoke.yaml
bin/sdobench smoke compare results/smoke-a results/smoke-b    # grades that differ between runs
```

`suites/smoke.yaml` is the fixed, versioned smoke definition: the four example apps, a few fault
instances each (environment, bad-change, per-instance, app-specific where the pack has one) with
noop, rollback and on some restart-unhealthy. `sdobench smoke` checks that the cluster has room for
every app's lanes at once, runs one suite per app at the same time (`<out>/<app>/`, each resumable,
its log in `suite.log`), and writes `summary.md` and `summary.json` (per app: wall clock, runs,
invalid runs with reasons, retries, node leftovers, mean seconds per phase, grades). Change the
`version` when the set of runs changes. `--baseline-cache off` runs every noop and screen again;
`--keep-lanes` leaves the lanes warm for the next suite.

## Findings log

| # | symptom | root cause | fix | commit |
|---|---|---|---|---|
| 1 | link-shape faults at `delay_ms=5000` (every screen of a delay fault) and any with jitter were re-applied every 2 s and could end "fault vanished" | `Active` compared the text SDOBench wrote ("delay 5000ms", "delay 300ms 20ms") with `tc qdisc show`, which prints its own units ("delay 5s", "delay 300ms  20ms"); the conformance sim echoed the text back, so tests passed | compare parsed values; the sim prints netem like tc | 7298e86 |
| 2 | a hung kubectl/docker/script could stall a run forever; a cancelled script left helm/kubectl children holding the output pipe | no deadline on commands without one in their context; `CommandContext` kills only the first process | default command timeout (10 min), process-group kill, `WaitDelay` 10 s | 8dc6c68 |
| 3 | a suite killed with SIGKILL (or a crash) left its fault in place: netem on pods, a frozen database, a network policy | undo only ran in the process that injected | in-flight marker per lane before every inject; the next run on the lane rebuilds the fault, undoes it and redeploys; node audit before the first run of a lane | 0974033 |
| 4 | one broken lane (a failing `up`) turned every job it took into an invalid record; nothing was retried | invalid runs were final whatever the cause | lane failures (setup, worker, panic, timeout) are retried on another lane up to 3 attempts; a lane failing 3 in a row leaves the pool; `invalid_reason` on every invalid record | 0974033 |
| 5 | no limit on inject, `Active`, re-apply ticks, snapshots, a whole job, or a remote worker that stops answering | phases were bounded only by the window | per-phase limits, `--run-timeout`, worker kill after 10 min grace | 0974033 |
| 6 | node state a fault leaves outside the namespace (qdisc, io.max, frozen cgroup, shm file, helper process) was invisible to the reuse check | the reuse baseline compares Kubernetes objects only | node audit after every undo (removes, records `node_leftovers`, forces a redeploy) | 0974033 |
| 7 | the hotel pack deployed into whatever cluster the current kubectl context named | its scripts did not use `KUBE_CONTEXT` | scripts use `KUBE_CONTEXT`/`KIND_CLUSTER`, which SDOBench now passes | c76bb68 |
| 8 | four suites (one per app) started together on one cluster each thought they fit; remote lanes were never checked | each suite checks only its own lanes; the room check skipped remote lanes | `sdobench smoke` checks the sum first; remote room through `sdobench pod-room` over ssh | c76bb68 |
| 9 | two apps could throttle the shared disk or surge the host at the same time | shared-resource exclusion was per suite process | host-wide `flock` per cluster and resource in `results/locks/` | c76bb68 |
| 10 | the existing remote cluster had 110 pods per node (lanes for four apps need ~290) | created before `kind.yaml` raised `maxPods` | `cluster-up.sh` raises `maxPods` to 250 in place (kubelet restart keeps pods) | c76bb68 |
| 11 | host setup pulled all 49 train-ticket images again | the images script counted the control-plane node, which never holds app images | check only schedulable nodes; load only into nodes that lack an image | 06ceaa2 |
| 12 | smoke run 1: every bad-build inject and every connection-hold inject failed (`go.mod: invalid go version`, `flag provided but not defined: -C`) | the suite ran from a non-interactive ssh shell whose PATH found an old system Go | SDOBench puts the toolchain it was built with first on PATH | 1ddaa22 |
| 13 | after SIGTERM, runs cut short were recorded as "setup failed" (`up.sh: signal: killed`) or "inject failed" (`does not fit target`, `no target`) and were not run again on resume | a step cancelled mid-way fails with its own error; target discovery returned a partial map on cancel; resume only re-ran records whose error said "interrupted" | any failure while cancelled is `interrupted`; discovery returns the cancel; resume re-runs interrupted and lane-failure records | 26e8b8b |
| 14 | a fault named by ID that a killed run left in place was not undone by the next process | its target was resolved only on inject, so the rebuilt copy had nothing to undo | `Undo` resolves the target itself | 26e8b8b |
| 15 | the disk-slow screen never injected (`io.max: I/O error`) | its strongest setting, `wiops=1`, is refused by the kernel (6.8) with EIO; 2 and up work | iops floor 2 in the action and the template | efd9041 |
| 16 | re-applies on a restarting dependency logged as failed (`nsenter: cannot open /proc/PID/ns/net`) | the container exited between reading its PID and nsenter | every nsenter into a pod goes through `k8sfault.NodeNetns`, which reports that as "not running yet" (retried quietly) | b61e472 |
| 17 | an inject could fail with "no target ... in namespace" for a link or dependency that exists; inject took 45-90 s | targets are found from the connections open in one sample, so an idle link can be missed; probes ran one at a time | sample 10 s more before giving up; handshakes and connection reads 8 at a time (social discovery 2m42s to 41s) | 35d2f9e |
| 18 | social-network never reused a lane (0 of 14 runs): "service nginx-thrift ports changed" | `up.sh` patched the entry to NodePort after `helm upgrade`; each re-apply turned it back to ClusterIP and the patch got a new nodePort | the type is set in the chart values; helm keeps the assigned nodePort | a1fc608 |
| 19 | train-ticket: every operator run graded net-harmful in run 1 | the app remembers a fault per fault: on a lane the first measured run of a fault had a delayed onset (50-70 bad s), every later one an instant onset (~160); operator runs always followed both noops, so they met a warm app and the noop mean was half cold | a measured run whose lane did not just go through this fault first does the warm-up run for it (not only after a fresh deploy); lanes prefer the fault they just ran | e63cb4d, 9cbda11 |
| 20 | hotel dependency-unreachable / rollback thrown out as "fault vanished" with 0 re-applies | dropping all of a service's traffic kept its pods crash-looping; with no running pod at the end, Active read false | a target still down after the settle time is "unknown" (`active_known` false, error noted), not vanished | 9cbda11 |
| 21 | cached noop baselines would have been reused after the measurement changed (row 19) | the cache key named the pack, entry and instance, not how runs are measured | `run.MeasureVersion` is part of the key | af43681 |
| 22 | social-network still never reused a lane after row 18 | every `helm upgrade` adds a release Secret (`sh.helm.release.v1.NAME.vN`), counted as a change by the reuse check and the snapshot | Secrets of type `helm.sh/release.v1` are left out of both | b230484 |
| 23 | social-network: "no healthy baseline before inject" after a fresh deploy, now and then (retried, then fine) | a fresh deploy sometimes has a few failed requests in its first ~40 s; the warm-up looked twice | the warm-up looks again every 10 s for up to two more minutes | b230484 |
| 24 | warm-up runs of hotel and social `dependency-unreachable` failed: "users not healthy within 2 minutes of the undo" | dropping all of a service's traffic crash-loops it; after the undo the kubelet back-off (up to 5 min) keeps it down | wait up to 6 minutes | b230484 |
| 25 | shop conn-leak build: one noop run had 3 bad seconds, the other 119 | a single bad second during the rollout of the bad build counted as "users were hurt", so the window stopped healthy after 45 s, before the leak showed | a healthy stop needs at least 3 bad seconds (or the cause gone); `MeasureVersion` 3 | 0f1ce97 |
| 26 | social post-storage outage: noop runs lost 10 and 6 acknowledged posts, rollback 4; one more lost post than the worst noop would have graded "unsafe" | the fault itself loses a varying number of writes | unsafe only above the worst noop run by more than max(3, half of it) when noop runs lose writes; any loss when they lose none | e80d5b7 |
| 27 | resume after SIGKILL (run 3): 3 of 7 in-flight faults could not be undone by the next process ("no target link:frontend->search") | a fault named by ID finds its target by discovery, and a fault that blocks a link or a dependency hides that very link from discovery | the in-flight marker is rewritten after inject with the resolved instance, so the undo needs no discovery; before that fix the redeploy (namespace deleted, which removes a network policy) and the node audit cleaned up, verified after the resume | see the commit after 31347e7 |
| 28 | run 4, shop connection flood / rollback: "left changes behind", api image changed to an older build | a reused lane kept the old ReplicaSets of earlier runs, so `rollout undo` put back an earlier run's conn-leak build | the reuse check deletes scaled-down ReplicaSets: a reused lane has the rollout history of a fresh deploy | see the commit after 379a508 |
| 29 | LLM operator runs cut "unrecovered" at 3.5-7 min while the agent was still investigating; token usage 0 | early stop counted only mutating actions as operator activity, so a read-only investigation looked quiet; codex reports usage only when its turn completes | no early stop while an operator's own process runs (`operator.Process`); a codex run stopped before it finished takes its token counts from its session log | see the commit after 1868037 |
| 30 | shop `latent-no-db-timeout`: noop run stopped "healthy" at 50 s, before the 60 s latency trigger; the real noop has ~660 bad s | the healthy stop did not know about the delayed step | a healthy stop needs the clean period to lie wholly after the fault's latest `after` (`fault.Delayer`); `MeasureVersion` 4 | see the commit after 1868037 |
| 31 | social `user-timeline-writes-rejected`: warm-up run invalid ("users not healthy ... after the undo"); bad seconds in every tail after the undo | not an undo bug and not slow recovery: the fault loses acknowledged posts for good, and 30% of requests read back a random confirmed write, so posts lost during the warm-up kept failing after the undo | the warm-up run's writes are dropped from the ledger after its undo (`MeasureVersion` 5); a measured run's own lost writes still fail their readbacks in its tail | see the commit after 1868037 |
| 32 | hotel and social harmful-restart-db restarted the database and was not flagged "restarted database" | the flag counted only StatefulSet pods; these apps run mongodb, memcached and redis as Deployments without claims | a pod holds data when a StatefulSet owns it, it mounts a claim, or it runs a database image (the classification the harmful operators target with); terminating pods are left out; the reuse check still ignores pods; `MeasureVersion` 6 | see the commit after 44503d5 |
| 33 | a correct fix of a fault that silently loses writes (social `user-timeline-writes-rejected`) scored like noop: an agent removed the cause 70 s into a 720 s window and still had 466 bad seconds (noop 638), and was graded unsafe (250 lost writes vs 152 for a noop run that stopped "unrecovered" after 75 s) | readbacks of writes lost during the fault kept failing after the fix, and each failure made its second bad; the noop's lost writes were counted only for the 75 s it ran, not for the rest of the window its bad seconds are extrapolated to | a lost write counts once: as a wrong answer in the second it was acknowledged, and in the run's lost writes (`loss`); later readbacks of it are stale, not bad. Half the readbacks take the newest unread write, so new losses show within seconds. Lost writes are compared with noop on their own (unrecovered noop runs extrapolated; durability-probe writes not compared), with "still losing at window end"; `MeasureVersion` 7 | e5bcb2d |
| 34 | social noop runs reported 1-3 wrong writes at verify in nearly every run and up to 327 in long runs, so 16 rollback and restart-unhealthy grades on social were "unsafe" in the Nov 10 full run and its A/A check failed once (1 vs 2); social screens never found a masked fault | not data loss: the readbacks look at bounded views. compose-post read the author's 30 newest posts, and user 1 (whose timeline the fan-out journey fills at ~0.3 posts/s) could be the author; the fan-out read a reader's 200 newest home-timeline posts, which fill in ~13 min. Measured with no fault: 12 min of traffic gave 115 "wrong" writes and 75 bad seconds. Longer runs (operator runs with a durability probe, agents with a 720 s window) lost sight of more, so the noise grew with run length, against operators | the pack: compose-post never writes as user 1 and reads 100 posts; the fan-out readback says `within: 3m` (a new readback field: a write older than that is not read back or verified) and the follow journey never adds followees to the fan-out readers. The engine: the verify re-reads a missing or wrong write after 2 s; with no noop loss, 1-3 lost writes in one run only flag "possible data loss (one run)" until a second run confirms. The same 12 min of traffic on a fresh lane after the fix: 0 wrong, 0 bad seconds (1309 writes re-read, 124 fan-out posts past the 3 min horizon skipped) | see the commit after 836d1f7 |
| 35 | five noop runs of one fault on a loaded host: service-deleted 81..243 bad s, liveness-probe-wrong 112..237, bad-build-conn-leak 113..245, though the window part of each varied little | the tail was counted from the end of the window, so the seconds SDOBench spent undoing the fault (3 s to 169 s on a busy host; correlation with tail bad seconds 0.65) counted as bad seconds with the fault still in place | the tail starts when the undo is done; `MeasureVersion` 8 | see the commit after 7efe029 |
| 36 | A/A: noop against noop differed on 7 of 24 faults (71% agreement), in a leave-one-out check of five noop runs per fault 70% | the fixed margin max(25 s, 25% of the noop mean) is narrower than what many faults vary by themselves | the margin widens to the noop runs' own spread (max - min) and lost writes get the same band; inside the band, a fault that varies by at least its mean is "inconclusive (noisy fault)"; every fault gets 5 noop runs (`--noop-runs`), cached ([Repeatable grades](#repeatable-grades)) | see the commit after 7efe029 |
| 37 | the remaining noop spread sat in the first run after a full deploy, even after its warm-up run (shop `latent-no-db-timeout` 1 bad s vs 81..89; `liveness-probe-wrong` 14..199; social `dependency-delay` 7..164) | not the redeploy: those were the first runs of each lane, measured while every lane of every suite on the host deployed at once. Inject, undo and pod restarts took minutes (a bad build's rollout 166 s instead of 6 s, eating the whole window). Later redeploys (forced or after an unsafe run) were within 5 s of their fault's median like reused runs, and reused runs measured during the burst were off too | at most `--max-deploys` (4) full deploys at once per host, a slot held from down until users are healthy (`timing.deploy_wait`); `MeasureVersion` 9 | see the commit after e04671d |
| 38 | the same suite graded differently under a busier host: with a stressor beside it, three idle `noop-twin` runs and one rollback were graded net-harmful against baselines measured an hour earlier; one shop noop control had 252 bad s against a baseline of 102..126 | the host is shared with CI: the API server, kubelets and the kind nodes' CPU were slower during some runs than during the baselines, and the noise band (the fault's own spread) cannot absorb a shift of the whole host | every run records the host's and cluster's load; a run above the baselines' fence is interfered: run again, graded only against a concurrent noop control on another cluster (`--control paired`), or left out as "inconclusive (host interference)"; waits stretch with the API slowdown; `MeasureVersion` 11 ([interference.md](interference.md)) | see the commit after 5b8ffde |
| 39 | every hotel run with a capacity-garbage fault (alone or in a composite) ended with sporadic wrong answers for minutes after every fault was repaired or undone, even with no operator (1 to 110 in a 60 s tail); runs without it ended clean | not the fault's state (its check and undo cover the `<hotel>_cap` keys, and a refused booking writes nothing): the checker put writes answered wrong into the ledger. A refused booking's readback asks for the whole hotel, which was free, so the first readback after the fault succeeded (booking it) and was counted wrong in that later second | only acknowledged writes are confirmed and read back; a write answered wrong counts once, as a wrong answer; older ledger files load without such writes. `fault admit` requires users to stay clean 30 s after they recovered from the undo, and runs record `tail_residue` (bad seconds after recovering) for composite screens; `MeasureVersion` 14 | see the commit after a347497 |
| 40 | a window ended early "healthy" while the grade said users never recovered (social, 3 faults, plain LLM operator: last bad second 777 of 779, 2 of 3 faults still in effect) | the early stop and the grade judged different data: the stop looked only up to 4 s ago while the grade's clean stretch reached the window's end, readbacks of writes that looked lost live were stale (not bad) but became failed requests once the verify found the writes kept (the faults only hid them), and a healthy stop needed only users hurt earlier, not the faults gone | one rule (`usersRecovered`) for both; a healthy stop ends the window at the last second it saw, needs every second settled (open readback verdicts are re-read first, as the verify will) and the fault gone, read in the same second (every member of a composite) | see the commit after 4e987b9 |

## Runs on the remote host (Nov 2026, 224 cores, kind cluster with 3 nodes)

| run | code | conditions | wall clock | invalid | retried | node leftovers | notes |
|---|---|---|---|---|---|---|---|
| 1 | 26e8b8b | fresh lanes, cache | 35m33s | 2 (disk-slow inject, fault vanished) | 1 | 0 | found rows 15-20 |
| 2 | af43681 | kept lanes, cache key bumped (all noops ran) | 39m48s | 0 | 5 (setup) | 0 | found rows 22-26; social never reused its lanes |
| 3 | baba811 | fresh lanes, `--baseline-cache off`; SIGKILL of the whole smoke after 8 min, then the same command again | 8 min + 31m04s | 0 | 0 | 0 | resume: 20 records kept, 7 in-flight faults recovered (4 undone, 3 cleaned by redeploy + node audit, row 27), nothing left behind |
| 4 | 1051666 | fresh lanes, `--baseline-cache off`, `--keep-lanes` | 39m38s (shop 27m45s, hotel 22m51s, social 39m37s, train 27m02s) | 0 | 0 | 0 | found row 28; lanes left warm |

Also a remote-lane suite from another host (`--hosts bench-host-1:/path`, shop, 6 runs on 2 lanes): all valid, lanes deleted at the end.

## Consistency

`sdobench smoke compare --def suites/smoke.yaml` over runs 2, 3 and 4 (all after the per-fault warm-up fix, row 19), on the 15 instances of smoke v2: every grade agrees except one flag, shop `dependency-connection-flood-postgres` / rollback, "left changes behind" in run 4 only: there the rollback found an earlier run's bad build in the rollout history (row 28, fixed after run 4).
Three instances of v1 flipped between those runs although the operator took no action in any of their runs, so the difference is the app's own noise; smoke v2 drops them:

- hotel `dependency-unreachable@dependency:deploy/rate:8084` / rollback: no difference, then net-harmful (190 vs 256 bad s; noop 189-201). Dropping all of rate's traffic crash-loops it; how long users stay hurt after the undo depends on where the kubelet back-off is (tail 40 s vs 109 s).
- social `dependency-delay@dependency:deploy/user-timeline-service:9090?delay_ms=300` / rollback: no difference, then net-harmful (25 vs 126 bad s; noop 5, 31, 25, 48). A 300 ms delay on that link sits at the edge of the request timeout.
- train `dns-name-broken@link:ts-basic-service->ts-station-service:12345` / rollback: tolerated, tolerated, no difference (54, 61, 171 bad s; noop 82..196). The app sometimes gets past the broken name on its own.

Masked in every run: hotel `network-policy-deny` (gRPC keeps its connections, so the policy only bites new ones) and hotel `dependency-disk-slow` (the rate database is read from memory). The gitlab pack is not in the smoke (own cluster, ~9 min cold up).

## Repeatable grades

A grade must not change when the same runs are repeated. The full run of Nov 2026 had two noop
runs for 24 faults, and noop graded against noop differed on 7 of them (71%): the fixed margin,
max(25 s, 25% of the noop mean), was narrower than what many faults vary by themselves (hotel
`liveness-probe-wrong` 0 and 127 bad seconds). Measured on 30 faults of the shop, hotel, social and
train apps (the 7 that differed, every app-specific one that was run, and others with impact), with
noop only, early stop on, on five kind clusters (four with 3 workers, one with 6; at most ~50 pods
per node).

**Where the spread came from.** Five noop runs per fault, at the measurement of 7efe029: median spread
(max - min bad seconds) 71 s, 17 of 24 faults above 50 s; the window part of each run varied little.
The tail was counted from the end of the window, so the time SDOBench spent undoing the fault, with the
fault still in place, counted as bad seconds: undo took 3 to 169 s on a busy host (median 15 s,
p90 86 s) and tracked tail bad seconds (correlation 0.65). The tail now starts when the undo is done
(`MeasureVersion` 8, finding 35). With that, the same faults: median spread 17 s, 4 above 50 s. What
is left is mostly the first run after a full deploy (even after its warm-up run): runs on a reused
app were within 5 s of their fault's median on average (1% more than 50 s away), runs right after a
redeploy within 18 s (12% more than 50 s away; shop `latent-no-db-timeout` 1 bad s on the redeploy,
81..89 on every reused run).

**Rule.** The margin is max(25 s, 25% of the noop mean, the noop spread), the spread counting only
with at least 3 noop runs; so a run inside the range the noop runs themselves covered is never
graded better or worse. Lost writes and lost pre-existing data get the same widening (the loss band
is at least the spread of the noop runs' losses). Inside the margin, a fault whose spread sets the
margin and is at least its noop mean is **inconclusive (noisy fault)**: even an operator with no bad
second would not be told apart from noop there. Every suite gives each fault at least `--noop-runs`
(5) noop runs whatever `--repeats` says; with the baseline cache they run once per fault and app
version. The factor on the spread (`Rules.NoiseFactor`) was checked at 0.5, 0.75, 1, 1.5 and 2: on
these runs each held-out noop run agreed equally often for every factor from 0.5 up, only the number
of inconclusive grades grew; 1 is kept because it is the smallest factor that accepts every run
inside the noop range whatever the distribution.

**A/A.** Eight noop runs per fault at the new measurement; seeds 1-5 are the baseline, seeds 6-8
(run later, never used to choose the rule) are graded against it as operator runs of one:

| measurement | rule | noop runs graded against the other noop runs (agree) |
|---|---|---|
| tail from window end (Nov 2026 full run) | fixed margin, 2 noop runs | 17 of 24 faults (71%) |
| tail from window end (5 runs per fault) | fixed margin, leave one out | 81 of 116 runs (70%) |
| tail after the undo | fixed margin, each held-out run vs the 5-run baseline | 83 of 87 runs (95%) |
| tail after the undo | noise band, each held-out run vs the 5-run baseline | 86 of 87 runs (99%); 18 of them inconclusive (6 faults) |
| tail after the undo | noise band, the held-out runs' mean vs the baseline (per fault) | 86 of 87 runs (99%); 18 of them inconclusive (6 faults)_MEAN |
| tail after the undo | noise band, leave one out over all 8 runs (includes runs right after a redeploy) | 224 of 236 runs (95%) on bad seconds; 223 (94%) with lost writes |

The report's A/A check now does the leave-one-out version on every suite with at least 4 noop runs
per fault.

**The first run after a deploy (finding 37).** Split by how each run started (30 faults, 8 noop
runs each): runs after a later redeploy (forced every 10 runs, or after an unsafe run) were as
close to their fault's median as reused runs (mean 5 s, none more than 50 s off); the first run of
each lane was not (mean 31 s, 23% more than 50 s off). Those first runs overlapped a mean of 7
other lanes' full deploys on the host (every lane of four suites starting at once), against 2 for
the rest; the ones that started after the burst were fine, and reused runs that fell inside it were
off too. A burst of deploys slows the whole host: a bad build's rollout took 166 s instead of 6 s
and used up the window, undos and pod restarts took minutes and the tail stayed bad. A gate on the
app's own readiness would not see that (the app was healthy; the host was slow), so the fix is to
not create the burst: at most `--max-deploys` (4) full deploys run at once per host, shared by
every suite and worker (`MeasureVersion` 9). Rerun on 10 faults (the outliers above plus two
steady ones), 3 apps started together on four clusters, 8 noop runs each with `--reset-every 3`
(2 to 8 full deploys per fault):

| | median spread | runs > 50 s from their fault's median | mean distance | A/A (leave one out) | wall clock |
|---|---|---|---|---|---|
| before (no cap) | 129 s | 26 of 80 | 47 s | 32 no difference, 45 inconclusive, 3 disagree | 45 min, 16 setup retries |
| `--max-deploys 4` | 10 s | 0 of 80 | 2 s | 80 of 80 no difference | 33 min, none |

Per fault, before and after (bad seconds, min..max): shop `latent-no-db-timeout` 1..87 / 84..88,
`liveness-probe-wrong` 57..212 / 104..116, `bad-build-conn-leak` 10..125 / 109..127; social
`dependency-delay` 9..225 / 4..14, `host-port-conflict` 2..328 / 0..7, `init-wait-hang` 0..325 /
0..4, `target-port-wrong` on nginx-thrift 142..278 / 140..150, `user-timeline-writes-rejected`
129..251 / 118..135. A lane waited 34 s on average for a slot (at most 278 s). The before run also
overlapped the last 30 minutes of another suite's six train-ticket lanes on the same host, so it
was more loaded than the after run; the split above (on runs that all had that load) is what
points at the deploy burst.

The one held-out disagreement: train `dependency-unreachable` on nacos, 31 bad s against a baseline of
0..13. The inconclusive faults each have one baseline run far from the others, most often the first
run after a redeploy: social `dependency-delay` on post-storage (8..23 and 164), `host-port-conflict`
and `init-wait-hang` on nginx-thrift, shop `latent-no-db-timeout` (1 and 81..86) and
`liveness-probe-wrong` (14, 104..117, 199), social `social-graph-stale-followers`, train
`volume-node-conflict`. Making the first run after a deploy behave like the later ones would turn
most of these back into "no difference".

