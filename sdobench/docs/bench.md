# sdobench-bench: long-running experiments on attached operators

`sdobench-bench` turns experiment specs (one file each, in a watched directory) into `sdobench run`s on lanes, one
kind cluster each, across listed hosts, and keeps every result under one root directory. It is built for operators
that keep state between faults (an attached operator with memory): every fault sequence starts on a freshly built
lane restored from the experiment's saved baseline, a run injects only into an app whose journeys were clean and
whose operator was idle for the whole `ready_for`, and nothing is ever left injected.

It knows no operator and no app. An operator takes part through a hook executable (below); an app through its
SDOBench pack; everything else (times, seeds, faults) comes from the spec. Measurement stays in the pinned
`bin/sdobench`: the manager shells out to it, so upgrading the manager never changes how runs are measured.

## Words

- **experiment**: one spec file; one column of results.
- **lane**: one kind cluster on a listed host, holding one app copy and at most one operator; bound to at most one
  experiment at a time.
- **run**: one `sdobench run` on a lane (gate, inject, window, undo, tail), then settle (operator idle) and collect.
- **sequence**: seeds run in order on one lane for one fault: the first run, then repeats on the memory the earlier
  runs left. Every sequence starts on a freshly built lane.
- **wave**: the experiment's next `lanes` sequences, assigned only after every sequence of the previous wave ended.

## Verbs

All but `serve` and `step` only read or write files under the root, so they work with or without the manager.

