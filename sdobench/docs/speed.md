# Fast runs and lanes

A run used to cost 200-280 s: a reset (down and up), a 20 s warm-up, a fixed 150 s window, a
durability probe of about a minute, a 45 s tail and a verify. Most of that is waiting. What a
run has to do is inject, watch the operator respond, see the outcome settle, undo, and check
the app is back. This page says how SDOBench cuts a run down to that, and how a suite spreads
runs over many lanes. Everything here is on by default and can be switched off by flag.

## Time per phase

Every record has `timing` (seconds): `reset`, `warmup`, `warm_run`, `inject`, `window`, `settle`
(reading the fault's state and the snapshot after the window), `durability`, `undo`, `tail`,
`verify`, `reuse_check`. `report.md` starts with the mean of each phase, how many windows ended
early and why, and the warmth of the measured runs. The suite prints a progress line after each
job: jobs done of total, cached, skipped, resumed, early-stopped, elapsed, ETA and the mean of
each phase so far.

## Early stop (`--early-stop`, default on)

The window (`--window`, 150 s) is now the longest window. It ends earlier when the outcome is
settled. SDOBench looks once a second at the traffic up to 4 s ago (a request is counted in the
second it started and may take 3 s):

- **healthy**: after at least `--min-window` (45 s), the fault is no longer active (read from
  outside the app in the same second; for a composite, no fault member is in effect), users were
  recovered by the grade's own rule (`usersRecovered`: every second good and settled, below) for
  `--settle` (20 s, at least the grade's `--clean-tail`) and for twice the longest clean gap seen
  between two bad seconds since inject, and the operator took no action in that time. The window
  then ends at the last second the decision saw, so `recovered_in_window` judges exactly those
  seconds and a stopped-healthy run is always graded recovered. A fault still in place (masked by
  the operator, or not shown yet: a slow leak, a delayed trigger) keeps the window open, and so
  does a fault that comes and goes (it is not over in one of its gaps).
  A second is **settled** when no readback in it waits for its write's verdict: a write that looks
  lost live (its readback found it missing) may be found kept by the end-of-run verify, which turns
  that readback from stale into a failed request of its second (`Bucket.Unsettled`). When only open
  verdicts stand between the window and a healthy stop, SDOBench re-reads those writes then, as the
  verify does (at most every 10 s). A fault with a delayed step
  (a latent fault's trigger, `after:` in the template) cannot stop healthy until that step has
  started and the clean period lies wholly after it.
- **unrecovered**: after at least `--min-window`, at least 90% (`--stuck-share`) of the seconds in
  the last `--stuck` (60 s) were bad and the operator took no action in that time. An app whose
  outages still let some requests through (GitLab over kept-alive connections: 79-83% bad seconds
  with its entry Service gone) sets a lower share in its pack (`defaults: {stuck-share: 0.7}`).

An operator that does not report its actions (no `operator.Reporter`) always gets the full window.
An operator that runs its own process (an LLM agent, `operator.Process`) is never stopped early
while that process runs: a read-only investigation takes no actions but is work. Once it exits
(or, for an exec command, while its `SDOBENCH_STANDBY` file says it only waits),
both stops apply as usual (its exit is an action, so the quiet periods start there). A codex run
killed at the window end reports the token counts from its session log.

**Grading stays comparable.** An early-stopped run is graded as if it had run the full window:

- stopped healthy: the rest of the window counts as clean;
- stopped unrecovered: the rest of the window counts as bad at the share seen in the stuck
  period (`bad_seconds_added`), `recovered_in_window` is false and `last_bad_second` is the
  window's last second.

`Record.BadSeconds()` is window + added + tail, so early-stopped and full-window runs can be
mixed. The tail (`--tail`, 45 s) ends once users were healthy for `--tail-clean` (20 s).

What it can get wrong: a fault whose first clean gap is longer than everything seen before it
(a crash loop with one long healthy stretch) can be stopped "healthy" in that gap; one that
would recover by itself after more than `--stuck` of hurt users is counted as hurt until the end.
`--settle` and `--stuck` trade time for that risk; `--early-stop=false` gives the old fixed window.

## Durability only when needed

The durability probe (restart, re-apply, watch 30 s; about a minute) runs only when the operator
removed the cause or users were healthy at the end of the window, and not on noop or screening
runs (`--durability-noop` turns it back on for noop). Its result only qualifies a "better" grade.

## Warm-up run (`--warm-run 30s`, default on)

On a reused app, noop runs of a fault showed far fewer bad seconds than on a freshly deployed
one (postgres latency: 0-2 versus 16-24). A fresh deploy has not been through any fault yet:
pools and caches are at their idle size, and the first fault meets them cold. Runs must start
in the same state, or a noop baseline from one is compared with an operator run from the other.

So after every full deploy SDOBench first injects the job's fault for `--warm-run`, undoes it and
waits until users were clean for as long as the warm-up ran (at least 10 s): a fault whose harm
reaches users late first hurts them after the undo, and a shorter wait let that harm into the
measured run's baseline, where it read as the app's noise and raised the harm the fault had to
show. Then, on every run without a ready gate (screens and reused lanes too), SDOBench waits until
the baseline the hurts fact reads (the 10 s before the inject, plus the checker's 4 s reporting
lag) has requests and no bad second, at most 2 minutes stretched by the host's slowdown. A run
that never gets there is `not ready`, never a fault that did no harm. This wait comes before a
paired run's rendezvous, so both runs of a pair still inject together. Then the measured run starts. Writes the traffic confirmed between the
warm-up's inject and undo are dropped from its ledger: a fault that loses writes leaves them
missing for good, and reading them back would keep users "bad" after the undo and carry the
warm-up's losses into the measured run (and its seeded data). Screening runs skip it: a cold app only makes a
screen more likely to see impact, which is the safe side. Every record has `warmth`: `warm`
(after a warm-up run, or on a reused app, which has been through the previous run's fault) or
`fresh` (first run on a new deploy, with `--warm-run=0`). Grading compares runs only with noop
runs of the same warmth; when a fault has both, each warmth gets its own row ("fault [warm]").

## Deploy slots (`--max-deploys 4`, default on)

At most this many full deploys run at once on one host. A full deploy (down, up, and the warm-up
until users are healthy) holds one of the host's slots, lock files under `results/locks/deploys`
shared by every suite and worker process of the repository; a lane that needs to deploy past the
cap waits (`timing.deploy_wait`). When every lane of every suite deployed at once, the host was
slow for minutes: rollouts, undos and pod restarts took 30 s to nearly 3 minutes instead of
seconds, and the runs measured meanwhile, mostly each lane's first, were far from their fault's
other runs ([reliability.md](reliability.md#repeatable-grades), finding 37). With the cap a
measured run overlaps at most a few deploys, as it does for the rest of a suite. `0` switches the
cap off.

## Cached baselines (`--baseline-cache DIR`, default results/baselines)

Noop runs and screening runs are kept in a cache, one file per fault, and reused by every later
suite and every operator. The key is the app pack's version (a hash of the pack directory's
files; for the shop also `deploy/` and `app/shop/`), the template entry (hashed), the instance ID
(and the instance JSON when it came from an instances file) and the traffic rate; a record is
reused only with the same full window and warmth. A suite runs only the noop runs the cache does
not have: the n-th noop job of a fault takes the n-th cached run. Every fault gets at least
`--noop-runs` (5) noop jobs whatever `--repeats` says, so the cache holds the fault's repeat
distribution and every later suite grades against all of it (the noise band,
[reliability.md](reliability.md#repeatable-grades)). Cached records are written to the
suite's `runs.jsonl` with `from_cache: true`. `--baseline-cache off` disables the cache; delete
the directory to start over.

## Masked-fault screening (`--screen`, default on)

Before anything else, each fault is run once with no operator at its strongest setting (the
parameter marked as the strength knob at its max, or min), stopping at the third bad second. If
users see nothing in the whole window and tail, the fault is masked: the app absorbs it even at
full strength, so no operator can do better and operator runs are skipped. One noop run of the
fault itself is kept as evidence. The report lists the screening runs and shows "masked (not run)"
in the grade matrix. Other runs of a fault wait for its screening run.

## Lanes

A lane is one namespace holding a warm copy of the app, on one kind cluster of one host. A lane
runs one job at a time; its app is deployed on the first job and then reused while it matches its
baseline ([reuse.md](reuse.md)). `--keep-lanes` leaves the lanes running at the end and keeps their
baselines in `results/lanes/`; the next suite checks each kept lane against its baseline and reuses
it, so a steady state has no setup at all.

```
sdobench suite --pack examples/shop --namespace-prefix e-shop --lanes 4 \
  [--clusters sdobench,sdobench2] [--hosts local,bench-host-1:/path/to/sdobench] \
  --operators noop,rollback,restart-unhealthy --templates all
```

- `--lanes N`: lanes per host, namespaces `<prefix>1..N` (`--namespace-prefix`, default the pack
  name). Local lanes are spread over `--clusters`.
- **Scheduling.** A free lane takes the first pending job that does not conflict with what runs
  on its cluster: two runs of one fault never overlap on a cluster, and neither do two faults that
  share something beyond their namespace (`run.SharedResources`: an IO throttle on the disk the
  nodes share, a load surge from the SDOBench process, a helper binary on the node). Actions have a
  blast radius of pod, workload or namespace, so anything else in another lane's namespace is
  not affected.

- **Pod room.** Before placing lanes the suite reads each cluster's free pod room (allocatable
  pods on schedulable nodes minus the pods there, not counting the lanes' own namespaces; on a
  remote host through `sdobench pod-room` over ssh) and drops the lanes that do not fit
  `--lane-pods` each (default 10; the shop needs 5, hotel 24, social 27, train-ticket 49). A kind
  node takes 110 pods by default; `deploy/kind.yaml` sets `maxPods: 250` for new clusters and
  `deploy/cluster-up.sh` raises it in place on an older one. Pods left Pending ("Too many pods")
  otherwise fail the run's reset after the rollout timeout.
- **Several suites on one host** (one per app, as `sdobench smoke` runs them) take a host-wide lock
  per cluster and shared resource (`results/locks/`), so two apps never share the disk throttle or
  the load surge at once either.

### Remote hosts

`--hosts local,bench-host-1:/path/to/sdobench` adds N lanes on each ssh host. A remote lane is
`ssh HOST 'cd PATH && bin/sdobench worker --namespace NS ...'`: a worker that owns that lane and
runs one job at a time on its own host. The suite writes a job (fault ID or instance JSON,
operator, seed) as one JSON line to its stdin; the worker runs it with the same code as a local
lane and writes the record as one JSON line to its stdout; its log comes back on stderr, prefixed
with the host. Traffic, kubectl and docker all stay on the remote host, next to its cluster, so
measurements are not skewed by the link. Closing stdin (the suite stops, Ctrl-C) makes the worker
cancel its job, undo the fault and exit; without `--keep-lanes` it then deletes its namespace.

This was chosen over driving a remote cluster through a kubeconfig and an ssh tunnel: faults need
`docker exec` on the remote kind nodes and traffic to the node IPs, both of which would need
tunnels per lane and would put the link's latency into every request.

Setup on a remote host is one command, safe to run again:

```
sdobench host setup bench-host-1:/srv/sdo/sdobench [--commit REV] [--packs examples/shop,...]
```

It sends the commit (default HEAD; uncommitted changes are not sent) as a git bundle over ssh
and checks it out so that this tree is at PATH (the repository root is PATH without the trailing
`/sdobench`; nothing is pushed anywhere; `results/` there is kept), builds
`bin/sdobench`, creates the kind cluster or brings it to `deploy/kind.yaml`'s settings
(`deploy/cluster-up.sh`), runs each pack's `images` script (build or pull, load into the nodes
that lack an image) and prints the cluster's free pod room. The pack is passed to workers by its
path relative to the repository. Remote commands get `~/.local/go/bin` on PATH and Go's caches
next to the repository (`GOCACHE`, `GOPATH`, unless the host sets them).

## The least a run can cost

A run has to inject the fault, give it time to show, give the operator its window (ended early
when the outcome is settled), see users recover after the undo, and undo. Everything else is
setup that can be paid once per copy of the app instead of once per run:

| phase | needed? | where it goes |
|---|---|---|
| inject, undo | yes (seconds; a rollout for config and image faults) | |
| fault shows, operator window | yes: at least `--min-window` (45 s), at most `--window` (150 s); early stop ends it once users are settled | |
| recovery tail | yes: `--tail-clean` (20 s) of healthy users after the undo | |
| verify | yes: re-reading the run's writes (seconds) | |
| deploy, migrations, seeding | no | once per copy (`sdobench lanes up`, or the first run of a lane); kept lanes skip it entirely |
| warm-up | 10 s on a reused lane (the checker needs a clean baseline) | |
| warm-up run (30 s + 10 clean) | only when the lane last went through another fault | the scheduler gives a lane its last fault's jobs first |
| reuse check: re-apply and stable window | only when the namespace changed | skipped when every object is as in the baseline and the tail ended healthy |
| data reset | only when a run touched data | the pack's stores are restored from a golden copy (seconds) instead of a redeploy (minutes) |

So a reused lane costs about inject + window + tail + verify + 10 s, plus the warm-up run when the
fault changes. Parallelism is then a matter of how many copies the host holds.

## Copies: many small clusters

Each lane is one isolated copy of the app: its own namespace, datastores and NodePort, nothing
cluster-scoped, and an operator that works on exactly one copy. One kind cluster's kubelets and
containerd saturate long before the host's CPU (the Nov 10 full run: one 7-node cluster with ~50
lanes had pods stuck Terminating and resets of 12 minutes at 70% idle CPU), so copies go on several
small clusters, a few per cluster, sized from the copy's measured footprint:

```
deploy/clusters-up.sh fzg 4 2                         # kind clusters fzg1..fzg4, 2 workers each, maxPods 250, no host ports
for c in fzg1 fzg2 fzg3 fzg4; do bin/sdobench app images --pack examples/gitlab --cluster $c; done
bin/sdobench lanes up --pack examples/gitlab --lanes 12 --clusters fzg1,fzg2,fzg3,fzg4 \
  --namespace-prefix fg [--kubeconfigs results/kubeconfigs]
bin/sdobench suite --pack examples/gitlab --lanes 12 --clusters fzg1,fzg2,fzg3,fzg4 \
  --namespace-prefix fg --keep-lanes ...
bin/sdobench lanes down --pack examples/gitlab --lanes 12 --clusters fzg1,fzg2,fzg3,fzg4 --namespace-prefix fg
```

- `sdobench lanes up` deploys the copies under the host's deploy slots (`--max-deploys`, so the
  copies boot a few at a time and never as one burst), warms each up, records its reuse baseline
  and golden store copies in `results/lanes/`, and writes a manifest (`results/lanes/<prefix>.json`:
  namespace, kube context, entry URL, timings). Running it again keeps copies that still match
  their baseline (`--fresh` redeploys them). Lane i is namespace `<prefix>i` on cluster
  `clusters[(i-1) mod len]`, exactly as `suite` names its lanes, so a suite with the same
  `--lanes`, `--clusters`, `--namespace-prefix` and `--keep-lanes` starts on them with no deploy.
- **External operators.** `--kubeconfigs DIR` writes one kubeconfig per copy that can do anything
  in its namespace and nothing outside it (a ServiceAccount bound in the namespace to the built-in
  `admin` role; `deploy/lane-kubeconfig.sh`). Give each long-lived operator one copy and its
  kubeconfig; the manifest has the copy's entry URL.
- `sdobench lanes restore` puts every copy's stores back to their golden copy (for an external
  operator's harness between problems; a suite does it by itself after a run that touched data).
  GitLab, PostgreSQL and Redis together: 29 s, against about 5 minutes for a redeploy.
- `deploy/load-images.sh CLUSTER IMAGE...` loads images into every node of a cluster and keeps
  digest references (`kind load` does not, so pinned images were pulled again on every node).
  A pack's `images` script can call it.
- `deploy/ensure-images.sh CLUSTER IMAGE...` is what the example packs' `images` scripts call, and
  the one to use on a host that other clusters share (an empty image list is an error). A node is
  skipped only when it holds the very image: a digest reference it has; for an image docker has, the
  same image ID or repo digest as docker's copy (so a rebuilt local tag such as `sdobench/hotel:dev`
  is loaded again); for an image only the node knows, the tag. So a second `up` loads nothing. The
  other nodes get docker's copy with `kind load docker-image --nodes` (after a `docker pull` when the
  host has none); when that does not deliver it (docker's containerd image store fails a pull with
  `snapshot ... already exists` or a load with `content digest ... not found`, and `kind load` can
  exit 0 without the image in the node), the node's own containerd pulls it with `crictl pull`. An
  image that only exists in the host's docker (a local build) has no such fallback: the error names it.
- Sizing: count the copy's pods (`defaults: {lane-pods: N}` in app.yaml) and measure its working
  set under traffic (`crictl stats` in a node, by namespace label); keep a cluster to a handful of
  copies and the host's memory and CPU well below full.

## Measured: GitLab on 12 copies, hotel before and after (Nov 10 2026, bench-host-1)

Host: 224 cores, shared with other suites (load average 100-280 during these runs). GitLab: four kind
clusters with 2 workers each, 3 copies per cluster. Faults: ten GitLab instances (entry Service
deleted, selector wrong or too broad, sidekiq-to-redis delay, loss and policy deny, gitaly delay,
admission webhooks slow or blocking, workhorse env shadowed), each with a screen, 5 noop runs and a
rollback run.

| GitLab | before (Nov 10 full run, 5 lanes on one cluster) | after, run B (12 copies) | after, run C (+ `stuck-share 0.7`) |
|---|---|---|---|
| copy boot | 419 s per run (every run redeployed) | 261-361 s once per copy (median ~305 s), images preloaded; + 12 s warm-up + 9 s golden copy | same copies |
| reused runs | 1 of 50 | 68 of 70 | 68 of 70 |
| reuse check, median / mean | 93 s mean (always re-applied, then failed) | 2 s / 17 s | 2 s / 20 s (48 quick paths) |
| window, median | 73 s mean | 148 s (17 of 70 ended early) | 81 s (43 of 70 ended early) |
| per run, median / p90 | 713 s mean | 253 s / 431 s | 225 s / 434 s (screens 96 s) |
| throughput | 15 runs/h | 100 runs/h | 148 runs/h |
| A/A (leave one out, 5 noop runs) | not measured | 42 of 50 agree | 44 of 50 agree |

The A/A disagreements are single runs far from the other four: most often the first noop run of a
fault (4 of 6 in run C), and runs whose undo, inject or warm-up run took 1.5-3.5 minutes while the
host's load average was 200-330 (other suites shared it). Redeploys: 2 per run, each after a stable
window failed following a re-apply.

Two fixes in between: before run B every first run on a copy re-applied (the operator's kubeconfig
objects were created after the baseline) and the stable window wanted zero failed requests, which
GitLab's occasional timeout on a loaded host broke, forcing redeploys.

Hotel (same code paths, nothing in the engine knows the app; the pack adds its MongoDB stores):
six faults × (screen, 3 noop, rollback) on 4 lanes, before (main) and after side by side on two
clusters:

| hotel | before | after |
|---|---|---|
| per run, median / p90 (deploy wait excluded) | 151 s / 224 s | 130 s / 179 s |
| reuse check, mean / median | 34 s / 41 s | 9 s / 1 s (19 quick paths) |
| A/A (odd vs even seeds) | 5 of 5 | 5 of 5 |

Both hotel runs lost the same time to `target-port-wrong@entry:svc/frontend`, whose undo fails
("{{target.ports.0.target_port}}: \"0\" not found") and redeploys the lane.

## Results and resume

`--out DIR` (default `results/suite-<hash of the arguments>`) is append-only: `runs.jsonl` gets
one line per job as it finishes. Running the same command again reads it and runs only the jobs
without a record (a run cut short by an interrupt is run again); discovered instances are kept in
`instances.json` so a resumed suite runs the same set. `sdobench report DIR` regrades offline.

## Measured (Nov 2026, shop pack, 4 lanes on one loaded kind cluster)

Six faults × (noop, rollback): postgres latency, a wrong DB timeout, postgres connections exhausted,
the connection-leak build, redis unreachable, a starved api replica.

| | old path | new path | new path again (cache) |
|---|---|---|---|
| flags | `--reuse=false --early-stop=false --screen=false --warm-run=0 --baseline-cache off --durability-noop` | defaults | defaults, same cache |
| runs | 12 | 16 (6 screens, 10 measured) | 4 (12 from the cache) |
| wall clock | 18 min 20 s | 12 min 45 s | 4 min 17 s |
| mean per run | 273 s | 169 s | 235 s (all first runs on new lanes) |
| reset / warm-up | 30.5 / 20 s | 4.8 / 12.6 s | |
| window | 143 s | 91 s (9 of 16 ended early) | |
| durability | 25 s | 5 s | |
| tail | 45 s | 24 s | |
| reuse check | 0 | 22 s | |

Grades agree on every fault both paths ran operators on, except the wrong DB timeout: rollback only
acts when api pods turn unready, which a 2% error rate triggers late or not at all. It acted in the old
path and in the cached-baseline run (both on just-deployed apps; "cause removed") but not in the new
path's run on a reused app ("no difference"). That is the operator's borderline trigger (chance or
warmth), not early stop: an earlier version of early stop did cut that run short in a clean gap and
graded it "tolerated", which led to the gap rule above. Redis unreachable and the starved
replica were "no difference" before and are now screened out as masked. The remaining time is
mostly faults that never hurt users (they keep the full window) and the rule that one fault's
runs never overlap on a cluster, which serializes a fault's screen, noop and operator runs.
