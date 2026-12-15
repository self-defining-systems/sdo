# sdobench-bench results

sdobench-bench ([`sdobench/`](../../../../sdobench/)) runs experiments of fault runs on lanes (one kind cluster each). For SDO every
sequence starts on a freshly built lane: a fresh app copy, then SDO restored from the experiment's baseline by
`benchmarks.sdobench.hooks prepare`. Each run is `sdobench run --operator exec:sdo-<exp>-r<position>` after a ready
gate (journeys clean and the `idle` hook idle for the whole `ready_for`); then settle (`idle` twice in a row, within the
run's cap) and the `collect` hook. Later positions of a sequence run on the memory the earlier ones left.

## Layout (`<root>`, in sdo-exp, never in the repository)

```text
<root>/hosts.yaml, specs/<exp>.yaml             inventory and the user's experiment specs
<root>/inputs/<sha256>/                         content-addressed instances files and baseline directories
<root>/lanes/<lane>.json                        lane state (owner experiment, last prepared operator, reason)
<root>/lanes/<lane>.timeline.jsonl              {lane, step, kind: teardown|app|prepare|check|run|settle|collect|
                                                 safety|release|recover, start, end, ok, detail}
<root>/<exp>/spec.lock.yaml                     frozen identity (JSON): spec, input hashes, revisions
<root>/<exp>/gates.jsonl                        failed ready gates {run, lane, host, at, reasons, alarm}
<root>/<exp>/runs/<fault-slug>-q<seq>-r<pos>-a<attempt>/
    run.json                                    status done|invalid|dropped, reason, lane, host, operator_label,
                                                 fault (healthy for a healthy run), sequence, position, seed,
                                                 inject_at, settle_end, capped, sdobench {revision, measure_version}
    record.json                                 SDOBench record: fault (none when healthy), operator, seed, valid,
                                                 invalid_reason, window, tail, lifecycle.inject_at,
                                                 ready.{for_seconds, waited_seconds, checked_at, misses}
    sdobench.log, hooks.log
    exec/                                       the watch hook's SDOBENCH_OUT dirs (state-*.json, report.json,
                                                 timeline.jsonl)
    operator/                                   collect: memory/.sdo/{outcomes,playbooks,corpus,lib}, controller-state.json,
                                                 controller.log (since the inject), collect.json (per-part
                                                 ok/error), and from the lane's host evidence sink:
      evidence/                                 layout.json, index.jsonl (the interval's records),
                                                 incidents/<sha256(id)[:32]>/ (incident.json, ledger.json,
                                                 seal.json, rollouts under codex/sessions/ or claude/projects/
                                                 as rollout-*.jsonl, scratch/sdo-reports/...), lifecycle/<task>/
      transcripts.json                          {incidents: [{id, outcome, agents_ran, rollouts}], rollouts,
                                                 missing: [ids with outcome and agents_ran but no rollout]}
      incidents-reset.json                      receipt of collect's operator reset between problems
                                                 ({control_namespace, generation, acknowledged}); an incident still
                                                 open after the settle closed as RESET (no learning credit)
      build.json, host-load.json                build identity (SDO revision, image tag, baseline and seed commit) and host load at collect
      observability.json, observability/, applogs/   capture receipt (ok/absent/empty/error), Prometheus/Jaeger stores for the run's own window, pod logs (gzip)
      evidence-manifest.json                    sdo.cell-evidence/v1: grader, timelines, sessions with sub-agent files, items, problems;
                                                 `python -m benchmarks.sdobench.cellevidence backfill <exp dir>` re-checks any cell
      view.json                                 dashboard view (sdobench.view/v1): summary, hide, events, panels;
                                                 written by collect's `view` part or `python -m
                                                 benchmarks.sdobench.view <run dir>`
      view/transcripts/<incident12>-{responder,reflection}.jsonl
                                                redacted sdobench.transcript/v1 files built from the rollouts
<root>/evidence/...                             each lane's host sink (BENCH_EVIDENCE_HOST), one run directory
                                                 <exp>-<lane>-<build> per build; append-only, never cleaned by
                                                 the bench; the source of every run's operator/evidence/
<root>/<exp>/results/                           sdobench-bench results: runs.jsonl (done records), report.md,
                                                 grades.json (SDOBench grade cells), runs.csv (fault, position,
                                                 seed, lane, host, status, reason, grade)
<root>/<exp>/sdo-table/                         SDO table: table.md, table.csv, false-alarms.json
```

A baseline directory holds `baseline.json` (format 2: namespace, optional control namespace, bundle, branch, commit,
render and its sha256, objective, a `config` overlay of operator settings beyond `sdo-bench.yaml`, the SDO revision it
was made with; a format-1 manifest's `controller_flags` are translated to `config` on read), the memory bundle and the
render. The `prepare` hook's argv, `SDO_*` variables, receipt and log (`install-existing-args.json`,
`install-existing-env.json`, `install-existing.json`, `install-existing.log`) are in the build step's output; the
overlay files it passed are under the lane's `sdo-config/`.

## Reading it

- Detector-first SDO rows record RFC 3339 `inject_at`, `sdo_page_at` (controller incident opening),
  `page_source` (`own` or `fallback`), and `fallback_page_at` (inbox write acknowledgement, or observed opening
  if the write acknowledgement is lost) in `operator/collect.json`. Fields with no observed event are null.
  `fallback_id` correlates the inbox write with its controller acknowledgement. The watch copy is
  `exec/*/sdo-page.json`. The 120 s default delay starts at the first harmed user second in `SDOBENCH_TRAFFIC`.
  These fields describe the row's first page. `episodes` lists every harm episode (`repage.py`): `at` (first bad
  second), `sdo_page_at` (SDO opened its own incident for it: self-detected),
  `fallback_id`/`fallback_page_at` (the harness paged it 120 s after `at` because SDO had not), and `open_incident`
  (`own` or `fallback`: an SDO incident was already open in that episode before the page). `page_limit` is
  faults + 1, SDO's own pages included. `row_metrics` gives `harm_episodes`, `self_paged_episodes`,
  `external_pages`, `external_page_at` and `external_pages_after_open_incident`; vanilla rows give
  `external_pages` and `external_page_at` from `pages.jsonl`. Rows from before this record have them null.