| verb | effect |
|---|---|
| `serve --root R` | run the manager (every 10 s: adopt finished steps, bind free lanes, start steps) |
| `add FILE` | validate (schema, fault IDs, pins, the hooks' `check`, unused name), store the inputs by content, freeze the identity in `<exp>/spec.lock.yaml`, copy the spec into `specs/` |
| `remove NAME [--teardown]` | delete the spec: queued runs are dropped, runs in flight finish (undo, settle, collect), results stay. Its lanes return free: the operator is torn down, the app copy stays for a later `reuse_app` build or claim. With `keep_lanes` their clusters are kept as for an ended experiment; `--teardown` ignores `keep_lanes` (clusters deleted once no experiment needs the host). The decision is recorded in `<exp>/removed.json` |
| `pause NAME` / `resume NAME` | create / delete `specs/NAME.paused`: no new run starts, runs in flight finish, ready lanes keep their memory |
| `status [NAME]` | experiments (queued, running, done, invalid, dropped), hosts (builds, load), lanes with the phase of their step, every free lane that is not bound while sequences are queued with why (below), and in-flight markers (`bench.StatusOf` gives the same as data) |
| `results NAME [--with BASE ...]` | grade the done runs with the pinned SDOBench (`sdobench report`, interference fence on, the noop runs of the `--with` experiments as baselines) into `<exp>/results/` |
| `lane reset LANE` | return a `down` or `retired` lane to `free` after a human looked; forgets what the lane file says is installed (the next build checks the cluster and starts from nothing) |
| `gc` | on the manager's next pass: delete every lane cluster no experiment needs (hosts with `cluster_down`) and the host staging no lane or experiment uses; results are never removed |

`--root` defaults to `$SDOBENCH_BENCH_ROOT`. `step` and `probe` are internal (the manager runs them on hosts).

**Why a lane is free.** At each pass the manager records on every free lane, while some experiment has queued sequences, why
none of them took it: from the same checks that bind lanes (the experiment is paused, holds its `lanes`, or waits for its current
wave; the lane's host is not in its `hosts` or lacks its pinned checkouts, is unreachable, runs `max_builds` builds, is at
`max_load5`, or is below `min_free`; a pool lane is first returned to its golden copy). Each reason lists the experiments it held
back (`lane.idle` in the lane file, the `not bound:` part of `status`), and `bench.log` says it once a lane has stayed free that way
for 10 minutes (and every 10 minutes after). A build waiting for the host's lane cores or memory budget is not free: its phase is
`lane-wait`.

## Spec

```yaml
name: detect-1                      # unique for ever; never reused
app: examples/shop                  # sdobench pack, a path in the pinned sdobench checkout
sdobench: 0b528ac                    # pinned sdobench revision (`sdobench version` on each host must match)
operator:
  hooks: myop                       # hosts.yaml hook_command.myop, run in the pinned checkout
  revision: 1a2b3c4d                # pinned hooks checkout (hosts.yaml checkouts.hooks.myop)
  baseline: baselines/myop-shop     # a directory, stored by content and shipped to hosts
  settings: {model: m1}             # opaque to the bench; passed to the hooks
# operator: {builtin: noop}         # an sdobench built-in operator: no hooks
namespace: app1                     # where the app copy lives on each lane cluster
faults:
  instances: instances.json         # sdobench instances file (stored by content)
  ids: [latency@link:api->db, healthy]   # `healthy` is a run that injects nothing (sdobench --fault none)
sequences: [[1, 2, 2]]              # per fault: seed lists, each run on its own fresh lane
run: {window: 330s, early-stop: false, durability: false, tail: 150s}   # extra `sdobench run` flags
ready_for: 2m                       # journeys clean and operator idle this long, ending at the inject
ready_timeout: 20m                  # longest wait for that before the lane is rebuilt
cap: 25m                            # inject -> operator idle; past it the run is invalid "capped"
lanes: 2
hosts: [hostA, hostB]               # preference order
retries: 1                          # an invalid sequence is retried this often on a fresh lane
pause_after_wave: true
lane: {cpus: 8, memory: 30Gi}       # optional, hosts with `lanes:` only: whole cores and memory of each lane (default per app, see "Lane limits")
accept_oom_kills: false             # keep a run whose lane had processes OOM-killed during it as done (default: invalid, retried)
build_bad_seconds: 2                # bad seconds the build check and the bare-app gate tolerate in their ready_for window (default 2; graded runs never use it)
keep_lanes: false                   # keep the lanes' clusters when the experiment ends (default: deleted)
fresh_cluster: false                # build every sequence on a new cluster (default: reset in place)
fresh_cluster_faults: []            # or only the sequences of these faults (their effects reach past the namespace)
gate_after_check: ""               # shorter run gate right after the build check (identity; verifies less pre-inject data)
hold: false                         # build the lanes and keep them ready, running nothing: a warm pool for `claim`
claim: ""                          # take a ready lane of this `hold` experiment, its operator swapped to this spec's sources
claim_only: true                    # with claim (the default): wait for a pool lane, never build one; false: build when none is ready
claim_wait_minutes: 240                # a claimant with no pool lane for this long is paused with "claim wait exceeded" (default 240)
reuse_app: false                    # rewind a lane in place: restore the operator on the app copy the last sequence left
fresh_app_faults: []                # faults whose effects outlive their undo (data, settings): new copy for them and after them
build_disk: ""                      # disk a fresh build takes (default: the app's, 30G GitLab / 10G others, or more if measured; see "Disk floor")
```

Relative paths are read from the spec file's directory at `add`. `ready_for`, `ready_timeout` and `cap` have no
default: they depend on the app and the operator, so the spec states them. **Identity** (`app`, `sdobench`,
`operator`, `namespace`, `faults.instances`, `sequences`, `run`, `ready_for`, `ready_timeout`, `cap`, and the
inputs' content) is frozen at `add`; a later edit is refused (shown by `status`) and the lock is used. **Live**:
`faults.ids` (a removed ID drops its queued runs), `lanes`, `hosts`, `retries`, `pause_after_wave`, `build_bad_seconds`, `keep_lanes`, `accept_oom_kills`,
`fresh_cluster`, `fresh_cluster_faults`, `reuse_app`, `fresh_app_faults`, `claim_only`, `build_disk`.

`reuse_app` makes a build for the same experiment, namespace and app on a lane that is ready skip the fresh app copy
(`app down` + `app up`, minutes with a seeded snapshot). The operator still leaves through the teardown path, the fault is
undone by `recover`, and the bare-app gate (`check --clean --max-bad-seconds <build_bad_seconds>`, no operator) decides: a copy that is not clean within
`ready_timeout` is replaced by a fresh one and gated again, so a reused lane is never weaker than a rebuilt one. Everything
the operator side restores (memory, controller state, evidence run) comes from the hooks' `prepare`, as for any build.

The build check polls the hooks' `idle` until the operator is idle and only then starts its `ready_for` span of journeys (a
controller still starting would otherwise fail the first span after `ready_for` of wasted traffic). With `gate_after_check: 20s`
a run that starts within 5 minutes of the build check that passed on its lane uses that gate instead of repeating the
`ready_for` span: the check already proved the span. The gate's seconds also seed the ledger of data written before the inject, which the run
verifies afterwards, so a short gate verifies less pre-inject data (about 30 entries at 20 s against 150 to 200 at 2 min): the field is part of the
spec's identity and off by default.

A released lane remembers its app copy, so reuse also crosses experiments: with `keep_lanes: true` on the experiment that
owns the lanes, a later experiment with `reuse_app` on the same app (same pinned SDOBench checkout) and namespace takes
the kept lane and its app copy after the bare-app gate, and pays no app start. A standing pool is a kept-lanes experiment. This holds for a removed experiment too: removing a
queued or running experiment that keeps its lanes leaves their clusters and app copies (`remove --teardown` deletes them).

**Warm pool.** A `hold: true` experiment builds its lanes (app, prepared operator, build check) and keeps them ready; it
runs nothing. An experiment with `claim: <pool>` takes a ready lane of the pool whose app, namespace, SDOBench checkout, hooks,
baseline content and operator settings equal its own (only the hooks revision may differ). Instead of teardown, app,
prepare, it calls the hooks' `swap` verb (the operator's sources change; the controller keeps running), then the build check.
`swap` must fail unless the lane is still the baseline's and idle, and when it cannot carry the change (a build is needed).
With no matching lane the claimant **waits** for one (`claim_only`, default true with `claim`): it never builds a lane of its
own, since a run on a fresh build pays a whole app copy and prepare (tens of minutes for a large app) that the pool exists
to avoid. `status` prints what each waiting claimant waits for (`claim: waits for a ready lane of pool P (ready 0, building 2)`,
or why the pool can never serve it: missing, not `hold`, paused, or a different operator profile). `claim_only: false` restores
the fallback: with no ready pool lane the claimant builds as usual. Every claimant build that made a fresh app copy (the
fallback, or a pool lane whose cluster was gone) is logged, recorded in `<root>/fresh-builds.jsonl` and counted by `status`
(`runs on fresh builds: N`, and per experiment). A pool builds its lanes on the hosts where it has the fewest first, so every
host it may use gets one golden lane before any gets a second. Remove the pool experiment to release its lanes.

A held lane takes the hooks' `snapshot` once its build check passed (a golden copy of the app and the prepared operator state).
When a claimed run ends, the lane is returned to it by the hooks' `reset` instead of a teardown: the operator stays, the next
build (the pool refilling, or a claimant's next sequence) takes the lane by `swap` and the build check, with no app copy or
prepare. A missing golden copy or a failed `reset` falls back to the teardown and the full build.

**Ledger.** A build check writes the writes it confirmed to `<lane dir>/ledger.json` (`sdobench check --ledger-out`); the golden
copy keeps a copy and a reset puts it back. A lane whose ledger holds at least 150 writes needs no journeys span at a swap (the
swap only waits for an idle operator), and a run on it starts with those writes (`sdobench run --ledger-in`, recorded as
`ledger_loaded`) and a 20 s ready gate instead of the full one. A smaller or missing ledger keeps the full check and gate.

**Operator-signalled window end.** `run: {window-end-confirm: 30s}` ends the window once the hooks' `idle` was busy at some poll
after the inject and then idle at every poll for the confirmation period, with users healthy that long, churn settled and
the fault's last delayed trigger (a staggered member's arrival) past
(`sdobench run --window-end-cmd/--window-end-confirm`; the bench sets the command). `window` stays the longest window and the
yardstick: `stop` is `operator`, `window_seconds` the raw length, and the rest of the window counts as clean like a healthy early stop.

