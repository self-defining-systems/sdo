# fuzzops adapter

[fuzzops](https://github.com/self-defining-systems/fuzzops) injects incidents into a running Kubernetes app, runs an
operator for a window and grades user impact, safety, durability and diagnosis against a no-operator baseline. This
package lets SDO be that operator in its real mode: SDO deploys the app once and keeps operating it while fuzzops
injects faults one after another. fuzzops stays SDO-agnostic; it sees SDO through its generic `exec:<label>`
operator and `run --skip-reset`.


Between problems the hooks reset SDO's incidents (`sdo-operator incidents reset`): at the end of `prepare` and as the
last part of `collect` (after the run settled and its evidence is copied, before the next gate). A benchmark baseline
takes `detection.self_heal_hold: 60s` from `sdo-bench.yaml`; the hold is bound into every operability report subject.

## Pieces

- `pack.py`: from a fuzzops pack with plain manifests, the SDO application repository (manifests under `k8s/`),
  the `DeploymentPlan` (raw renderer, every workload expected) and the attached pack (same entry, journeys and
  app-specific faults; `up` only waits for the app, `down` refuses).
- `install.py` (`--journeys-file FILE` passes the free-text user journeys to `host`; without it the onboarding agent discovers them): provisions the namespaces and Secrets (credentials copied by `kubectl --from-file`, never read) and
  commits the deployment override naming the pack's manifests and runs `sdo-operator host --config sdo-bench.yaml [--config F]...` with the agent provider, model
  and effort as `SDO_AGENT_*` variables. No deployer agent runs; the detection designer and the controller do.
  `--deployer` drops the provided plan so SDO's deployer agent deploys from the repository; it requires
  `--registry-host H[:P]` (the registry its image builds push to and the nodes pull from; `--registry-insecure` for a
  plain-HTTP lane registry), and `host` refuses a launch with neither a plan nor a registry host.
- Incident notifications: an experiment points SDO's notifications (opened, alert joined, late page, closed;
  [architecture](../../docs/architecture.md#incident-notifications)) at a grader inbox with its operator block's
  `settings.config`, e.g. `{"notify": {"webhook_url": "http://alert-inbox.alerts.svc.cluster.local/"}}`; the hooks
  pass it as the experiment overlay like any key. Closed notifications carry `status: resolved`.
- `sdo-bench.yaml`: the benchmark profile, the only operator configuration file every benchmark harness passes
  (fuzzops hooks and install, the SREGym adapter and fastloop). It holds only the fields that differ from production
  defaults ([`docs/config.md`](../../docs/config.md)): `response.repair_policy: recorded-actions`. `config.py` builds
  the `--config` arguments and `SDO_*` variables and translates format-1 baseline flags.
- `observe.py`: the command of `exec:sdo`. It polls `sdo-controller-state`, prints applied plans and successful repairs to stdout (fuzzops
  records them as actions) and lifecycle notices to stderr, writes `$FUZZOPS_REPORT` from the detector findings and then from the responder's
  confirmed root causes, keeps every state snapshot under `$FUZZOPS_OUT`, and exits after closure (a fallback-paging
  watch stays for later harm episodes; see "Detector-first paging").
- `window.py`: which incidents belong to a run: detected in the window, or open at the inject with findings, causes
  or repair actions naming the faulted component by resource ref. `table.py` and `observe.py` (`--fault`) share it.
- `table.py`: SDO's table over a fuzzops-bench experiment (one column per experiment): joins the bench's grades
  (`results/grades.json`, `runs.csv`) with each run's collected outcome records (grade, bad seconds against noop and
  best-fix, lost writes, harmful actions, lifecycle times, cause class and reach, tokens and cost, auto-applied,
  repeat/first ratios per sequence, churn findings, false alarms from healthy runs and alarms while gating).
- `hooks.py`: SDO's operator hooks for fuzzops-bench (below).
- `fault_repairs.py`: per-fault repair times and who wrote them (the first operator write on a member's objects after its arrival;
  the automatic stage, a playbook the responder ran, its other writes or a source repair)
  from the write evidence `row_metrics.py` reads, then the grader's own namespace watch and state samples ([reference](../../.agents/skills/analyze-experiment/references/fuzzops-bench.md)).
- `timing_check.py`: timing completeness per run (arrival, page, repair write, recovery, each with its source) and coverage
  per arm; `--lanes` is the lanes run check (a spec's `checks`, run after collect while the lane exists) and writes
  `timing-check.json`.
- `cellevidence.py` / `capture.py`: the per-cell evidence manifest and validator (below); `capture.py` takes build identity, host load, the Prometheus/Jaeger stores for the window and all application and control pod logs at collect time.
- `vanilla.py`: the plain Claude Code subject: stock Claude Code, paged once at the first harm onset
  (`FUZZOPS_TRAFFIC`'s `first_bad`) with the inject's 25 minutes, and never again; later harm in the window pages no
  one. `pages.jsonl` holds that one page and `done.json`'s `pages` is always 1. "Claude plus alerting" is the
  separate ablation of SDO without its responder, not this arm.
- `external.py`: the plain Claude arm (`vanilla.py`) around any agent command (`settings.external`: `command`, `label`, `model`), called with
  the external-agent contract of `benchmarks/sregym/fastloop/README.md` (`--phase incident` only, never `--state-in`).
  The command confines its own agent, stops it at `--deadline-epoch`, and adds `incident/transcript.jsonl` (Claude Code
  JSONL, shell calls as `Bash`) and `incident/usage.json` to its result; a missing one makes the row's evidence
  incomplete. Host setup: `hook_command` entry `external: ... python -m benchmarks.fuzzops.external`.
- `view.py`: the dashboard view of a collected run (`operator/view.json`, below).

## fuzzops-bench hooks

[fuzzops-bench](https://github.com/self-defining-systems/fuzzops) (fuzzops repository) schedules experiments on lanes
(one kind cluster each), gates every inject on the app's journeys and the operator's `idle`, caps each run, grades only
done runs and writes everything under one results directory (layout: `.agents/skills/analyze-experiment/references/
fuzzops-bench.md`). It runs `uv run -q python -m benchmarks.fuzzops.hooks <verb>` in the pinned SDO checkout:

| verb | does |
|---|---|
| `check` | no cluster access: `baseline.json` well formed, its namespace is `FUZZOPS_NAMESPACE`, the render matches its sha256, the bundle has the branch at the commit |
| `prepare` | plain-manifest pack from the live app (the namespace's one Helm release, Jobs and namespaces dropped, the pack's other files beside `manifests/`; or the pack's own `manifests/`), refuse a render that differs from the baseline's (key order, document order and null-valued keys ignored), attached pack in `$BENCH_LANE_DIR/pack`, `go build` of `sdo-operator`, `kind load` of `sdo-{controller,responder,script-tools}:<image_tag>` on the workers, namespaces and credentials (`--from-file`), node image digest names, the bundle branch cloned as `main`, production `install-existing --config sdo-bench.yaml [--config $BENCH_LANE_DIR/sdo-config/baseline.yaml] [--config $BENCH_LANE_DIR/sdo-config/experiment.yaml]` with `SDO_AGENT_PROVIDER`, `SDO_AGENT_MODEL`, `SDO_AGENT_EFFORT` from the settings and always `SDO_EVIDENCE_HOST_PATH=$BENCH_EVIDENCE_NODE SDO_EVIDENCE_RUN_ID=$BENCH_EVIDENCE_RUN` (either unset: fails before any work); the argv and variables are kept as `install-existing-args.json` and `install-existing-env.json`. An operator left in the control namespace is removed first. After the install, when the pack's app.yaml has `seed:` the hook waits for every Deployment and StatefulSet to finish rolling out (adoption re-deploys the app and restarts it) and runs the pack's seed script (`run_seed`; the attached pack carries it, so `fuzzops app seed` works too), before the operator reset. Last stdout line: `{"pack", "operator_version", "memory"}` |
| `idle` | two kubectl reads: controller pod (`job-name=sdo-controller-run`) Ready, `sdo-controller-state` written within 60 s (newest managedFields time; every controller step advances `step_count`, so a live controller writes it), and no open incident (any incident, the cell's own or not), responder dispatch under way, pending closure or queued reflection. Busy reasons: `alarm: incident open <id>`, `busy: ...`, `down: ...`, `stale: ...`, `blind: ...`; `busy: startup baseline pending (bound T): ...` renders the controller state's `startup.holders` (what held the start-up period's last pass: firing openers, batched findings, unevaluated openers, warm-up, or since when it has been healthy). Before an inject only, every evaluated data store must have a promoted baseline (the controller log; a restarted controller, also after an accepted upgrade, adopts its persisted baselines on its first evaluation and logs them again), waited for at most 600 s per run; an expired wait answers idle on every poll until the run ends. After the inject (`watch` started for this run, or `BENCH_OWN_DETECTED_AT` set: settle and the window end) and for a teardown (`BENCH_IDLE_FOR=teardown`, the release's idle before the operator is deleted) store baselines are not waited for; `collect` and the lane verbs end the run |
| `watch` | `observe.py` on the control namespace with `--fault $BENCH_FAULT` (none for a healthy run); no PVC snapshot (the sink carries the evidence) |
| `collect` | best effort into `BENCH_OUT`: `memory/.sdo/{outcomes,playbooks,corpus,lib}`, `controller-state.json`, `controller.log` since the inject (from the cluster), and from the host sink only `evidence/` (the interval's incidents and lifecycle tasks, relative paths kept, with their `index.jsonl` records) and `transcripts.json`; then `view.json` and `view/transcripts/` (below); last the operator reset between problems, `sdo-operator incidents reset` (open incidents close as RESET with no learning credit, memory untouched; receipt `incidents-reset.json`), so the next run's gate starts clean; `collect.json` |
| `swap` | `settings.dev_mount` lanes only: project the hooks checkout's Python sources (`benchmarks/devswap`, the benchmark-neutral swap core this verb calls with its own golden, seed and record steps) over the lane's running controller without restarting it, retire the idle responder standby so the next one imports them, and fail unless the lane is still the baseline's (accepted head = the baseline commit, clean tree, no outcomes) with an idle operator. A changed `sdo/operator` is carried by a binary built once per source tree per host (`SDO_BINARY_CACHE`; static, from committed sources) and one controller restart, skipped when a later step of the swap (lane reset, seed import, tree preparation) restarts the controller anyway; a step that fails after the binary was placed puts the previous binary back and records what the lane runs; every step that stops the controller starts it again; a seed (`operator.seed`) replaces the lane's own tree preparation: `devswap.seed` prepares the seed's memory on the host first (`sdo-operator prepare-tree` on a clone of its bundle, the controller still running, cached per seed commit, binary and install settings in `SDO_PREPARED_MEMORY_CACHE`, default beside `SDO_BINARY_CACHE`), then stops the controller once, imports the prepared bundle, applies its config overlay and starts it; stopping the controller also frees its 60 s leader Lease (the killed process cannot), so the next one does not wait it out; with a new binary the swap also warms the lane's Go build cache for the new tree (`devswap.warm`: once the tree is on the mount, a short pod made from the controller Job's own pod template runs the new binary's `sdo-operator warm-build` with the controller's arguments, i.e. the compiles a controller start does, executables discarded, on the controller's own cache volume; the first stop of the controller joins it, so it overlaps the swap's other steps, and the restart only links; a failed or overlong warm is logged and never fails the swap, `python -m benchmarks.devswap swap --no-warm-go-cache` skips it); the receipt's `phases` gives the seconds of each step (binary, project, warm_start, standby, golden, tree or seed with its `seed.*` steps, finish, restart, and `warm`: the seconds the swap waited for the warm). A changed `sdo/contracts` is carried the same way when it only adds to the contracts `prepare` recorded in `prepared.json` (`contractdiff`: new fields, messages, enum values, services, methods, files; decided from the generated descriptors); a removal, renumbering, rename or type change is refused, as is a lane that recorded no descriptors. Refused, with the cause and the way out in the message, when the image build files (the Dockerfiles, `model_cli_requirements.json`, the image scripts) or the dependency locks differ from the revision `prepare` ran (baked into the base images: take the full build). Last stdout line as `prepare`  Before it hands the lane over it verifies the data stores against the golden copy's fingerprint (`fuzzops app verify`); a store mismatch (`StoreMismatch`: fuzzops' verdict that the stores are not the golden copy's) forces a full restore and a new proof, at most twice (a restore whose own check raced a settling app is retried: `GOLDEN_RESTORE_ATTEMPTS`); any other failure (no golden copy, a controller that does not start) is not retried; a lane that still differs fails the claim, naming the last difference. A redis cache set the pack lists in `checksum_keys` may gain members (the app's own writes) but not lose the golden copy's. |
| `snapshot` | On a prepared, idle lane: pause the controller (maintenance window), take the app's golden copy with `fuzzops app snapshot` (objects and volume tars into `$BENCH_LANE_DIR/app-golden`), resume and wait until idle (an operator still busy then, typically with an incident the copy's own app restart opened, gets the incident closed and the lane put back (real `fuzzops app reset` against the kept copy, prepared repository, controller restart) before the snapshot is done; the manager's `snapshot` hook has no entry in its timeouts, so the 1 h default applies, so no outcome lands after the copy and moves the accepted head every claim asserts). Run once per lane, before any claim. The copy records the stores' fingerprint and is refused for an app that differs from the lane's fresh deploy (`$BENCH_FRESH_FINGERPRINT`); a snapshot that fails leaves no golden copy, except one whose only failure is the operator not being idle after a whole copy (`SnapshotNotIdle`): that copy stays and the last stdout line is `{"golden": "kept", "not_idle": why}`, which the manager reads (it waits for the operator to be idle and never claims a lane before). Needs `FUZZOPS_BIN` with `app verify` |
| `reset` | Return a used, prepared lane to the state `prepare` left, keeping the images and installed objects: end any incident and the responder standby, suspend the controller Job (the process caches its accepted commit, so the repository is never moved under a live one), put the accepted repository on its volume back at the prepared head, `fuzzops app reset` the app to its golden copy (fails unless every object hash and volume tree equals it), resume the controller, and fail unless the repository equals the recorded prepared state and the operator is idle. A failure means rebuild the lane. Measured on the GitLab pack: about 160 s (app 63 s, controller restart about 90 s) from a lane with an open incident, a learned commit and a damaged app. Last stdout line as `prepare` plus `reset_s` and the app receipt |
| `teardown` | delete the control namespace with `--wait` first (its Pods get SIGTERM, so the evidence sidecar runs its final pass), then the `sdo-admin-<control namespace>` ClusterRole and binding; never the app namespace. The bench waits for `idle` before it; `idle` and `teardown` first check that the control namespace and controller Job exist, and a vanished operator answers `idle` with `gone: operator already gone (...)` (exit 1), which ends the wait at once (teardown logs it and removes what is left) |
| `transcripts` | read-only, 2 min, only `$BENCH_EVIDENCE_HOST/$BENCH_EVIDENCE_RUN` on the host: exit 0 when `layout.json` has schema `sdo.evidence/v1` and every `incidents/*/` with a `ledger.json` holds a `rollout-*.jsonl` (anywhere below it) unless no agent ran; else exit 1 with `no sink: <why>` or `transcripts missing: N (<short ids>)` first. The bench runs it at the end of every build check (the lane is not ready until it passes) and after every teardown (a failure is recorded; the reset proceeds) |

### Lanes without a host mount (provider `vcluster`)

A host with `provider: vcluster` (fuzzops-bench) makes each lane a virtual cluster on a shared cluster: no kind node, no
host mount. The bench sets `BENCH_LANE_PROVIDER=vcluster` and `BENCH_EVIDENCE_MODE=pull`, and the hooks adapt:
`prepare` pushes `sdo-{controller,responder,script-tools}:<image_tag>` to the shared registry (`BENCH_REGISTRY` up, push,
ref) and passes the `localhost:<port>/...` names to `install-existing` (no `kind load`, no node image digest names); the
evidence sink is a PersistentVolumeClaim `sdo-evidence` of the control namespace (`SDO_EVIDENCE_VOLUME`, not a host
path). `collect` and `transcripts` first copy the sink run directory to `$BENCH_EVIDENCE_HOST/$BENCH_EVIDENCE_RUN`
through a throwaway pod that mounts the claim (`sink.pull_run_dir`), and `teardown` stops the operator's workloads
(the sidecar's final pass), pulls, and only then deletes the namespace; a failed pull is logged and the teardown goes
on. Everything that reads evidence still reads the host copy only.
`settings.dev_mount` works there too: with no node directory the projected tree (and the operator binary) is pushed into the
`sdo-evidence` claim under `.dev` (`sink.push_paths`, a throwaway pod) and the pods mount it by subPath
(`SDO_DEV_MOUNT_CLAIM`); `swap` empties the source directories in place and pushes again, so running pods see the change.

### Lanes on EKS (`BENCH_LANE_PROVIDER=eks`)

An EKS lane is reached only through its API, so it takes the pulled-evidence path above (`sink.pull_mode` is true for
provider `eks` as for `vcluster`) and `eks.py` adds the rest. The lane platform sets `BENCH_LANE_PROVIDER=eks`,
`BENCH_IMAGE_REGISTRY` (the account's ECR host; optional `BENCH_IMAGE_PREFIX`, `BENCH_IMAGE_MIRROR_PREFIX`,
`BENCH_IMAGE_TAGS=k=v,...`) and `BENCH_ENTRY_HOST` (a node address the host reaches; the hooks and the workload adapter export it as `FUZZOPS_ENTRY_HOST`, which wins when set). `prepare` then
needs no `FUZZOPS_KIND_CLUSTER`, refuses a cluster whose default StorageClass does not wait for the first consumer
(`eks.storage_problem`; an EBS volume must be created where its pod runs), pushes `sdo-{controller,responder,script-tools}`
to ECR through `benchmarks/lanes/eks.py` (`Ecr`, `pin_image`) and installs them by digest. Everything else is the
kubectl path every lane uses: `idle`, `watch`, `collect`, `teardown`, the golden copy (`fuzzops app snapshot|reset`
copy volumes through pods) and `swap` (the dev tree goes into the evidence claim). The host builds the images, so it
needs `docker` and `aws`. Faults whose steps need node access (`NodeLevel` actions: cgroup throttling, patched-image
builds) are not for these lanes; `python -m benchmarks.fuzzops.eks_faults` derives which from a fuzzops checkout.

The workload side of an EKS lane is `workload.py`, a lanes workload command that hands every verb back to the built-in
fuzzops workload (`WORKLOAD_BUILTIN`) and, on an eks lane, gives `app-up images` a `kind` command that publishes the
pack's images to the ECR mirror under their declared names (no kind node to load into) and answers the `footprint` verb
(GitLab: 8 cores, 30Gi). Spec: `workload: PYTHONPATH=<sdo checkout> uv run --project <sdo checkout> python -m benchmarks.fuzzops.workload`
(its pinned workload checkout stays the fuzzops one).

`BENCH_OPERATOR` names the baseline directory and the settings (`model`, `effort`, `provider` default `codex`,
`image_tag` default `fz-<revision[:8]>`, `dev_mount` (default false; needs `image_tag`: the base images) runs the pods from those images with the checkout's Python sources and the host-built `sdo-operator` projected from `$BENCH_EVIDENCE_HOST/.dev` (`SDO_DEV_MOUNT`, `SDO_DEV_MOUNT_PATH`) so a revision needs no image build, `auth_file` default `~/.codex/auth.json`, and an optional `config` object: an
operator config overlay passed after the baseline's; it may not set `agent.provider`, `agent.model`, `agent.effort`
or `evidence`, which the hook sets). The operator images must already be
built on the host (`scripts/build_sdo_images.sh`); `prepare` fails clearly when one is missing.

### Detector-first paging

FuzzOps SDO fault rows give SDO's detectors 120 seconds from the first harmed user request to open an
incident. If no incident has opened, the
watch hook sends one namespace-only user report through the controller's normal paging inbox. The controller keeps
evaluating detectors, joining alerts and verifying recovery. The clock starts at the first bad second in
`FUZZOPS_TRAFFIC` (the AWS arm's rule); with no harm there is no page. This requires a FuzzOps pin that publishes that stream. Set `settings.fallback_page: false` to
disable the fallback or `settings.fallback_page_seconds` to change the delay. Healthy runs send no fallback page.

The same holds for every later harm episode, since SDO keeps watching: episodes are `repage.Harm`'s (a bad
second after 15 s without one starts a new one), and an episode SDO did not page itself for (an own incident opened
after the previous episode's last bad second, or after the inject for the first) gets the same generic page, under a
new inbox id, once its delay has passed and no SDO incident is open. A later episode is paged only while it still goes
on and the traffic stream is live; at most faults + 1 episodes are paged per row, SDO's own
pages included (`repage.page_limit`). The watch therefore stays after its incident closes, standing by
(`FUZZOPS_STANDBY`, so FuzzOps' early stop applies) while SDO is idle and no page is pending, and ends when no further
page can come, the window is over or the traffic stream stalls. `sdo-page.json` and `collect.json` list every episode
(`episodes`: `at`, `since`, `sdo_page_at` when SDO paged itself, `fallback_id` and `fallback_page_at` when the harness
did, `open_incident` when an SDO incident was already open in the episode before the page) and `page_limit`;
`row_metrics` reports `harm_episodes`, `self_paged_episodes`, `external_pages`, `external_page_at` and
`external_pages_after_open_incident`.
The explicit `settings.harness_page` arm uses its fixed schedule.

### Baselines

A baseline directory (outside the repository, in sdo-exp) holds the accepted memory as a Git bundle, the render it was
made on and `baseline.json`:

```json
{"format": 2, "namespace": "<app ns>", "control_namespace": "<optional, default <ns>-sdo>",
 "application": "<optional, default ns>", "bundle": "memory.bundle", "branch": "<branch>", "commit": "<40 hex>",
 "render": "<relative path>", "render_sha256": "<hex>", "objective": "<health objective>",
 "config": {"response": {"max_loops": 5}}, "sdo_revision": "<commit it was made with>"}
```

Paths are relative to the directory. `config` is the operator config overlay the lane ran with beyond
`sdo-bench.yaml` (usually `{}`); keys the hook sets (`agent.provider`, `agent.model`, `agent.effort`, `evidence`) are
refused. A format-1 manifest (`controller_flags`, pre-config `install-existing` flags) is translated to `config` when
it is read: each known flag maps to its key (`--response-timeout` to `response.timeout`, `--frozen-memory` and
`--watch-only` to `mode`, ...), and a flag without a key, or one the hook sets, is refused with its name. The memory
names its namespaces, so a baseline restores only into its own namespace. `python -m benchmarks.fuzzops.hooks baseline
--kubeconfig F --context C --namespace NS --out DIR [--objective ...] [--branch B] [--pack P] [--config JSON]`
archives a running lane's accepted memory (the controller's application repository bundled at its HEAD, which is
detached, as branch `B`, checked against the HEAD read separately) and its live render
as a new format-2 baseline. Never commit baseline data into this repository.

An install whose memory has no validated initial `health_judge` commit for its application inputs (a curated
baseline) runs the health judge, an agent turn of minutes, before the controller finishes starting, on every row.
`python -m benchmarks.fuzzops.judged --baseline B --from C --out DIR` writes `B` at the judge commit one install of it
made, read from memory collected after that install (`C`: a run's `learned-baseline`): same render, namespace,
objective and config. It refuses memory whose commits since `B` are not install-time publications (`health_judge` or
`upkeep`, memory files only). Installs of the judged baseline run no judge.

## Fresh install (to make a baseline)

Experiments run through fuzzops-bench and the hooks above. A fresh install (deployment plan, detection
designer) only makes new baseline memory; archive it with `hooks baseline` once it is accepted.

```bash
python -m benchmarks.fuzzops.install --pack <fuzzops>/examples/<app> --work <dir> --namespace <ns> \
  --control-namespace <ns>-sdo --objective '<health objective>' --controller-image sdo-controller:<tag> \
  --responder-image sdo-responder:<tag> --operator-binary <sdo-operator> --kubeconfig <kubeconfig> \
  --model gpt-6-luna --effort xhigh [--config <overlay.yaml>]
export FUZZOPS_EXEC_CMD_SDO="cd <sdo> && uv run python -m benchmarks.fuzzops.observe --control-namespace <ns>-sdo"
fuzzops run --pack <dir>/pack --namespace <ns> --skip-reset --operator exec:sdo --fault '<instance id>' --window 600s
```

Baselines (`noop`, `codex`) run on a copy of the same pack deployed by fuzzops itself in another namespace of the
same cluster, so SDO never sees their namespaces.

## Harness-paged arm (diagnosis decoupled from detection)

`settings.harness_page` in the operator block (`true` = B1's schedule, or `{after, check_after, check_duration, rate}`
seconds) pages SDO's responder from the harness the way the vanilla baseline B1 is paged. `watch` (`observe.py --page`)
starts `page.Pager` at its start (about the inject): at `check_after` (20 s) a `check_duration` (10 s) `fuzzops check
--trace` (binary: `FUZZOPS_BIN` or `PATH`; entry URL: `BENCH_PAGE_ENTRY`), at `after` (30 s) one incident through the
external-incident inbox (`sdo-external-incident` ConfigMap) whose message is B1's page: failing operations with a sample
error and counts, the operations that still work, how to try one (`page.py`; `page.json` and `page-live-check.txt` land
in `$FUZZOPS_OUT`). The hook installs SDO with `mode: external` and `response.external_clues: true` (`OperatorBlock.
effective_config`; the experiment's `config` may not set `mode`): detectors, synthetic traffic and the state baseline keep
observing and `sdo detect` serves the candidate view, but their findings never open, join or close the incident; the
responder's completion closes it (frozen memory). Page to first write and page to fixed are measured from the
page time in `page.json`, comparable with B1.

## AWS DevOps Agent baseline

`devops_agent.py` is a lanes subject built on `vanilla.py`'s lane side (same page text, harm-onset wait, ServiceAccount,
sandbox and 25-minute cap). The service only recommends, so a row has a diagnosis (`diagnosis.json`, `$FUZZOPS_REPORT`),
a plan (`plan.json`) and the result of running the plan's `prepare` and `apply` commands unchanged (`apply.json`: stops
at the first failed apply command; text steps are counted as `manual`). `task.json`, `executions.json`, `journal.jsonl`,
`usage.json` (execution spans at list price, no tokens) and `space.json` (Agent Space assets, account counters) are the rest
of the evidence. Settings: `window_seconds` and `devops_agent: {region, lanes: {<lane>: {agent_space_id, cluster}}}`, one
Agent Space and EKS cluster per lane. `prepare` refuses a vcluster lane (the service reads EKS clusters only) and an Agent
Space with directed actions on. The hooks never create or configure AWS resources; they start and cancel investigations,
which are billed. A task the service linked or skipped, or that failed, is a problem (no row).

Optional `devops_agent.paging: {"mode": "alarm", "fallback_seconds": 120, "event_channel_association_id": "<uuid>",
"relay_ledger": "<abs path>"}` (mode `harness` or no block: today's behaviour). In alarm mode the hook creates no task at
onset; it polls `list-backlog-tasks` for the earliest task of that event-channel association created at or after the
inject time and follows it. With none by `first_bad + fallback_seconds` it pages as the harness does (`page.json`, only
written then) and follows that task; alarm tasks arriving later are recorded, not followed. `paging.json` records
`paged_by` (`alarm`, `fallback`, `harness`), the alarm name and transition from the relay ledger (JSON lines keyed by
`incident_id` = the task's `reference.referenceId`), and `late_alarm_tasks`; `done.json` carries `paged_by`.

`journey_alarms.py` is the lane host side of alarm paging, outside the hooks: `publish` tails the per-request journey
outcomes FuzzOps appends to `$FUZZOPS_JOURNEY_OUTCOMES` and puts 10 s `UserJourneys` `Requests`/`Failed`/`Latency`
metrics (dimensions `Lane`, `Journey`); `apply`/`teardown` own one failure-ratio alarm per journey
(`<lane>-journey-<journey>`), the default-bus rule on their ALARM transitions and its SQS queue; `relay` sends each
transition once to the Agent Space's HMAC webhook (incident id sha256 of alarm ARN and transition time) and writes the
relay ledger the hook reads. Nothing on these paths names a fault, position or grade.

## Cell evidence manifest and validator

`collect` writes `operator/build.json`, `host-load.json`, `observability.json` (receipt: `prometheus`, `jaeger`, `applogs`
each `ok`/`absent`/`empty`/`error`) and `observability/prometheus.jsonl.gz` (consecutive `{metric, result}` chunks for each metric: every
series over the window, 5 minutes of lead), `observability/jaeger.jsonl.gz`, `applogs/<ns>/<pod>.log.gz` (per run at most
96, 32 and 64 MiB; a capture over its bound is an error, never cut). **Every run captures its own window**, each position of
a commit series too (from where the series' last verified capture ended, at most 20 minutes back), so the cost is the
window's, not the series', and position k is on disk before position k+1 starts. A file appears only once it was read back:
whole, not empty, and (Prometheus) with samples from the run's start to the window's end; a store whose data begins later
(its pod was replaced) is an error, named. `empty` is a store that ran through the window and holds nothing for it: accepted
of Jaeger (the application sends no traces), a problem for Prometheus and the logs. Prometheus capture plans metric batches and flushes one slice at a time. Queries are bounded by
the server sample budget and run one at a time.

Every part of `collect` ends by its share of `BENCH_VERB_LIMIT_SECONDS` (`COLLECT_BY`), and the manifest on disk says
`collect did not finish` until the real one is written, so a slow or killed collect is an incomplete cell. The hooks
declare `verify-evidence`, which answers the manifest validator's problems (waivers count), so the platform holds the lane of
any run that is not complete (`benchmarks/lanes/docs/contract.md`, the evidence rule) and asks again; a later check collects again
first. A store too ill to be
queried can still be copied out (`kubectl -n <control> exec deploy/sdo-prometheus -- tar -C /prometheus -cf - .`) before its items
are waived. Then
`cellevidence.write_manifest` writes `operator/evidence-manifest.json` (`sdo.cell-evidence/v1`: build and spec identity,
the grader's journeys per second and window/tail bad seconds, per-incident timelines with dispatch, first agent change,
health cleared, verified, playbook evaluated/applied, closing-turn dispatch/end/duration/cost, learning decision,
responder usage; every agent session with its raw JSONL and sub-agent sidechain paths; one item per evidence file).
The validator fails the cell as `evidence incomplete: ...` (a missing or truncated item, a session without its file, a
sub-agent without its sidechain, a missing closing-turn cost or apply timestamp) and **the operator reset waits**: the
incident stays open until `python -m benchmarks.fuzzops.hooks validate` (`BENCH_OUT`) passes and resets, or
`operator/evidence-waiver.json` (`{"waive": ["<item prefix>"], "reason": "..."}`) waives named items.
`python -m benchmarks.fuzzops.cellevidence backfill|manifest|finish <exp dir>` audits, rewrites or (batch end) validates
all cells and only then runs `benchmarks.sregym.analysis all`; `trial <dir>` applies the session and sub-agent rules to
an onboarding trial directory (`transcript*.jsonl` plus `session-dir/`). Incident directories from before the cell's inject with no ledger (late writes of an earlier cell's incident) are left out of the cell's copy and of the manifest (`excluded`); ledger-less, unsealed ones detected inside the cell are incidents still open at collect (`open_incidents`; sessions checked, no ledger demanded). When the fuzzops-bench hold clears it runs the `reset-incidents` verb (the reset collect skipped). Evidence stays in the run directory; diskwatch
must not prune `operator/`.

## Dashboard view

`view.py` writes what the fuzzops-bench dashboard shows for a run: `operator/view.json` (`fuzzops.view/v1`, contract in
the fuzzops repository's `docs/bench.md`) and redacted `operator/view/transcripts/*.jsonl` (`fuzzops.transcript/v1`).
`collect` calls `view.write(dest)` last as the `view` part (a failure is recorded in `collect.json`, never raised);
`uv run python -m benchmarks.fuzzops.view RUN_DIR [RUN_DIR ...]` regenerates both for existing run directories and
rewrites nothing else. It reads only the collected copy (`evidence/`, `memory/.sdo/`) and the run's `run.json` /
`record.json` for the inject time and the run's incidents (`BenchRun.pick`; every incident of the copy without them).

- `summary`: incidents, outcome, cause class, reach, auto-applied, responder tokens, reflection decision, learned count.
- `events` (lanes `detect`, `stage`, `act`, `read`, `close`, `learn`) come from the ledger and outcome document and,
  for the agent's own Kubernetes calls, from the mirrored recording `incidents/<d>/api-history/events.jsonl` (present only with `agent.recording: true`; `sdo-bench.yaml` sets it false) (about 60
  lines in `view.py`, no production import): one `act` event per write (`api-patch Deployment/api: <changed field
  paths>`, `(failed 403)`, `(refused: scope_read_only)`, `(open)` while unfinished), per exec or attach (spanning the
  session, redacted command) and per port-forward; one `read` event per minute that had reads
  (`42 reads: get pods ×30, list events ×12`). When an incident has a recording, the repair-actions loop keeps only the
  kinds Go issues itself (`program-plan`, `run-script`, `mitigation-menu`, `sdo-mitigate`), so a write is not drawn
  twice; without one (older runs) every repair action is drawn. Panels are the incidents table, repair actions, one
  transcript per responder and reflection turn, and what the reflection learned.
- Transcripts come from Codex `rollout-*.jsonl` `response_item` entries only, split at `task_started`; a turn whose
  prompt is about reflection is the reflection transcript. Codex runs carry no reasoning summaries today, so reasoning
  shows as "reasoning (not summarized)".
- `redact()` runs on every written string: secret-named key values, bearer/basic credentials, JWTs, API-key prefixes,
  PEM blocks, base64 data fields and the session's `creator_user_id` / `creator_account_id`. It errs on the side of
  redacting (a key such as `secret_namespace=x` loses its value). `hide` keeps the raw rollouts, `model_io` and the
  controller log from being served next to the transcripts.
- Limits live in the dataclasses (`__post_init__`); `write` clips and caps so the file is always valid.

## Evidence sink

Every fuzzops-bench lane has one, always (`sink.py`). The bench mounts a host directory (`BENCH_EVIDENCE_HOST`, never
cleaned by the bench) on every kind node at `BENCH_EVIDENCE_NODE` and names the sink run `BENCH_EVIDENCE_RUN`
(`<exp>-<lane>-<build step id>`, constant for the build). `prepare` installs SDO with that node path and run ID, so
rollouts, task records and broker ledgers reach `$BENCH_EVIDENCE_HOST/$BENCH_EVIDENCE_RUN/` while the run goes (at most
10 s behind; the SIGTERM pass of `teardown` flushes the rest). `transcripts` and `collect` read only that host
directory. `collect` copies an incident when it was detected, verified, acknowledged, reflected or sealed in
`[BENCH_INTERVAL_START, BENCH_INTERVAL_END]` or was open during it (an incident without a ledger: when its files changed
since the start), and a lifecycle task sealed or written in the interval. `transcripts.json`:
`{"incidents": [{"id", "outcome", "agents_ran", "rollouts"}], "rollouts", "missing": [ids with an outcome and an agent
run but no rollout]}`.

An incident needs a rollout only with evidence that an agent task was dispatched for it (`sink.agents_ran`): the
ledger records a `responder_session_id`, usage, a response loop or a closing turn (a reflection dispatch or result Go
did not make without a turn), or the incident directory holds what a dispatched worker leaves (`startup/`,
`startup-workers/`, `usage/`, `claude/`, `codex/`, `checkpoints/`, `model_io/`, `scratch/`, `*.jsonl`). Nothing else
counts: an incident that is open, unclosed or ledger-less, and a closure's `resolution_path` or `dispatched_at`, which
a watch-only controller also records. So a watch-only run owes no rollout, session or usage. With `frozen_memory` the
outcome document is only in the ledger, and the cell manifest does not demand a committed one.

For a manual `install`, pass `--evidence-sink-host-path <node dir> [--evidence-run-id <id>]` (set as
`SDO_EVIDENCE_HOST_PATH` and `SDO_EVIDENCE_RUN_ID`) so SDO's trajectories, task records,
ledgers and usage are mirrored out of the control namespace while the run goes (layout: `docs/architecture.md`,
"Run evidence sink"). On kind the directory must be a node mount made when the cluster is created, for example
`extraMounts: [{hostPath: <sdo-exp run dir>/evidence, containerPath: /opt/sdo-evidence}]` with the host directory
`chmod 0777` (the sidecar runs as uid 65532). Deleting the namespaces then leaves `<host dir>/<run-id>/` intact.

## Rules

- Production code under `sdo/` never imports this package; this package uses SDO only through `sdo-operator` and
  the controller state ConfigMap.
- The diagnosis translation (`observe.classify`) is a keyword map from SDO's free-text root cause to fuzzops'
  vocabulary; the report keeps the raw text in `summary`. Report both when grading diagnoses.
- Run outputs (fuzzops results, observer snapshots, logs) go to the external `sdo-exp` directory.

## Watch-only

`install --watch-only` installs SDO with `SDO_MODE=watch-only`: detection, incident opening, verification
and closure run as usual, but no automatic stage, responder or reflection runs and accepted memory never changes.
Use it to measure detector precision (incidents opened on a healthy app) and detection/localization per fault
without agent cost; the incident record is the controller state, its lifecycle telemetry and the broker ledger.

## Helm packs and parallel pairs

- A Helm-based pack (for example GitLab) is rendered with `helm template -n <namespace> --no-hooks` into a
  plain-manifest pack, once per namespace: charts write namespace-qualified addresses into their ConfigMaps, so a
  render for one namespace wires another copy to the first one's services.
- For an app fuzzops already deployed, the same `install` adopts it: SDO applies the identical render.
- Several SDO+app pairs may share one kind node; `install` tolerates a concurrent install re-tagging the same images.
- SDO handles one incident at a time: fuzzops-bench injects only after `hooks idle` (no open incident, pending
  closure or queued reflection) held for the whole ready gate.
- `hooks prepare` renders a Helm-based pack generically from the namespace's one release (`helm get manifest`), so
  any Helm pack works; the namespace is part of the render, which is why a baseline restores only into its own.

## Evidence without the bench

- The bench hooks never take evidence from the cluster: a `runtime-artifacts` snapshot sealed on the repository PVC is
  lost with the control namespace. `evidence.py` (`sdo-operator runtime-artifacts` export, and the observer's
  `--operator-binary` closure snapshot) remains for manual pairs without a sink; export before deleting the namespace.
  Output goes to sdo-exp.

## Commit series

SDO over a series of upstream commits (engineers pushing to the branch SDO deploys from) runs on this adapter with `settings.source_branch`: see [benchmarks/commit_series](../commit_series/README.md).
