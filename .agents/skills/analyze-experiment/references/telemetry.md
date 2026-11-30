# Telemetry and agent trajectories

## Agent trajectories

Generic CLI benchmark agents may emit JSON or JSONL trajectories under run-specific `agent/` or `trajectories/` directories. Their schema is agent-specific. Start by inspecting keys and timestamps rather than applying a historical fixed schema.

Use trajectories to explain hypotheses, commands, tool failures, and detours. Do not use them as substitutes for controller outcomes, broker commits, independent verification, or strict receipts.

## Codex command execution

Codex rollouts can encode commands as `event_msg` records with
`payload.type=item_completed` and `payload.item.type=CommandExecution`, as well
as legacy `response_item` tool calls and paired outputs. The item carries a
`command` argv array, commonly `["/usr/bin/bash", "-lc", "<script>"]`;
`payload.started_at_ms` and `payload.completed_at_ms` are epoch milliseconds.
Use these execution clocks rather than the record's export timestamp. Unwrap
the shell script before classifying writes. Ignore reads, pre-injection commands, malformed or
incomplete command items, and commands started after the mitigation POST; cap
completion at that POST. `incident_cost` accepts both schemas without changing
its output fields. A missing floor means no recognized command evidence, not
proof that no mutation occurred. Indirect writes inside Python or other scripts
can still require manual reconciliation.

## Worker provider resolution

Each SDO worker Job logs `sdo-agent-resolved role=<role> provider=<p> model=<m>` to its stderr and, where a session is mounted, appends the same record to `sdo_runtime/sessions/<digest>/agent-resolved.jsonl` (incidents) or `sdo_runtime/tasks/<task-key>/agent-resolved.jsonl` (lifecycle judge and deployer tasks). `run_validity` fails a run (`agent-provider`, `invalid_infra`) when a record differs from the manifest's configured provider/model for that role; runs without records report `not_recorded`.

## Detector firing telemetry stream

Current native outcomes omit `diagnosis_verification`. Their three classes depend on responder completion, health clearance and repair mutation, not independently confirmed citations. Historical outcomes may contain per-cause verdicts; interpret those under the earlier policy. Program trust consumes only controller-settled covered instances persisted before the outcome commit; historical outcomes without that proof add no success credit.

`agent/detector_firings.jsonl` (also `agent/sdo_runtime/telemetry/detector-firings.jsonl` and its rotated `.1`) is the controller's durable, append-only record of firing transitions, one JSON object per line with `schema_version` `sdo.detector-firing/v1`. It lives outside `.sdo/` and is not operational memory. Fields: `event_id`, `event` (`activated`, `cleared`, `not_persisted`, `batched`), `recorded_at`, `evaluation_iteration`, `application`, `namespace`, `detector_id`, `detector_class` (`health`/`incident`), `owner`, `rule_id`, `fingerprint`, `severity`, `parameter_bindings`, `surfaced_playbooks`, `firing_count`/`firing_threshold`, `clear_count`/`clear_threshold`, `incident_id` (empty when no incident is open), and `dispatch_relation`. An activation normally records `no_incident` (the batcher debounces) and a following `batched` record with the incident id settles `before_dispatch`. A finding that activates while a responder is in flight records `after_dispatch` and keeps it, even when it later joins that incident (a learned-playbook match or late drift then records `batched` with `after_dispatch`): the controller runs one incident at a time, so these are the findings a second, overlapping fault leaves inside the open incident. The stream is cumulative across a persistent pipeline, so scope by `incident_id` and time; a torn last line is possible after a crash, so skip unparsable lines. A `not_persisted` record with no later `activated` for the same fingerprint means the detector flagged the fault but it never met its firing threshold, which for a learned detector (required `persistence.firing: 1`) should not happen. `benchmarks/sregym/analysis/stream_curve.py` writes `detector_firing.csv` and the `learned_detector_fired_*`, `no_learned_detector_fired`, `fired_detectors` and `firing_telemetry` columns of `incidents.csv` from the receipt (falling back to the stream for incident ids); `firing_telemetry` empty means the run predates the telemetry.

Fastloop resolution rows keep the controller's `resolution_path` and `playbook_coverage` even if receipt validation later fails. An `equivalent-repair-*` plan application records a responder repair whose resources and final object fields matched a plan captured from a pre-repair program Match. Independent `success` is necessary for trust credit, and the stricter reader also requires controller-recorded plan/apply evidence with a post-apply `NoMatch` for the same binding and accepted dependency revision. An equivalent-repair record without that tool evidence earns no credit; see [program trust evidence](fastloop-results.md#program-trust-evidence).