Each position of a sequence is graded apart: the operator label is `exec:<hooks>-<exp>-r<position>` (a built-in
operator keeps its own name).

## Inventory (`<root>/hosts.yaml`)

```yaml
hosts:
  hostA: {local: true, staging: /data/bench-staging, max_builds: 2, max_load5: 60, kubeconfigs: /data/kube, evidence: /data/evidence, clusters: [lane1, lane2]}
  hostB:
    ssh: hostB
    ssh_jump: gateway               # optional: reach the host through this jump host (ssh -J, rsync -e)
    env: {SDOBENCH_REGISTRY_PORT: "5301"}   # optional: added to every step on the host (cluster commands, sdobench, hooks)
    staging: /scratch/bench-staging
    max_builds: 2
    max_load5: 150
    min_free: 150G                  # disk floor of the staging filesystem: no fresh build that would end below it, gc first
    max_build_failures: 2           # failed builds in a row before a lane goes down (default 2)
    max_pool_builds: 1              # optional: pool (hold) builds get this budget of their own instead of sharing max_builds
    max_dstate: 16                  # optional: no build starts while more threads than this are in disk sleep (D state)
    kubeconfigs: /scratch/kube
    evidence: /scratch/evidence     # each lane's operator evidence: <evidence>/<cluster>, never cleaned by the bench
    clusters: [lane3, lane4]
    cluster_up: "deploy/kind-lane.sh up {cluster} {kubeconfig} {evidence}"   # run in the pinned sdobench checkout
    cluster_down: "deploy/kind-lane.sh down {cluster}"
    lanes: {cpus: "4-55", reserve: true}   # optional: lanes get disjoint whole cores out of 4-55 ("Lane limits")
checkouts:                          # pinned revision -> path per host; a host without the pin is not used
  sdobench: {0b528ac: {hostA: /data/sdobench, hostB: /scratch/sdobench}}
  hooks:
    myop: {1a2b3c4d: {hostA: /data/myop, hostB: /scratch/myop}}
hook_command: {myop: "./bench-hooks"}
```

hosts.yaml is read at every pass, so edits apply live. An edit that does not load (a parse error, `max_builds: 0`) does not
stop the manager: it goes on with the last inventory that loaded, logs the reason once in `bench.log`, writes it to
`<root>/inventory.error` and `status` shows `hosts.yaml REFUSED: ...` until the file loads again. A manager that has not
loaded any inventory since it started stops its pass instead.

The bench owns exactly the listed clusters; `kubeconfigs/<cluster>` is each cluster's kubeconfig. Without
`cluster_up`/`cluster_down` the clusters are made beforehand and never recreated or deleted; with them the bench
creates a listed cluster when it is missing, makes it anew when needed, and deletes it when no experiment needs it.
`kind-lane.sh up` adopts an existing cluster only when it is sound: one whose control plane never finished `kubeadm` (no
`/etc/kubernetes/admin.conf`: an up killed halfway, or kubeadm timing out on a host stalled on I/O) or whose API server does not
answer `/readyz` within `KIND_LANE_API_TIMEOUT` seconds (default 120) is deleted and made anew, with the reason in the step's log;
reusing it made every later up fail the same way ("failed to get cluster internal kubeconfig").
Every lane cluster mounts `<evidence>/<cluster>` (a host directory) on every node at `/bench-evidence`
(`kind-lane.sh` does; `cluster_up` must take `{evidence}`); a cluster without the mount is not a lane.