- Vanilla Claude rows on a pin that exports `SDOBENCH_TRAFFIC` include `operator/onset-probes.jsonl`,
  the live samples of the run's own journey workload through the first bad bucket or window deadline.
  Use `operator/onset.json` for the hook's trigger time (`at`), the workload's `first_bad.Start`,
  and the exact `inject_at`. A null `at` with `done.json` saying no user harm was observed means
  Claude was never launched. Earlier hooks used a separate journey check and launched at a cap even
  when `at` was null. The final grader may backdate harm after checking for lost writes.

- A vanilla Claude row is one session: stock Claude Code is paged once, at the first harmed user second, and never
  again, even when harm recurs later in the window. `operator/pages.jsonl` has that one page (`page`, `paged_at`,
  `onset`, session id, times, exit, usage, cost) and `done.json` has `pages: 1` and `agent_seconds`. Totals are
  unknown when the session has no result event. Rows from 2026-11-28 made before this rule (PR #2068's re-page) can
  hold several pages, with `users_recovered` per page and a `done.json` `repage` block; they are not comparable
  with one-page rows.

- Only `done` runs are graded. `invalid` reasons: `capped: <idle reason>` (SDO was still busy at the cap, often a
  queued reflection), `lane lost`, `inject failed`, an SDOBench invalid reason, `host interference`, `sequence broken`.
  Not-ready gates are lane events (in `gates.jsonl` and the lane timeline), not runs.
- An `idle` reason starting `alarm:` means SDO had an incident open; on a gate that is a false alarm while gating
  (`gates.jsonl` `alarm: true`). Other reasons: `busy:` (closure or reflection, or `startup baseline pending`: a new
  install's start-up period still holds openers until SDO has seen it healthy; the controller state's `startup`
  records `began_at`, `bound_at`, `established_at` or `bound_reached_at`, and while it holds `holders`: the firing
  openers, batched findings, unevaluated openers or warm-up that held the last pass, or since when it has been healthy;
  the reason reads `startup baseline pending (bound T): <holders>`), `down:` (controller pod not Ready or
  no state), `stale:` (state ConfigMap not written for over 60 s; every controller step advances `step_count`).
- A run owns `[inject_at, settle_end]`. SDO incidents belong to it when detected inside, or open at the inject and
  naming the faulted component. Each run's `operator/memory` copy holds every outcome of the lane so far; select by
  interval, never by directory.
- False alarms come only from `healthy` runs, plus incidents in a fault run only on objects its churn touched within two
  minutes (after churn).
- Grade cells are keyed by (fault instance, operator label); each position is its own cell, so first and repeats
  never average together. `--with` baselines (`noop`, `best-fix` builtin experiments) supply noop and best-fix cells.
- Before trusting a run, check `operator/collect.json`: a failed part (memory, state, logs, evidence) means that
  run's SDO-side columns may be incomplete, not that the run is invalid. An `evidence` part failing with
  `transcripts missing` names incidents with evidence of a dispatched agent task (`sink.agents_ran`) whose rollouts
  never reached the host; a watch-only run dispatches none.
- Transcripts (responder and reflection rollouts) live only in `operator/evidence/incidents/*/` (copied from the host
  sink); `operator/transcripts.json` gives per-incident coverage. The lane timeline's `transcripts` check after each
  teardown records `transcripts missing: N` when the sink lost any. Older experiments have `operator/sdo_runtime/`
  (in-cluster export) instead. `operator/view/transcripts/` holds redacted, normalized copies for reading (raw
  rollouts stay the source; `operator/view.json` `hide` keeps them from the dashboard).

## SDO table

`uv run python -m benchmarks.sdobench.table <root>/<exp> [<root>/<exp2> ...] [--out DIR]` writes one column per
experiment: grade, bad seconds against noop and best-fix (`noop->best`: 0 = no better than noop, 1 = as good as the
reference fix), lost writes, harmful actions, lifecycle times from the grade cell, and from SDO's outcome records the
cause class, reach, tokens and cost (`None` for an unpriced model), `auto-applied` (`yes` = `resolution_path:
deterministic`, `partial` = the deterministic stage applied a learned plan and the responder still ran; a playbook the responder ran
itself with `sdo mitigate` is `no`) and the reflection decision when a
ledger is present. Repeats are compared with the first run of their sequence (users' recovery time, else escalation,
else SDO's closure time). The summary also counts churn findings, false alarms and alarms while gating.

The watcher's preliminary diagnosis uses findings whose keys appear in the incident request's
`opening_keys`. For older detector-opened requests without that field, it uses the available
findings after excluding `standing_keys` when present. External pages can supply a confirmed
responder diagnosis even when they have no opening findings.

## Row metrics for SDO and vanilla Claude

`uv run python -m benchmarks.sdobench.row_metrics [--format markdown] RUN_DIR [RUN_DIR ...]`
prints JSON Lines by default. Each directory contributes a row, including invalid or incomplete
runs. Grader metrics come from `record.json`. Validity also honors the lanes status in
`result.json` or `run.json`. A reported recovery and an invalid grade can coexist.

- SDO page delay starts at the inject and ends at the own incident opening or the fallback inbox
  acknowledgement. An older row with only the opening timestamp uses that as its own page.
  Vanilla uses `done.json`'s agent start as its endpoint and marks the page source `n.a.`.
- The SDO headline starts at the incident opening and ends at the last evidenced fixing write
  for that incident. The tool looks for successful responder mutations and applied plan receipts
  before health clearance, or before recovery or the closing turn when clearance is absent.
  It uses the write's transcript timestamp, a correlated agent change or database update
  timestamp when available, or the plan application receipt. If none is available,
  `ttf_source` labels the fallback timeline marker. The fallback does not fill the
  evidence-based `anchor_to_last_write_s` column.
- Both arms' headline time to fix ends at the last fixing write: SDO from the incident opening,
  vanilla from the agent start (`ttf_s` = `anchor_to_last_write_s`, null when no fixing write was
  found). The vanilla session end, which includes the agent's own verification after the fix,
  is `agent_wall_s` (for an older row with several pages, the sessions' own time, not the waiting between them).
  For a recovered row, the tool searches calls issued through the final
  graded bad bucket. A database timestamp can place the exact write later than that bucket.
- An `external` row (an agent command, `benchmarks/sdobench/external.py`) is read like a vanilla row; `done.json` `label` and
  `agent_version` name the agent and `session-dir/incident/` holds its own evidence.
- `first_episode_end_s` is the inject to the last bad second of the first failure episode, which
  ends at the first clean gap of 30 s; read it beside `inject_to_last_bad_s`, which isolated
  later blips (churn, one failed request) can extend.
- Arm `devops-agent` (AWS DevOps Agent, plan applied by a fixed applier) is measured like vanilla from its page; its
  fixing writes come from `apply.json` (`applied_plan_tool_start`), its cost from `usage.json`, and it has no tokens.
- When the transcript only brackets the write, the `*_tool_start` source gives the invocation's
  start as a lower bound and `last_write_tool_end_at` gives the result timestamp. The tool
  recognizes common Kubernetes and in-pod write commands. Shell scripts that hide their effects
  from these sources may require inspecting the evidence. The mutation cross-check looks for
  the same Kubernetes object during the call or within ten seconds after it. SDOBench's Kubernetes
  polls cannot corroborate in-pod database writes.
- The evidence manifest lists read-only investigator worker directories in `investigators`,
  keyed by directory digest with the worker ID as value. Each ID identifies its parent incident
  via the `-inv-N` suffix. Investigator workers do not add to `incident_count` or
  `open_incident_count`. The row tool also recognizes their identities in older manifests.
- Usage sums the row's SDO response and closing phases separately. The `responder_*` totals
  include investigators. Native incident usage already includes them, so the row tool uses it
  once and falls back to known journal values where metrics are missing. `responder_usage_complete`
  marks whether the total is complete, and `response_sessions` lists each worker's parent incident,
  role, available usage and completeness. A start-only journal leaves that worker's cost unknown.
  SDO input tokens already include cache tokens. Vanilla input adds cache creation and reads to
  uncached input. Unavailable values are null in JSON Lines and a dash in Markdown.

When the evidence is only on another host, run the standard-library script there via SSH
without transferring the raw evidence. Replace the host and path as needed.

```bash
ssh evidence-host 'python3 - /path/to/experiment/runs/*/' < benchmarks/sdobench/row_metrics.py
```

Prometheus evidence in `observability/prometheus.jsonl.gz` may contain multiple
`{metric, result}` rows for one metric. Join by the full series label set and
sample timestamp across consecutive chunks. Earlier captures stored each metric
in one row. The receipt counts distinct label sets across chunks.

## Per-fault repair times

`uv run python -m benchmarks.sdobench.fault_repairs RUN_DIR [RUN_DIR ...]` prints one JSON line per fault
member (a single-fault record, which lists no members, is one member on the object its fault id names):
`arrived_s` (`arrived_after_s`, else `injected_at` minus the inject), `repaired` (the grader's), and for a
repaired member `repaired_s` (seconds after the inject), `repair_source` (`plain_session`, `sdo_responder`,
`sdo_agent_playbook`, `sdo_automatic_stage` or `sdo_source_repair`), `evidence` (the row_metrics write source), `confidence` and
`reason`. The repair is the first operator write at or after the arrival whose target is one of the member's
objects or a Pod of that workload: transcript tool calls (an exec's container, the store a client reached with
`nc`, `redis-cli -h`, `--host` or a `mongodb://`/`redis://` URL in the statement that writes,
`sdo mitigate --bind ref=...`), applied plans (the namespaced objects their actions write; an
application is labelled by the `prior_stages` report that holds it: `deterministic` is `sdo_automatic_stage`, `agent`
(and any `plan_applications` entry in no stage report) is `sdo_agent_playbook`, a playbook the responder ran with
`sdo mitigate`/`sdo apply`, as is the transcript tool call that ran it; the responder's other writes are
`sdo_responder`; each write at its own time: an action whose
predecessors are all single object writes at the application's `started_at` (`plan_application_started_at`, a
lower bound: the plan's preflight comes first), a script's successful write at its receipt's start
(`plan_script_write_started_at`), anything else at `completed_at`
(`plan_application_completed_at`, a bound after the write: the plan's waits come before it)), responder change records (`Kind/ns/name`
tokens, Pod names, and the first word as a name) and a deployed source repair (no per-object target). A target
known only by name (a reached store, a bare name) covers only a workload of that name, never a Service or ConfigMap. An open incident's plans come from `controller-state.json`'s
`pending_closure`. With one fault, any write counts (`confidence: sole_fault`). Writes also recognized: `kubectl set env|image`
(assignments are not objects; receipts `env updated`, `image updated`, `rolled back`), MySQL statements, `valkey-cli`,
Redis `client unpause`, `config set` and writing `redis.call` scripts, a local client writing through a `kubectl
port-forward` an earlier call left running (a memcached delete or flush, a Consul deregistration, a PUT/POST/DELETE),
a kubectl alias (`R="kubectl exec ..."; $R del k`), and an unbound `sdo mitigate` whose collected report
(`<incident>/scratch/sdo-reports/<inc>/<n>-mitigate.json`) names the objects it acted on (`evidence:
<source>_and_report`). A network-policy member also covers the NetworkPolicy SDOBench creates
(`restrict-egress-<workload>-<port>`). When no operator write on the member's objects follows its arrival, in order:
`object_write_during_inject` (one after the member's inject began, bounded by the previous member's return and 120 s, but
before its recorded arrival: the inject waited, the effect did not), `observed_object_change` (the grader's own namespace
watch, `lifecycle.observed.mutations`, saw a member object change or go after the arrival, outside the harness's churn;
`repair_source: k8s_observer`, not attributable to one writer), `errored_write` (a failed call that wrote to its
objects). Unattributed reasons: `write_precedes_recorded_arrival`, `no_write_on_member_objects` (repaired through other
objects, such as restarting a registry's clients, or a store state that expired by itself), `no_write_evidence`, and
`repaired_unknown` when the record does not say (`faults_repaired` null). Each member also carries `arrival_source`,
`effect_s`/`effect_source` (the grader-watched change during the inject, or the record's `inject_started_at`) and the
grader's own state sample when the record has one (`state_repaired_s`, `state_first_inactive_s`, `state_source:
grader_active_sample`, or `active_sample_skipped: <why>`).

## Timing completeness (`timing-check.json`)

`uv run python -m benchmarks.sdobench.timing_check RUN_DIR...` prints, per run, the page (`sdo_own_page`,
`sdo_fallback_page` or `harness_page`), the users' recovery (`grader_user_series`: the second after the last bad second),
SDO's own Recovered (`sdo_timeline_recovered_at`), every member's repair as above, and `gaps` (`<member|run>: <arrival|
page|repair_write|recovery> (<why>)`); `--summary` gives coverage per arm. With `--lanes` it is the lanes run check
(spec `checks`, run before the lane is released): it writes `timing-check.json` into the run directory and lanes records
an incomplete answer as `checks_incomplete` in `result.json` and `run.json`. Gaps never change a grade.