## Incident lifecycle event stream

`sdo_runtime/telemetry/lifecycle-events.jsonl` (and its rotated `.1`) is the controller's durable, append-only record of its own incident lifecycle transitions, one JSON object per line with `schema_version` `sdo.lifecycle-event/v1`. Like the firing stream it lives outside `.sdo/`, is not operational memory, carries no benchmark labels or verdicts, is cumulative across a persistent pipeline (scope by `incident_id`), and may have a torn last line after a crash (skip unparsable lines). Absent in runs that predate it. It fills the lifecycle transitions the firing stream and outcomes never recorded, so an operator can reconstruct one incident end to end offline. Envelope fields match the firing stream (`event_id`, `event`, `recorded_at`, `evaluation_iteration`, `application`, `namespace`, `incident_id`); the `event` phases are `incident_opened` (with `finding_keys`, `surfaced_playbooks`), `alert_paged` (a user test or failing user traffic outside the open incident's alert set started failing past the join window or after the responder returned: it paged at once on that incident, `finding_keys` names it, one per key, `event_id` adds the key; absent in runs before late paging), `workspace_prepared` (`worktree`, `base_commit`), `responder_dispatched`, `responder_completed` (`dispatch_error` when the responder Job failed terminally), `responder_dispatch_failed` (the responder's task could not be prepared, so that dispatch ended with no agent and no `responder_dispatched`, and a fresh, paced session follows while the alerts fail; `reason` is `<class>: <error>`, class `permanent` or `transient_bound_exceeded`; the outcome's result `error` repeats it), `incident_closed` (`health_cleared_at`, `dispatch_error`, `after_dispatch_finding_keys`: findings that first activated while the responder was in flight, never part of the dispatched request; non-empty means another fault may have overlapped this incident), `closure_committed` (`proposal_commit`, `outcome_commit`, `reflection_commit` — join to the logical outcome by `outcome_commit` (individual JSON documents on active Go runs; JSONL in archived Python runs)), and `incident_acknowledged`. Each `(incident_id, phase)` occurs at most once and `event_id` is content-addressed over it, so a crashed-and-restarted controller re-emits the identical id and the stream drops the duplicate. To reconstruct a timeline, filter both streams by `incident_id` and order by `recorded_at` (lifecycle phases break ties in lifecycle order); a missing `incident_closed`/`incident_acknowledged` after an `incident_opened` pinpoints exactly where a stuck incident stalled.

## Incident notifications