**Disk floor.** `min_free` is checked with the build's own footprint: a fresh build starts only when the staging filesystem's
free space minus what the build will take stays at or above the floor (otherwise unneeded lane clusters are collected and the
build waits, with `host H has 119G free: a build of APP (30G, ...) would leave it below its floor 100G` as the lane's idle reason).
A floor checked without it let a GitLab build (about 30 GB) start just above the floor and end far below it. The footprint is
the spec's `build_disk` when set; else the larger of the app's default (30G for a GitLab pack, 10G for others) and the most a
fresh build of the app took on that host, measured as the staging filesystem's free space at the build's start minus at its end,
only for builds that ran with no other build or release on the host (`<root>/footprints.json`, per host and app).

**Build limits.** `max_builds` counts every build on the host (a full build, a swap, a reset lane taken back). A pool's refills
and the builds of runs then compete for it: a host refilling its pool starts no run build, and the other way round. With
`max_pool_builds` the builds of `hold` experiments have their own budget and no longer count against `max_builds`, so the host
runs up to `max_builds + max_pool_builds` builds at once and neither kind waits for the other. `max_load5` and `max_dstate` gate
full builds (a new app copy or cluster): the probe reads the 5-minute load and, on a host with `max_dstate` only (reading every
thread costs about half a second on a busy host), the number of threads in uninterruptible sleep (state `D`: `/proc/*/task/*/stat`
on the local host, `ps -eLo stat` over ssh). A host stalled on disk I/O fails a cluster's
`kubeadm` and an app's rollout well before its load average stands out; `status` shows `dstate N/max` beside `load5`.
`max_builds: 0` **drains** a host: no build of any kind starts there (fresh, swap, pool refill, claim), steps in flight finish,
and a sequence already on one of its lanes runs to its end (its later positions need that lane's memory). Free lanes on it say
`host H is drained (max_builds 0)`, and `status` marks the host `drained`; give it a budget again to undrain it. Inline maps
(`{...}`) must fit on one line; use block style otherwise. Remote hosts are reached by one short ssh per call
(`$SDOBENCH_BENCH_SSH` overrides the ssh command) and need `bin/sdobench-bench` built in their SDOBench checkout
(`make build`, `sdobench host setup`).

## Lane limits

Lanes on one host compete for its CPUs and memory: a Go compile or a GitLab rollout in one lane slows the measured runs in
another. A host with a `lanes:` block gives every kind lane its own cores and memory when the bench builds it, with no step
by hand:

```yaml
# hosts.yaml                                                       # spec
    lanes: {cpus: "4-55", memory: 150G, reserve: true}             # lane: {cpus: 8, memory: 30Gi}     (optional, per experiment)
```

- `lanes.cpus` is a Linux CPU list. The bench's allocator gives each lane `lane.cpus` **whole physical cores** from it, all
  hardware threads of a core (read from `/sys/devices/system/cpu/cpu*/topology/thread_siblings_list`) to the same lane, and
  never the same core to two lanes. CPUs outside the list (here 0-3) stay with the host's own work; leave the system at least a few.
- `lane.memory` is the lane's memory **in total**, split over the lane's node containers so that the shares add up to it: the
  control-plane node 15 %, the workers the other 85 % between them (a lane without workers: the control-plane gets it all); a
  node that is neither (a load balancer) has no memory limit. Swap is off. `lanes.memory` is the most the lanes' totals may add up
  to on the host (default 85 % of its RAM): a lane that would exceed it waits, so the host's memory is never overcommitted.
- **A node that reaches its memory limit does not slow down, a process in it is killed by the kernel** (there is no `memory.high`,
  and a kind node's kubelet sees the host's memory, so it does not evict first): it can be the kubelet, containerd or etcd, in the
  middle of a run. So choose limits that are not reached: the measured peaks that set the defaults were taken in quiet windows
  (a GitLab lane: 11-13 GiB anonymous memory, 40 GiB with the page cache of its build, which the kernel reclaims). The bench reads
  each lane's `memory.events` `oom_kill` before and after every run and records the difference, with the lane's cores, memory and
  whether the host was reserved, in the run's `run.json` as `isolation` (and in the manager log). A run with `oom_kills` > 0 is
  **invalid** ("oom: ..."): it breaks its sequence, which is retried (`retries`) on a new cluster, since a killed kubelet, etcd or app
  process changes what the run measured. `accept_oom_kills: true` keeps such runs done (still flagged in `run.json`).
- Defaults, from measured peaks: an app pack whose directory name contains `gitlab` gets 8 cores and 30Gi, every other app 5 cores
  and 12Gi (2-4 cores, 4-6 GiB measured). GitLab's quiet 11-13 GiB is not its need with an operator beside it: at 20Gi (workers of
  8.5 GiB) a GitLab run with an attached operator had 6 processes OOM-killed in its nodes; 30Gi gives workers of 12.75 GiB. `lane` is infrastructure, not part of an experiment's identity. A spec without `lane:`
  builds as before on a host without `lanes:` (nothing is limited); with `lanes:` it gets its app's default.
- **One ledger per user per machine**, `/var/tmp/sdobench-lanes-<uid>/cpus.json` (`lanes.state` moves it, for every bench of the user on
  the machine alike; the default does not depend on the bench's staging, so benches with different staging directories still share
  it). The directory is mode 0700 and its files 0600: a ledger another account can write could make lanes wait forever or hand out
  overlapping cores, so a directory (or file) that is owned by someone else, is a symbolic link, or is writable by group or others is
  **refused**, with an error naming the path and the fix (`chmod go-w`, a directory you own as `lanes.state`). A configured
  `lanes.state` gets the same check; set `lanes.state_shared: true` (it needs `lanes.state`) to trust a directory that several accounts
  write on purpose: it is then opened to everyone (0777/0666), as the old shared ledger was, and everyone who can write it is trusted.
  An old world-writable `/var/tmp/sdobench-lanes/cpus.json` owned by the current user is adopted once into the new ledger (logged, the
  old file renamed to `cpus.json.adopted`); one owned by another account is ignored and the log says so. It is taken under a lock when a lane's cluster is created and released
  when it is deleted. Every allocation first drops the entries of lanes whose cluster no longer exists (a failed build, `kind delete`
  by hand, a lane removed from hosts.yaml; a build in progress is believed for an hour). `sdobench-bench ledger show|prune|adopt LANE
  CPUS MEMORY` (run on the host) lists it, forces that, or registers a lane that exists but was built before lane limits so that new
  lanes do not take its cores. A corrupt ledger fails builds with its path and this remedy.
- A lane that cannot get its cores or memory **waits in a first-come queue** (its build's phase is `lane-wait` with who holds what,
  shown by `status`; its build logs `lane cores: waiting` with who holds
  what; up to 3 hours, then it fails), instead of overcommitting; a request larger than the whole range or budget fails at once,
  naming `lane.cpus`. A lane asking for a different size than it held gives its old share up (its cluster is being made anew), so
  lanes growing on a full range do not wait for each other.

How it is applied: the node containers are created under the parent cgroup `eval.slice`, on the lane's cpuset and within its
memory, by `deploy/kind-lane.sh` (it puts `deploy/lane-docker-shim/docker` in front of `kind create`, since kind cannot pass
these to docker; tested with **kind v0.31**), and after `kind create` the script checks every node's cgroup parent and **fails the
lane up loudly** (deleting the lane) if one is not `eval.slice`: a kind that words its arguments differently would otherwise leave
the lane outside the slice. An existing cluster that `kind-lane.sh up` finds gets the same limits by `docker update` (no restart; it
persists across restarts of the node). The bench sets `SDOBENCH_LANE_CPUSET`, `SDOBENCH_LANE_MEMORY` (bytes) and `SDOBENCH_LANE_SLICE`
for `cluster_up`; a host command of your own can read them. Lanes are then isolated **from each other**; the cores can still be used
by anything else on the host that does not itself keep to the CPUs outside `lanes.cpus`.

**The runc cpuset bug.** runc 1.1.x's systemd cgroup driver sets a container scope's `AllowedCPUs` property with the wrong byte order
(51-52 becomes 3-4), while docker writes `cpuset.cpus` correctly; a `systemctl daemon-reload` (an apt upgrade, a `systemctl enable`)
then writes the wrong property into `cpuset.cpus`, and the lane lands on other lanes' cores. With the root helper installed (below)
the bench fixes every lane's property when it builds it, `sdo-eval-reserve on` and its minutely `gc` re-check every lane under
`eval.slice` against what docker says its cpuset is, and a claimed or reused lane is re-applied from the ledger before its run. Without
the helper a mismatch is only warned about (`lane-limits.sh`): then, after any `daemon-reload`, re-run
`SDOBENCH_LANE_CPUSET=... deploy/lane-limits.sh apply LANE`.

**Reserving the cores (`reserve: true`).** On a host shared with other work, the optional root helper `sdo-eval-reserve`
(`deploy/host/`, installed once by someone with root: see its README; the bench never installs it) turns `eval.slice` into an
exclusive cpuset partition on the union of the live leases' CPU lists (and may set `memory.min`) while a measured run is active:
the bench calls `sudo -n /usr/local/sbin/sdo-eval-reserve on <lane>` when a run step starts, renews that every 3 minutes while the
run lasts, and calls `off <lane>` when it ends. The helper is called **by that absolute path**, the one the sudoers rule names (a
non-login `ssh host cmd` has no `/usr/local/sbin` in its PATH). A lease expires 10 minutes after its last renewal, so a crashed bench
releases the host within minutes; the host is back to normal when the last lease ends. Without the helper (or without sudo) the bench
logs `host not reserved`, records `reserved: false` in the run's `isolation`, and goes on: lanes are still apart from each other.

**What the exclusive partition does to everything else on the host.** While reserved, the kernel takes `lanes.cpus` away from every
other cgroup: all other containers and services (anything outside `eval.slice`: lanes built before lane limits, the registry,
other users' kind clusters, their jobs) are confined to the remaining CPUs for the whole run, and a task that had pinned itself to
those cores with `sched_setaffinity` has its mask reset by the kernel, not restored at `off`. `sdo-eval-reserve status` lists the
containers it displaces. On a host shared with other people, `reserve: true` therefore needs coordination with them.

## Lane providers

A host's lanes are kind clusters by default (`provider: kind`). `provider: vcluster` makes each lane a
[vcluster](https://www.vcluster.com) virtual cluster on a shared Kubernetes cluster instead: no docker, no kind node
per lane, lanes packed on the shared nodes. The bench manager and the hooks run as before (on a host that can reach the
shared cluster); only the cluster, its entry address and what needs a node change.

```yaml
hosts:
  hostA:
    local: true
    provider: vcluster
    entry_host: 192.0.2.10                            # a node address of the shared cluster: NodePorts are reached here
    host_kubeconfig: /etc/shared-k3s/kubeconfig-remote.yaml   # its admin kubeconfig (a group-only file is read through sg docker)
    staging: /data/bench-staging
    kubeconfigs: /data/kube
    evidence: /data/evidence                          # evidence is pulled here (below); nothing is mounted
    max_builds: 2
    max_load5: 60
    clusters: [vc1, vc2]
    # cluster_up / cluster_down default to deploy/vcluster-lane.sh up|down
```

`entry_host` and `host_kubeconfig` reach every step as `SDOBENCH_ENTRY_HOST` and `VCLUSTER_HOST_KUBECONFIG`, and the
host gets `SDOBENCH_LANE_PROVIDER=vcluster`, `BENCH_LANE_PROVIDER=vcluster` and `BENCH_EVIDENCE_MODE=pull`.

What `deploy/vcluster-lane.sh up` builds (about 50 s with the images cached on the node):
- the lane's API server is a NodePort Service of the host namespace `<lane>`; the kubeconfig comes from
  `vcluster connect --print --server https://ENTRY:PORT` (ENTRY is also a certificate SAN) and its context is named
  `kind-<lane>` like kind's, so every SDOBench call and hook works unchanged. The control plane goes to a node that is
  Ready for two hours, has no pressure and the fewest CPU requests (`VCLUSTER_NODE`, `VCLUSTER_AVOID_NODES`,
  `VCLUSTER_NODE_STABLE_MIN`); a node flapping under someone else's load is never picked.
- a ResourceQuota with room for 10 NodePorts (`VCLUSTER_NODEPORTS`, shared by all lanes in 30000-32767) and no `limits.*`
  keys, and a LimitRange with `defaultRequest` only. A default limit OOM-kills the app's database and throttles its web
  tier, and a limits quota rejects pods that set none.
- the host NetworkPolicy `allow-node-entry`: with network isolation on, NodePort traffic that crosses nodes comes from the
  other node's flannel address and is dropped (an entry that flapped by a third); each node's address is allowed.
- the host ClusterRole of the lane may `get` `nodes/proxy` and `nodes/stats`: node usage (kubelet stats) is read through the
  virtual API, which forwards it with that identity. Without it an operator's resource detector fails.
- the storage class of the host (`local-path`: a volume stays on the node of its first pod).

Differences from a kind lane, by design:
- **No node access.** Node-level steps are skipped with a note: the node audit before and after runs
  (`node audit skipped`), node-drain churn, and every fault whose action reaches into a node (`NodeLevel` actions: cgroup
  throttle, connection hold, shm fill, fd limit, link shape, admission mutator, patched and retagged images, http call).
  Such a fault is refused before it changes anything (`fault X needs node access`). The interference fence reads no kind
  node cgroups. Faults that go through the Kubernetes API or `kubectl exec` behave as on kind (the same GitLab fault
  cell gave 277 and 272 bad seconds).
- **No image loading.** `app images` is skipped; nodes pull from the app's registries. Local images (an operator's) go to
  the shared cluster's registry: `SDOBENCH_LANE_PROVIDER=vcluster deploy/registry.sh up|ref|push` is a Deployment with a
  NodePort in namespace `sdo-shared-infra` (`SDOBENCH_SHARED_INFRA_NS`), and `localhost:30500` is reachable and insecure-by-default on every node, so
  a pod that names its image `localhost:30500/<path>` (`registry.sh ref IMAGE`) pulls it anywhere. There is no
  transparent mirror: that needs `/etc/rancher/k3s/registries.yaml` on every node (root).
- **Pod security.** The virtual cluster admits pods at the `privileged` level (`VCLUSTER_POD_SECURITY`): an SDO
  operator starts its agent workers with an unconfined seccomp profile, which `baseline` refuses, so the worker Job never
  gets a pod and the incident stays open. The nodes are shared with other users' work: use `baseline` for an operator
  that needs no such pod.
- **Evidence by pulling.** A lane has no host mount (the nodes are other machines, and a hostPath is no place for a
  shared node). With `BENCH_EVIDENCE_MODE=pull` an operator keeps its evidence on a volume of its own and its
  hooks copy it into `BENCH_EVIDENCE_HOST/BENCH_EVIDENCE_RUN` (`deploy/vcluster-lane.sh evidence-pull NAME NS SELECTOR
  CONTAINER SRC DEST`) before `collect` and before the teardown deletes the namespace; `transcripts` reads the host copy
  as before.
- **Shared nodes.** Pod requests are tiny compared with real use (GitLab asks for 4.7 GB and uses 21 GB), so quotas do not
  balance load: keep lanes per node low and watch the node memory alarm. Preflight replaces the kind capacity and node
  image checks with a `shared-cluster` check (Ready nodes).
- **A pack's `up.sh` builds its entry URL from `SDOBENCH_ENTRY_HOST`** instead of `docker inspect <lane>-control-plane`
  (SDOBench passes it to every pack script; `Env.EntryHost` for Go code).

## Hook contract

One executable, run as `<hook_command> <verb>` in the pinned hooks checkout on the lane's host; a hook only ever
touches its own lane. Environment for every verb: `BENCH_LANE` (the cluster), `BENCH_HOST`, `BENCH_EXPERIMENT`,
`SDOBENCH_NAMESPACE`, `SDOBENCH_KUBE_CONTEXT`, `SDOBENCH_KIND_CLUSTER`, `KUBECONFIG`, `BENCH_PACK` (the SDOBench pack,
absolute), `BENCH_OPERATOR` (a JSON file: the spec's operator block with `baseline` resolved to its copy on the
host), `BENCH_LANE_DIR` (kept from one build to the next), `BENCH_OUT` (a directory the call may write; kept with
the results), `BENCH_EVIDENCE_HOST` (the lane's evidence directory on the host), `BENCH_EVIDENCE_NODE` (where every
node mounts it, `/bench-evidence`), `BENCH_REGISTRY` (the pinned checkout's `deploy/registry.sh`: `push IMAGE...` serves an image to every lane cluster of the host; once an operator is prepared) and, once an operator is prepared, `BENCH_EVIDENCE_RUN` (its sink run directory,
`<exp>-<lane>-<build step>`). `watch` and `collect` also get `BENCH_RUN` and `BENCH_FAULT` (`none` for a healthy run); `collect`
gets `BENCH_INTERVAL_START` and `BENCH_INTERVAL_END` (RFC 3339).

| verb | when | must | exit / output | limit |
|---|---|---|---|---|
| `check` | `add` (no cluster) | validate the baseline against the spec (e.g. its namespace) | 0, or 1 and a one-line reason | 1 min |
| `prepare` | building, after a fresh app copy | restore the operator from the baseline and start it **with its evidence sink at `BENCH_EVIDENCE_NODE`, run `BENCH_EVIDENCE_RUN`** (there is no option without a sink); write the attached pack the runs use; never read a Secret value; idempotent | 0, last stdout line `{"pack", "operator_version", "memory"}` | 30 min |
| `swap` | claiming a held lane | change the prepared operator to the pinned hooks checkout's sources without restarting it; fail (leaving the lane for a rebuild) if it cannot or the lane is not the baseline's and idle; last stdout line as `prepare` | 0, last stdout line `{"pack", "operator_version", "memory"}`; 1 with the reason | 45 min |
| `idle` | build check, gate polls, settle | read-only and cheap. Idle = the operator runs, its state is fresh, no open incident, nothing queued that changes its memory | 0 idle; 1 busy with the reason on the first line (`alarm: ...` when the operator raised an alarm); anything else is busy | 1 min |
| `watch` | the window: the `exec:` operator command | SDOBench's exec contract (CONTRACT.md, "External operators") | killed at window end | window |
| `collect` | after every run | copy the operator's artifacts for the interval into `BENCH_OUT`, its evidence **from the sink on the host only**, and write `BENCH_OUT/transcripts.json` (`{incidents: [{id, outcome, agents_ran, rollouts}], rollouts, missing: [ids]}`); best effort; may also write `BENCH_OUT/evidence-manifest.json` with a `problems` list (strings): a non-empty list **holds the lane** (state `held`, no release, rebuild or next run; the teardown, which would wipe what the evidence lacks, waits) until the file lists none (the operator completed or waived the evidence and rewrote it); the manager then runs the optional `reset-incidents` verb (BENCH_OUT a scratch dir; 5 min) for the operator reset collect skipped, and only then frees or continues the lane | 0; a failure is recorded, the run stands | 10 min |
| `snapshot` | a held lane's build check passed | take the app's golden copy while the controller is paused, resume, wait until the operator is idle; a failed snapshot leaves no golden copy, except one whose only failure is the operator not being idle after a whole copy: the hook keeps the copy and its last stdout line is `{"golden": "kept", ...}`. The manager then waits for the operator to be idle and only then holds the lane; a held lane without a proven golden copy is never ready (its build fails), so a claim never reaches the swap's golden gate without one | 0; 1 with the reason | 90 min (a late incident may make it reset the lane: copy, 5 min, put-back up to 35 min, 5 min) |
| `reset` | returning a used pool lane to its golden copy (instead of a teardown) | stop the controller, restore the app, the accepted memory and the operator state from the golden copy, restart the controller, wait until it is idle; the controller must be running again on every exit; 1 with the reason (the lane is then torn down and rebuilt) | 0, last stdout line a JSON receipt; 1 with the reason | 35 min |
| `teardown` | the teardown path (below) | remove the operator from the lane so that its sink makes its final pass (e.g. delete its namespace and wait); idempotent | 0; failure puts the lane `down` | 15 min |
| `transcripts` | end of every build check; after every teardown | read-only, on the host: the sink run is there and every incident with an outcome has its transcript | 0; 1 with `no sink: ...` or `transcripts missing: N ...` | 2 min |

## Preflight

`sdobench-bench preflight --root R [--spec FILE|DIR ...] [--max-load N] [--allow-memory-diag S ...]` runs in 1-5
minutes before any lane is built (default specs: `<root>/specs`) and prints one `PASS`/`FAIL` line per check per
host; the exit status is nonzero on any `FAIL`. It reads no Secret or credential value. Hosts run in parallel.

| check | what it does |
|---|---|
| `credential[spec,..]` | one tiny `claude -p` / `codex exec` call in `sdo-responder:<image_tag>` with the spec's provider, model, effort and credential file, as the agent pod makes it: the file mounted read-only where the pod mounts it (`/sdo/credentials/.credentials.json` or `auth.json`) and copied into the CLI's home, never printed, with the agent's extra environment (`settings.config.agent.extra_env`, e.g. a Vertex backend's `CLAUDE_CODE_USE_VERTEX=1` and `GOOGLE_APPLICATION_CREDENTIALS`), on each host; quota, expiry and a missing file show here |
| `sink-claude-transcripts` | the pinned hooks checkout's `benchmarks.sdobench.sink.count_rollouts` over a synthetic Claude session file |
| `proto-binding-source` | SDO's protovalidate rules over a `ProgramRun` for every binding source the pinned candidate producer can emit |
| `app-images[app]` | every image the spec's pack lists (`images.sh --list`; a pack whose script has no `--list` is not run, since its images script builds and loads, and is reported as not compared) has the same layers (`RootFS.Layers` digest) on every host that holds it: one tag naming different builds on two hosts fails, naming which host holds what. An image a host does not hold yet passes (its first lane build makes or pulls it). Locally built app images are tagged by their content (`examples/hotel-reservation`: `sdobench/hotel:dsb-<commit>-<Dockerfile hash>`), never a mutable tag such as `:dev` |
| `kind-node-image` | the node image each host's lanes get (`KIND_NODE_IMAGE`, else kind's default and its version) is the same on every host; printed. With `KIND_NODE_PRELOAD=PACKDIR` in the host's env (and `KIND_NODE_IMAGE` pinned), `kind-lane.sh` starts the
workers with the pack's images (`PACKDIR/images.sh --list`, which the GitLab, blueprint-hotel and hotel-reservation packs implement) already in containerd, so a new lane's pods do not pull
them. The node image is unchanged (the protocol's `KIND_NODE_IMAGE`, control plane and workers alike). Each worker's
`/var/lib/containerd` is a host directory mounted into it, cloned in seconds from a template that
`deploy/node-preload.sh` builds once per host: the containerd directory of a throwaway node from the base after the
images were pulled through the registry as a node would pull them (3 at a time, about 3 minutes). The template is
`$SDOBENCH_CACHE/node-preload/templates/<key>`, keyed by a format version, the base's digest and the sorted image
list, so another base or pack image list is another template (the old one stays until deleted). A clone hard-links
the image content and layer files (never written in place) and copies the metadata databases, so it costs almost no
disk; `kind-lane.sh down` removes it. Per-build images (the operator's) are not in it and come through the registry
as before. Each lane writes `<kubeconfig>.node-image` (JSON: the template key, each node's image and image id).
The preload root (`SDOBENCH_PRELOAD_ROOT`, default under `$HOME/.cache/sdobench`) must be on a local disk that can hold overlayfs layers: on NFS the
workers mount it but every pod fails with "invalid argument". `kind-lane.sh` runs `node-preload.sh check` (a real overlay mount there) first and
stops the lane up with the reason, rather than making a broken lane.

With no template and `KIND_NODE_PRELOAD_BUILD=off`, or when a build or clone fails, the lane is made as without it;
by default the first lane on a host builds the template, and `deploy/node-preload.sh ensure BASE IMAGE...` builds it
ahead. Preflight (`kind-node-image`) compares the base, which is the node image on every lane.

### States

Five states; everything else is an interval in `lanes/<lane>.timeline.jsonl` (teardown, app, prepare, check, run,
settle, collect, safety, recover).

A running step also writes `phase.json` in its step directory when it enters a phase (a hook verb, `cluster-up`,
`images`, `app`, `app-health`, `check`, `gate`, `window`, `undo`, `settle`, `safety`, `residue`, `recover`; `gate`, `window` and
`undo` come from `sdobench run`'s own lines, and `undo` covers the tail and the verify). The manager's probe reports it
and keeps it in `lanes/<lane>.json` (`step.phase`), so it is at most one pass (10 s) old. Display only: nothing
decides on it; a host binary from before phases reports none.

- **building** (counted against the host's `max_builds`; starts only below `max_load5` and above `min_free`):
  first the pre-flight: the pinned `sdobench pack load --pack <app>` (the spec's `app` is a path inside the pinned
  checkout, so an absolute path or a typo is the usual cause) must load the pack, else the build fails at once, before a
  cluster is made, naming the pack and SDOBench's reason (`config` in the step's result; the cluster is not marked for
  recreation); a pinned SDOBench that predates `pack load` is not asked twice. Then the teardown path for the operator last prepared on the lane (whatever experiment), the cluster made anew when
  needed (above); `sdobench recover` (exit 2 means another SDOBench holds the lane, waited out up to 30 minutes; exit 3 means its input cannot work, a pack that is missing or does not parse, and fails the step at once with the reason instead of retrying; exit 1 means the undo failed and takes the lane down), a fresh app copy (`sdobench app down` and `up`), the app's own health (`sdobench check --clean` on the bare app,
  tries of `ready_for` until one is clean or `ready_timeout` passed: the operator is restored only on an app that was
  clean without it, else the build fails with `app not clean`), `prepare`, then the build's own
  check: tries of `ready_for` (`sdobench check --clean`, `idle` polled every 10 s) until one is clean or
  `ready_timeout` passed, then the sink proven on the host (`transcripts`). `max_build_failures` failed builds in a row (hosts.yaml, per host; default 2: a failed build of a large app costs
  20 minutes or more of a lane, and a lane that failed twice on a contended host rarely passes the third time), or a failed teardown, put the lane `down`.
- **ready**: built, the next run of its sequence may start.
- **running**: `sdobench run --skip-reset --ready-for --ready-timeout --ready-cmd '<hooks> idle'` (the gate is inside
  the run and re-polled right before the prepare step or inject), then settle (`idle` twice in a row, at most until
  `cap` after the inject), `collect` (always), and the safety check: `sdobench recover`, then `active-instance` (any step left) must
  say false (one `undo-instance` is tried), else the lane goes `down` with "fault still active"; then the
  cluster-scoped residue check.
- **free**: unbound; an idle operator left on it is torn down (release), or its cluster deleted (above).
- **down**: out of use with a reason. After 10 minutes the manager resets the lane itself (recreated when the host makes its clusters; `auto-reset n/2` in the reason), at most twice in a row (a good build clears the count).
- **retired**: still down after its automatic resets; the reason says why, and `lane reset` brings it back. A lane that leaves `hosts.yaml` logs `-> retired left hosts.yaml` and its files move to `lanes/retired/`, so lane-time totals from `bench.log` stop at that line.

A lane's `prepared` record is trusted only while its cluster exists (`kind get clusters`, else the API's `/readyz`; not
probed on a host with no `cluster_up`). A build or release that finds the cluster gone drops the record: the build makes
the cluster and starts from nothing, the release counts as done. A failed `cluster_up` clears the record, and waits on
the cluster (operator idle, app health, another SDOBench's lane lock) end with "cluster ... no longer exists" when it
goes away.

## Runs

`run-id` = `<fault-slug>-q<sequence>-r<position>-a<attempt>`; the queue is never stored: it is the runs the spec
implies without a terminal `run.json`. Outcomes: `done`; `invalid` with a reason (`capped: <idle reason>`, `lane
lost: <why>`, an sdobench invalid reason such as `inject failed`, `host interference` (set by `results`), `sequence
broken: <reason>` for the positions after a broken run); `dropped` (removed while queued). A failed gate is a lane
event, not a run outcome: the first run of a sequence stays queued and the lane is rebuilt (two not-ready gates in a
row put it `down`); a not-ready repeat breaks its sequence (its memory is gone), which is retried from its first run
if `retries` allow. A capped run is invalid and not graded (its files are kept). Only `done` runs are graded.

Gate-time false alarms (an `alarm:` reason during a gate or build check) are counted apart from in-run false alarms
(healthy runs whose operator said something), in `results`.

## Files

```
hosts.yaml, hosts.status.json, bench.log, bench.lock, gc.request, transcripts.jsonl, recycled.jsonl, fresh-builds.jsonl, footprints.json
specs/<exp>.yaml, specs/<exp>.paused
inputs/<sha256>/                    instances files and baseline directories, by content
lanes/<lane>.json                   state, bound sequence, step in progress, operator last prepared, failure counts
lanes/<lane>.timeline.jsonl         typed intervals
lanes/<lane>.steps/<step>/          build, release and recover steps' files
<exp>/spec.lock.yaml                frozen identity and inputs
<exp>/waves.json, <exp>/gates.jsonl failed gates and build checks (reasons, alarm)
<exp>/runs/<run-id>/                run.json, record.json, sdobench.log, runner.log, hooks.log, exec/, operator/, timeline.jsonl
<exp>/not-ready/<step>/             a not-ready run's files
<exp>/results/                      runs.jsonl, report.md, grades.json, interference.json, runs.csv, meta.json (when, sdobench, --with, done runs)
```

## Restart and loss

- Steps run detached (`setsid`) on their host and hold the lane's step lock; every SDOBench call they make holds
  SDOBench's own lane lock. A manager restart or an ssh drop stops nothing; the next manager adopts finished steps and
  waits for running ones.
- A step that died (no result, lock free) is followed by a recover step: `sdobench recover` (which waits while an
  orphaned `sdobench run` still holds the lane, and keeps the in-flight marker if its undo fails), then the fault
  must not be active, else the lane goes `down`. The run is invalid `lane lost: step died`.
- A result is terminal only after its files are copied home and checked against the step's manifest (size and
  sha256); the host's staging copy is deleted only then.

### Provider eks (set by an external lane platform)

`SDOBENCH_LANE_PROVIDER=eks` is for a lane on an Amazon EKS cluster that the harness reaches only through its API. Like
`vcluster` it has no node to exec into (`HasNodes` false: node-level faults are refused, node-drain churn is off, `SDOBENCH_ENTRY_HOST`
is the entry address). Unlike it, it has an image mirror: `$SDOBENCH_IMAGE_PUBLISH` is a command that publishes a host
docker image under its declared name for the nodes to pull, so `build-and-deploy-patched-image` (`Spec.ImageMirror`) runs
there, publishing its build instead of `kind load`. Every other node-level action stays refused.