From this version SDO also sends what a person on call receives (schema `sdo.dev/incident-notification/v1`, [architecture](../../../../docs/architecture.md#incident-notifications)): one `alert_firing` (status `firing`) per outage of each alert key (user test, failing user traffic, Kubernetes condition) at its onset, and `alert_resolved` (status `resolved`) once it has passed for the closure stability window, whatever the incidents do (`incident_id` is the open incident, as context); and, with status `info`, `incident_opened` and `incident_closed` (`outcome` `recovered`, `unverified`, `expired` or `reset`). `monitor_degraded`/`monitor_restored` (status `monitor`) say a probe scenario is blinded by the monitor itself (`rule` is the SDK defect: `probe_setup_refused`, `probe_limit`, `rate_limited`, `response_truncated`) and when it measures again; such samples are invalid, so they never fail a user test or hold an incident. Count pages as `status` `firing` only; an outage that breaks five tests is five pages. They are Kubernetes Events on `sdo-controller-state` in the control namespace (reasons `SDOAlertFiring`, `SDOAlertResolved`, `SDOIncidentOpened`, `SDOIncidentClosed`; Events expire after the API server's TTL, about an hour) and, when `notify.webhook_url` is set, JSON POSTs to that URL (a grader inbox records them). The request's `joined_keys` and `late_pages` say how the incident took a key in, not what was paged. The controller log has `incident_notification_delivered`/`_failed`/`_dropped` per route and `alert_firing_paged` per page. Earlier versions sent `alert_joined` (once per key per incident) and `alert_paged` (late pages, once per key per incident) instead of `alert_firing`, and `incident_opened` with status `firing`: there a key already in an open incident never paged again, so a long-open incident silenced every later outage of its keys. Runs from before this version notified no one: their `incident_opened` and `alert_paged` lifecycle records are pages only if the grader credits them as delivered.

Native worker task/result payloads use logical `playbook_id`, `script_names`, and `proposed_artifact_ids`; direct-edit reflection results reject the deprecated `artifact_proposal` and carry logical playbook IDs in `proposed_artifact_ids`. Older runs may include typed proposals; both the judge and reflection reject them on the current path. Resolve those IDs through the accepted-commit memory catalog and broker commit when investigating learning. Old Python-run receipts may still contain `.sdo/` paths in `playbooks`, `scripts`, or `proposed_memory_changes`; treat these as legacy transport values rather than extra artifacts. The worker's IDs and local check success are claims until the broker independently checks and accepts the actual checkout diff. The native broker ledger stores `reflection_rejections` (attempt, typed `MemoryDiagnostic` findings, and timestamp) before releasing rejected files, and marks `reflection_rejected` after the retry bound; two corrections are allowed, three dispatches total. A terminal rejection completes closure without a reflection commit and remains terminal after restart. Compare diagnostic rule/path/message and accepted Git changes; infrastructure errors do not consume the learning correction budget.

For fastloop checkpoint contents, bounded evidence omissions and replay failures, read [checkpoint recording evidence](checkpoint-recording.md).

## ConfigMap capture values

New controller corpus snapshots retain ConfigMap `data` and `binaryData` keys
with empty values, marked by `sdo.dev/configmap-values-redacted: "true"`.
These are key-existence observations; empty captured values do not establish
that the live ConfigMap was empty. Live detector read views are unchanged.
Previously accepted immutable corpus cases keep their original trusted bytes;
this policy does not retroactively sanitize old captures. Check programs that
read ConfigMap values before migrating their corpus or relying on new replay
cases. A value-dependent diagnosis needs a different supported observation.

## Responder Kubernetes API history (stage 1)

Per-incident session `api-history/` contains version-1 `manifest.json`, append-only
`events.jsonl`, and SHA-256-addressed projected response `blobs/`. This runtime
store is outside `.sdo/`; it is neither accepted memory nor replay evidence.
Envelopes identify epoch, request, start/end time, verb, GVR, namespace, name,
subresource, status, opaque resourceVersion and optional body hash. Hashes cover
projected bytes. A proxy-specific strict projection retains reviewed object
identity and pagination presence plus a positive per-kind operational allowlist:
Service ports/type; workload replicas, rollout type, template container images,
ports, probe shapes, resource budgets and reference names; Pod conditions,
readiness, restart/state reasons and exit codes; endpoint ready/not-ready address
counts and ports; Event type/reason/object/count/timestamps; and reviewed HPA,
PDB and NetworkPolicy spec structure. Label and match-label selector values become
empty strings; selector expressions expose only keys/operators. Secret/ConfigMap
payloads remain key names with empty values and no added labels. Service
`spec.clusterIPPresent` and Pod `status.podIPPresent` are derived booleans, not IPs.
Endpoints subsets and EndpointSlice objects expose `readyAddressCount` and
`notReadyAddressCount` (unspecified EndpointSlice readiness counts as ready).
Annotation contents, env values, command/args, probe exec commands/headers/hosts, all HTTP
probe paths (including segments, queries and fragments), mount paths and messages
stay opaque. Probe handler kind, port, scheme and timing remain visible. Image
references are parsed and normalized; invalid strings and URL credentials, queries
and fragments are omitted, while valid repository/tag/digest identifiers remain.
Condition, current/previous container-state and Event reasons outside the finite
reviewed vocabulary become `redacted`; this marker does not identify the omitted
reason. Constrained enums, quantities, CIDRs, named ports, timestamps and
downward-API expressions are validated/canonicalized. Bulk env references expose
only name/optional. Identifier names, label/selector keys, reference names/keys and
valid image identifiers are an accepted disclosure policy, not proof that a
user-chosen identifier cannot encode a secret. Existing blobs keep the policy of
the writer that recorded them. The single field-to-grammar table is
`sdo/operator/apihistory/identifiers.go`; the full per-field disclosure table is
in `docs/architecture.md`. Names/reference names/node names use DNS-1123
subdomains (Service object names use DNS-1035 labels); namespaces, container,
volume and Service/endpoint port names use DNS-1123 labels. Container named ports
and string target/probe/network-policy ports use Kubernetes named-port validation
(15 characters with a letter). Label/selector keys, referenced annotation keys,
Pod custom condition types and HPA metric/resource names use qualified names.
Data/reference keys use ConfigMap key validation; env names and reference kinds
use conservative C identifiers. Reference apiVersion is a DNS-1035 version label
with an optional DNS-1123 group prefix. Invalid leaves and keys are omitted.
Workload condition types retain only `Available`, `Progressing`, `ReplicaFailure`;
other types become `redacted`, including token-shaped custom types. Pod custom
conditions remain useful only when their types satisfy qualified-name syntax.
Custom HPA metrics/resources also require qualified-name syntax even when the
API server accepts broader strings. HPA target/described-object references expose
apiVersion/kind/name, never an invented namespace.

Request group/version/resource/namespace/name/subresource segments have the same
explicit DNS grammars described in the architecture table. Invalid request
names/subresources and nondecimal resource versions become field-separated
HMAC-SHA256 tokens (`opaque:` prefix), keyed randomly per history. The private
0600 `identity.key` preserves equality across recorder restarts; separate histories
produce different tokens. Numeric resource versions and valid request identifiers
(including known subresources) remain visible. Altered request identity makes the
envelope partial. Tokens allow equality comparisons, not recovery of raw text or
resource-version ordering; never interpret a missing identity as a wider scope.
Referenced annotation keys may appear through validated downward-API field paths,
without disclosing annotation contents.

Unknown fields and wrong JSON leaf shapes
are dropped. Every projected object keeps `redacted: true`; absence of a field
must not be read as evidence of its absence in Kubernetes. Label/selector keys
alone cannot establish selector equality or backend membership. Older blobs may
have only identity/key names; no store format migration is required. Readiness
gates, restartable-init semantics, exact probe requests/commands and individual
endpoint identities remain unavailable, so these fields cannot fully explain
every readiness failure. See
`sdo/operator/apihistory/projection.go` for the enforced per-kind allowlist and exclusions. Controller snapshot projection is
independent. Unknown representations, log bodies and streaming payloads retain
envelopes only. Body recording requires declared `application/json` (optionally
UTF-8 charset) and absent/identity content encoding; unknown or protobuf MIME and
compressed encodings remain unavailable even with JSON-shaped bytes. Request
bodies and headers are never stored; upstream error
logger text is discarded.

Default incident limits are 64 MiB and 10,000 envelopes, with a queue bounded by 1,024 entries / 8 MiB
and a 256 KiB projection budget. Up to eight transient workers project admitted
responses after forwarding; larger bodies or busy workers retain metadata and
mark a gap. Raw responses never enter the recording queue or storage. Deduplicated bodies count once toward the byte limit;
envelopes count per occurrence. `complete=false`, nonzero `dropped`, an open
writer, missing files, or a new epoch after restart prevent continuity claims.
Disk/queue/cap failures do not block forwarding. A missing manifest is Unknown,
including when the store itself could not initialize. The controller durably rotates
a sibling `api-history.generation` before each forwarding Job; manifests must match
that token. The sidecar also rotates it before recorder initialization. Missing,
unreadable, malformed or mismatched tokens remain incomplete after writer exit.
A failed controller generation write prevents launching the attempt. Runtime storage is removed

with the existing incident session lifecycle; there is no multi-session retention
policy. History cannot prove unobserved state or replace controller captures,
pre-apply checkpoints, action receipts, or independent recovery verification.

`evidence history` paginates envelopes; `evidence show --event N` prints the
redacted projected JSON or metadata; `evidence state Kind/ns/name --at CUT` reports
last-observed state, observation time, staleness and Unknown. CUT is RFC3339,
`before-first-mutation`, or `after-fix`. The first cut uses potentially mutating
request start times (including exec/attach/port-forward despite dryRun queries),
excludes only recognized supported dry-run writes, and cannot
be determined from incomplete history. `after-fix` requires a controller-written
`recovery.json` and compatible observations beginning after its verified time;
the last write response is never a recovery marker. Filtered/paginated lists,
unknown representations, crossing requests and metadata-only watches cannot
establish absence or continuity. A named GET 404 or complete scoped list can
record absence at the observation time only. Match the explicit GroupResource;
`Kind.group/ns/name` can qualify built-in kinds, while unsupported groups stay
Unknown. Cluster-wide list positives use item namespaces; they do not imply
broader absence.

Native responder Jobs run the proxy as a loopback native sidecar with the Pod's
existing service account. The proxy alone writes its incident history directory;
workers and fresh/resumed reflection mount it read-only. Exec, attach,
port-forward, watches and all logs retain redacted metadata only, without
truncating caller output. The
Go memory edge writes the verified recovery marker before reflection. Only
requests using the generated localhost kubeconfig are visible: direct network,
alternate endpoints and controller SDK observations are outside this history.

## Responder startup

The controller emits one `responder_startup` structured log record per incident worker launch. The `startup_json` field contains Kubernetes Job creation and Pod scheduling timestamps, each init container start/end, the agent container start, worker readiness, agent process start and first model request send time. Native restartable init sidecars have no end before the agent starts; `restartable=true` explains that null. Missing observations are explicit in `missing`; never substitute controller poll time for a Kubernetes timestamp. Codex first-request time comes from its local OTLP `codex.api_request` or `codex.websocket_request` event timestamp minus request duration, so it can arrive after the request finishes. This is the client request-attempt boundary, including transport/authentication setup, rather than first response time. Only timing fields are retained; the local collector discards other telemetry content. No model request event means the boundary is unavailable, including scripted workers that do not execute the model CLI.

Incident and reflection Jobs consume the image-bound read-only compiler seed prepared before controller dispatch; their init timings and the reflection `pod_ready` closure phase no longer include `prepare-toolchain`. A worker Job still shows `prepare-toolchain` only when its dispatching process had no completed seed.

Warm startup records explicitly carry `mode=warm`, `claimed_at`, `task_bound_at`, `pod_ready_at`, native `session_open_received_at`/`session_open_at`, `claim_to_session_open_ms`, `task_bound_to_session_open_ms`, `claim_to_first_model_ms` and literal `job_created_to_session_open_ms`. Cold starts carry `mode=cold` and a null claim boundary. Standby Job age is retained as provenance, never subtracted from a cold measurement or used as the warm claim denominator. The registered Python process may start before a warm claim; `registered_agent_process_started` is distinct from `codex_process_started`. Exactly one initial startup record is retained per incident; continuation turns do not reset its clock.

Native runtime-artifact export includes only the typed, exact session-level filenames `startup-controller.json`, `startup-worker.json`, `startup-daemon.json`, `startup-session.json`, and `startup-dispatch.json`; unknown JSON fields, unsupported timing sources and oversized timing files are rejected. These files distinguish preloaded imports, claim/binding, controller session opening and provider-request attempts without exporting the standby environment or inbox. A missing boundary stays unavailable, including first-request timing in scripted runs.

Controller startup, dispatch and session-open files live in the session's `startup/` directory, mounted read-only to the responder. Worker/daemon timing files stay at the session root. Native mode and claim/session clocks therefore cannot be rewritten by the responder. The exporter retains root-level exact legacy timing filenames as well as these three exact protected paths.

Warm recording workers normalize their local checkout alias to the canonical task checkout only for the model-I/O replay cache digest. The live request remains unchanged. Offline replay continues normalizing its temporary checkout to that same canonical task path; a warm encounter therefore replays without a live cache miss.
Every verified success commits only after health holds for the stability
window, so its `incident_closed` record carries
`closure_stability_window_seconds` (default 15); it is 0 when a closure
skipped the window, such as most failures. A non-zero window
therefore does not mean early closure: `verified_while_responder_running=true`
alone marks it. Early verified closure emits `incident_closed` at the
controller's independent verification time. A new or reactivated finding,
observed mutation, pending receipt or unknown write outcome prevents that stable
pass. The response Job is fenced and retired immediately once recovery holds; final narration no longer contributes a separate 30-second report grace. Worker quiescence remains independently checked before broker handoff. Detector clearing and the unchanged 15-second stability requirement share one continuous post-write health streak; a final responder report does not reset it. Compare effective action intervals, raw clear-streak timestamps and per-detector tracker clearance separately; an aggregate final-clear timestamp is not the timestamp every finding cleared.
The responder's first message carries `Incident request:` with a bounded
brief: open findings as `fingerprint: summary` lines (at most 10, the rest
counted in `findings_omitted`), coverage matches for open findings,
`stage_actions` (one line per stage application and verdict), `program_runs`
and `details_file`, the turn-private JSON with the complete request view.
The benchmark's ordinary grading remains after resolution/learning in
`fastloop/loop.py`; no grader signal enters controller verification.

The original task-bound clock is persisted before publication at `startup/attempts/<job>/startup-dispatch.json` and exported with the controller summary. Rejoining that immutable Job reuses its clock; a continuation receives its own clock. A worker that ended before its first model turn leaves `startup/attempts/<job>/startup-failure.json` (job, request digest, reason, time); the fresh worker is `<job>-s1` or another standby. Derived durations are available only when both retained endpoints are ordered.

Per-Job native timings are exported at `sessions/<session>/startup/attempts/<job>/startup-controller.json`; worker clocks are at `sessions/<session>/startup-workers/<job>/startup-worker.json`. Initial incident files remain unchanged. A cold continuation keeps `mode=cold` and its own task-bound boundary; missing per-attempt boundaries stay unavailable rather than inheriting an earlier prompt's timestamps. Use the actual `responder_job_name` from native incident evidence for strict Kubernetes receipts, including warm Jobs. Operator config `response.standby: false` (`SDO_RESPONSE_STANDBY=false`; formerly `--responder-standby=false`) forces cold execution.

Incident execution discovery uses immutable control ConfigMaps named `sdo-exec-<task-digest-prefix>`, with a versioned `execution.json` binding incident ID, task ID, canonical request SHA-256 and actual Job name (plus the known warm Job UID). The index is published before worker release, independently of request ConfigMap/PVC transport, and survives request cleanup and Job TTL. Restart liveness and verified-responder shutdown share the same index-backed inventory, with historical journal/session ownership recovery; API uncertainty retains incident ownership and its fence.

Native worker request checkpoints use the dispatch envelope: at most
512 KiB of exact UTF-8 ProtoJSON (one ConfigMap; there is no second request
transport), shared by live recording and checkpoint save/load,
session/ConfigMap ingestion, and replay. A compiled contract test compares the
benchmark request budget with `worker_registry.MaxRequestBytes`. The reflection
request keeps within it by construction: raw tool transcripts travel once (in
the outcome) and earlier incidents as bounded summaries. Result and broker-metadata evidence
remain capped at 1 MiB; native worker result transport retains its tighter
700 KiB cap. These budgets do not truncate memory, relax identity or digest
validation, or grant broker acceptance. A recorder rejecting a native-supported
request before the model runs is an **eval** failure; a failed reflection Job
or exhausted closure retries does not prove accepted learning. Preserve the
startup traceback and terminal native ledger separately from oracle grades.

For the private LE interaction report `le.interactions/decision129-v2`, include
and deduplicate every continuation event for the same provider session ID.
Bound responder/reflection role windows by native `responder_completed_at`
and `reflection_dispatch_at`; the first task's cutoff can miss later
continuations, including turns with empty usage. Do not substitute `llm_calls`
or `response_loops_used` for interaction counts. Empty usage remains unknown
usage rather than evidence that no interaction occurred.

`verify.verification_status=awaiting_responder_completion` is controller-owned finish guidance when fresh health is clear but publication awaits the responder result. `healthy` remains false; this status is neither a recovery receipt nor mitigation/closure credit. The responder returns its evidence and source-difference dispositions; the controller retains independent stability, quiescence and publication checks.

## Generic resource saturation

`resource-saturation` reports memory working sets above 90% of a configured
container limit. That is observed capacity pressure, not by itself proof of an
OOM or request failure; correlate it with container termination reasons, restart
counts, kubelet samples, and application behavior. Short memory growth below
that threshold must not forecast exhaustion: heap warm-up and garbage collection
make RAM reclaimable. PVC bytes and inode capacity retain exhaustion forecasts:
the median pairwise growth rate over at least five minutes, none for a volume
whose filesystem is over twice its claim (a shared host disk), and marked
`metadata.predicted`, which never decides an install. A forecast-only memory
finding, or a storage forecast that rejected an install in an older run (a
least-squares slope over about three minutes, extrapolating another tenant's
burst on a shared disk), can therefore be a policy false alarm even when the
arithmetic slope is positive.

## Runtime artifact export and retention

The resolution's `stage_end_runtime_artifacts.export_seconds` times controller-log
and runtime-artifact exports. Both are cumulative, so export cost grows with the
incident index. The source session directory is retained for seven days after
durable acknowledgment, with daily pruning.
