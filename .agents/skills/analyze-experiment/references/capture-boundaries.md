# First-mutation evidence boundary

Controller-owned responder loops preserve `open@pre-apply.json` immediately
before the first live repair made through a typed plan application. The agent's
own `kubectl` writes no longer request this capture (`sdo act`, the only command
that did, is gone); their evidence is the API recording when `agent.recording` is on, and nothing when it is off.
The snapshot comes from the current provider for the current incident, not the
preserved detect snapshot. `open@detect` stays unchanged as historical evidence.

The first protected pre-apply file is retained across later commands and loop
restarts. Capture is best effort: an unavailable tool transport, response timeout,
invalid response, provider failure, or capture-write error must not block the
repair. When the controller
observes capture failure it logs the cause and adds `pre_apply_capture_gap` to
`program_failure_signals`, retained in incident/revision-bound responder state.
Agent-selected typed applies proceed through their normal mutation and
independent verification. The gap alone does not mean the repair failed. A later
request, including after state restore, cannot replace the missed first boundary
with a repaired snapshot. An existing successful capture is acknowledged without
replacement. This boundary performs no diagnosis, probes,
settle sleep, benchmark check, or external fault lookup. It adds one ordinary
snapshot and protected capture write per incident, plus the existing tool
request/response round trip for a typed plan application. Existing `responder_tool_timing`
`capture_ms` and `total_ms` include this work.

## Join captures (joined alerts and new findings)

When alerts join an open incident's alert set, or a finding first becomes
active in the open incident without joining it (a clue such as a store's state
or a drift, a Kubernetes condition, a learned detector's finding, a finding
attached before launch), the controller stores the state of the observation
they appeared in as `open@join-<n>.json` (with `open@join-<n>-recordings.json`),
once per pass; `<n>` is a count the controller keeps in its persisted state
(a failed capture uses up its number, so numbers can skip). A finding is
captured once per incident (deduplicated by finding key) and at most 6 passes
take new findings; a failed capture keeps its findings for the next of those
passes. Joined alerts are bounded by the join window. A
fault that started after the incident opened shows only there. Each has
`join-<n>-context.json`: `joined_keys` (the alerts of that pass),
`new_findings` (the findings that first appeared in it, in key order), `known_writes_before`,
`write_sources` (`automatic_stage`, `responder_plan`, `agent_recording`,
`repair_action`) and `recording`. `responder_plan` is also set when a
plan application (the stage's or the agent's) was still running at the capture;
`recording: false` with the recording on means an SDO operation held the loop then. Unlike the opening captures, a join capture
can follow SDO's or the agent's writes; `known_writes_before: false` means none
known, not none made (with `agent.recording` off the agent's direct writes are
invisible). A Diagnose that matches a join capture taken after writes may be
matching state a write made. Nothing gates on this; read it when a learned
playbook misfires.

Every reader of open captures includes join captures: the own-incident replay
and incident-plan test (all `open@*`), the match-key origin of a playbook that
ran (`detect`, `pre-apply`, then joins), fixed-boundary re-reads and repair
receipts. A new playbook's first corpus case comes from the capture its
own-incident replay matched (`open_at: join-<n>` for a later fault), else the
opening capture.

A reflection work item's `capture_open_phase` (broker ledger and outcome
`reflection_eligibility`) names the open capture its origin evidence is in:
`detect`, `pre-apply`, `join-<n>`, or empty (`settle` only in older captures).
Runs before the schema allowed `join-<n>` failed every closure attempt of such
an incident with `capture_open_phase: must be in list` and ended
`CLOSURE_FAILURE_REASON_RETRY_EXHAUSTED`: no outcome, learning or closing turn.

Phase timing attributes slow calls. `responder_tool_timing` and the controller's
`observation_lock_held` warning (a hold of 1 s or more; `holder` names the pass) carry a
`phase_ms` group and `unattributed_ms`, always on. Each phase is charged only its own time
(a phase begun inside another is subtracted from it), so the phases plus `unattributed_ms`
equal `total_ms` / `held_ms`; a large `unattributed_ms` means the time went in code no
phase names. Controller step phases: `dispatch_completions`, `retire_expired`,
`early_report`, `broker_completions`, `queued_reflections`, `head_poll`,
`source_inventory`, `snapshot` (the controller's own share of the snapshot), `drift`,
`onboarding_reachability`, `setup_health`, `detectors`, `adopt_ownership`,
`close_incident`, `dispatch`. The agent-facing verify hold has `snapshot` and
`closure_source`. Snapshot layers, in both records: `kubernetes_cache`
(with `kubernetes_cache_lock_wait`, `kubernetes_cache_scope`,
`kubernetes_cache_scoped_read` inside it), `traffic`, `pod_admission`, `usage`, `logs`,
`pod_reads`, `vantage` (and `vantage_lock_wait`), `app_state`, `metrics`,
`onboarding_snapshot`, `read_view`. Responder tool phases: `snapshot`, `corpus_capture`
(the disk write), `detectors`, `diagnose`, `preapply_capture` with `preapply_snapshot` and
`preapply_capture_write`, `checkout_state`,
`persist_application`, `executor_apply`, `verify`, and `source_comparison` with its own
`source_comparison_snapshot`; the source comparison is not part of `capture_ms`.
`preapply_capture_write` covers the object capture, the boundary observations and the
planned objects' source comparisons, which run concurrently. All of them read live objects
and stay before the write. An automatic-stage apply has no `preapply_snapshot`: it
reuses the snapshot the stage diagnosed and planned on, since nothing is written in
between. An agent's apply still takes a fresh one. A source comparison at a boundary
reads that boundary's snapshot; `source_comparison_snapshot` appears only for a
comparison that has none. A layer
used by two snapshots in one call (for example the apply's verify snapshot and the
source-comparison snapshot) reports their sum. Read the largest phase before changing
locking.

Captures do not invent primitive recordings. New pre-apply recording files begin
empty; snapshot `readings` may already hold actual detector reads made on that exact snapshot.
Only actual primitive reads may supply replay answers. Shared runtime reads add optional
`metrics`, `alerts`, `traffic`, `reachability`, `pod_reads` and `readings` snapshot fields. These fields
survive JSON capture/load, including unavailable results. Before the fix that put `traffic.WindowSet` and
`metrics.ResultSet` in `inputs.Sources`, controller captures (taken through the cycle read view)
had no `traffic` or `metrics` fields: their absence in such a run is that bug, not an idle generator. `readings` uses the existing
PrimitiveCall method/arguments/result/error shape. A failed call also carries `error_class`
(`absent`, `refused`, `unavailable` or `invalid`; the memory-host receipt's `error_class` is the same
field). Read it before concluding a read "failed": a `refused` catalog login or an `absent` object is an
observation the program may reason on, `unavailable` is "SDO could not observe", `invalid` is a program
bug. A recording with no `error_class` predates the field and reads as `unavailable`. `DatabaseUsers`
captures are keyed by target **and credential reference** (never a value), so a program that tries an
admin credential and falls back to another leaves one recording per credential; before this key the
second credential's call was dropped and the fallback could not replay. Later Diagnose calls remain in the
existing phase-specific recording files; metrics/traffic calls are recorded there too. An oversized memory-host reply
records the bounded SDK observation with `error_class: unavailable` and the memory-host message-limit
error. Replay applies that limit for the same method and arguments before snapshot fallbacks. An error-less read that aborts on the limit is
transport-unavailable evidence, while `QueryMetrics` keeps the query and error in its typed result.
Repeated logical reads can appear even though the runtime served one cached source read.
Count source cost separately; a recording count is not a network-request count. A late ConfigMap
failure can be diagnosed from the Deployment reference, missing ConfigMap and
current Pod state in the snapshot. A pre-apply capture is later open evidence,
not proof of a fault type, listener behavior, or successful repair by itself.

## Cold developer source revisions

A harness `developer_source_receipt.json` records a pre-controller source patch:
`parent`, `commit`, `patch_sha256`, and, for a newly created commit, `memory_tree`.
Resolve both Git commits and require the patch commit to preserve the `.sdo`
tree. The idempotent replay receipt can omit `memory_tree`; derive it from the
recorded commit. This is setup provenance, not a broker acceptance, live
operator update, incident outcome, or trust credit. A later stage may inherit
accepted learning as well as developer commits; compare actual artifact hashes
before attributing a verdict to the original memory.

Scripted artifact probes can compile unchanged learned programs against a
current SDK and feed synthetic or real cluster observations. Require the
artifact hashes, source revision, observation/probe provenance and binding.
Distinguish hermetic fakes from live reads. Such captures demonstrate artifact
behavior, not model recovery or full controller execution. A proposed action
is not an applied action. Require strict receipts and proxy history for writes,
verification and accepted learning; retain missing evidence as unknown. A
healthy-source negative with stale health alarms is a false alarm even if the
normal fault gate blocks. Do not bypass that gate or invent an injected fault.


## Scoped observation captures

`scoped_observation` version 1 contains accepted `generation`, versioned `scope`, per-target `statuses` and credential-free foreign objects. Targets use API version, kind, namespace and (for cluster webhooks) name. Generation binds accepted commit and policy identities; do not compare object inventories across generations as drift.

Only `observed` means a complete read, including a successful empty list or named webhook NotFound. `forbidden`, `unsupported` and `unavailable` are evidence gaps, never absence or health. Captures retain those statuses for offline accessor errors. A denied detector dependency cannot clear a finding; incomplete coverage suspends healthy baseline promotion. Regrant requires a fresh read and retains comparison with the prior observed state.

Foreign Deployment captures exclude all environment values/references, command/args, volumes, probes, annotations and free-text status. Webhook URLs retain origin only; CA bytes are digest markers. Service/Endpoints projections exclude arbitrary metadata and endpoint target references. These are safe views, not complete Kubernetes backups. App-local ConfigMap capture-only redaction is unchanged. Scoped polling uses no foreign Secret reads and no webhook-wide list.

Incident requests and closures persist `observation_generation` as provenance
only. A scope change during an open incident never supersedes its evidence or
fails its closure: the closure recheck and verification run under the scope in
force, and diagnosis continues. `open@detect` remains historical evidence.

## Generic object captures (CAP1)

Snapshots also contain `objects`, a canonical array of versioned unstructured
Kubernetes objects. Discovery lists every nonsecret listable kind in the app
namespace and all namespaces touched by session actions, primitive/CLI reads,
API-history envelopes or findings. Cluster objects require explicit references.
`open@detect` retains its original boundary; newly discovered session scopes enter
pre-apply and fixed captures. Plan pre-apply captures include the plan's targets
before the mutation receipt exists. Secret resources are never requested.

Generic objects preserve unknown API fields and support SDK `Object` reads and
JSON-pointer `SetField` replay. Legacy typed arrays remain a compatibility view;
AD1 `pod_admission`, scoped-observation statuses and telemetry remain intact.
Generic objects are authoritative when both representations are present.
ConfigMap opaque values remain redacted; JSON configuration documents retain
operational structure with credential-named entries removed, and boolean strings
remain available. Last-applied copies, managed fields and credential-named env
values are removed recursively. Generic foreign objects therefore contain more
operational fields than the older scoped projection; do not mistake the older
scoped arrays for the entire captured object.

A discovery/list error fails capture explicitly. A protected missing or oversized
snapshot is an evidence gap. Capture/replay does not establish a successful live
repair, and synthetic fault tests do not grant program trust.

## Controller-owned healthy reference

Before opening an incident, the controller retains the clear evaluation adopted
by its configuration StateBaseline, including recorded reads and a bounded TCP
sweep of declared Service ports and selected Pod ports. Refused ports may be
normal healthy behavior. Active/candidate references are private runtime storage keyed
by accepted source commit and observation time; candidates retain their original
recordings throughout healthy settling, and obsolete private captures are pruned; incident open freezes it under the protected
session corpus `healthy/healthy.json`, with its source/time identity in the adjacent
`reference` file. Later repairs and healthy evaluations
cannot replace that incident's reference. `StateTracker.BaselineAt()` and closure
`state_changes.baseline_at` identify the same adoption boundary.

Reflection acceptance selects this frozen reference through shared memory check
on both the CLI and broker. An agent-authored corpus `healthy.json` (often a fixed
state) and the legacy caller-supplied baseline never replace it. Missing required observations and active learned findings fail with
`detector.healthy-baseline` (one diagnostic per detector, path = its detector directory; the
replay runs as its own stage only after every other generated test passed, so it never hides a
registration or `detector.controller-start` failure); a
missing reference only skips the replay and is recorded as a coverage gap. A failure is
pre-existing only when Check replays the accepted base tree through the same compile runner on the
same healthy sample and the base fails with the same detector and violation (cached per base
commit and sample). It becomes a `pre-existing (also fails at <base>)`
coverage gap (an `SDO-Coverage-Gap` commit trailer on acceptance), not a rejection. Baseline TCP sampling is bounded; an omitted read is
an evidence gap, never a fabricated successful probe. This replay establishes
quietness on the known healthy app, separately from positive repair replay.

Executable cause bindings also require an opening primary-resource finding,
at least one successful timed repair in the cause, and fresh independent clearance
for every cause resource after the latest cause mutation. Unwritten symptoms need
opening and recovered observations, not a mutation receipt. Related resources
on an opening finding count as symptom observations; a written target that an
opening finding names must clear its own primary-resource finding. On a `success`
outcome, a written target no opening finding names is covered by another cleared
finding whose primary resource is in the same cause (a related-only match never covers). Program bindings must
cover mutation targets; symptoms can be read through the replay snapshot. Aggregate success does not prove every reported cause;
ambiguous same-resource cause groups abstain. Failed outcomes additionally require
controller eligibility. Outcome `detector_history` retains post-response incident
evaluations and complete controller-verify evaluations with current finding
fingerprints, allowing a proven repair to survive an unresolved peer. The final
health-detector state remains health-only. Missing historical fingerprints remain
an evidence gap, never fabricated clearance.

## Database credentials and catalog boundaries

Typed database plans retain env or target-namespace ConfigMap key/assignment references only.
Only the executor resolves ConfigMap contents, through private exec stdin/environment; captured
ConfigMaps retain key names without values. Raw EnsureDatabaseUser actions capture their measured
pre-repair DatabaseUsers catalog, so reflection need not invent an observation after a manual repair.
Within one immutable capture boundary, the first observation of each Pod/container/database catalog
wins (including unavailable reads); later calls cannot overwrite it with restored state or establish
an unobserved authentication configuration. Fixed-phase reads remain separate. No Secret data is read.

## Typed logs and resource usage

`LogsWithOptions` recordings bind Pod and upstream `corev1.PodLogOptions`
(container, previous instance, exclusive since time/seconds, tail, timestamps and byte cap).
`PodUsage`/`NodeUsage` bind the resource and preserve upstream metrics.k8s.io/v1beta1
`PodMetrics`/`NodeMetrics`, including quantities, container identity, timestamp and window. They use the existing
PrimitiveCall shape and phase rules. Missing metrics-server, malformed samples and
unrecorded usage remain unavailable errors, including offline replay; never infer
zero usage or borrow a fixed-phase sample to explain opening state.

CA bundles in generic capture objects and typed webhook observations are SHA256 projections. `WebhookCAMatchesSecret` records only its reference arguments and boolean result. `SyncWebhookCA` receipts carry the reference-only action plus `action_reports[].webhook_ca_digest`; CA bytes and Secret documents never enter these receipts. The operation is irreversible and has no stored preimage.

Generic action recordings and application JSON/protobuf receipts apply that same CA projection to response bodies, before/after images and delete preimages, including embedded last-applied annotation JSON. Raw compensation images remain private execution state; published digests must never be interpreted as certificate bytes for replaying writes.

## Snapshot file form

Captures and corpus snapshots written since CORPUS1 use `object_snapshot_version: 2`:
every captured object is stored once, in `objects`. The typed lists (`pods`,
`services`, `configMaps`, ...) are omitted and rebuilt from the namespace-local
objects on load. Version 1 files carry each namespace-local object twice (in
`objects` and its typed list) and stay readable. A snapshot whose typed lists
are not exactly its objects keeps them and is written as version 1.
With `jq`, filter `.objects[] | select(.kind == "Pod")` rather than `.pods`;
the reflection tool `capture_fields` serves typed sections for both forms.

Provenance digests name snapshot content. `sdktest.SnapshotDigest` hashes the
canonical form, so the version 1 and version 2 files of one capture have the
same digest; a label digest of the exact old file bytes also still matches.

Script capture identifies Secret resources by the API path and retains only
their identity, including collection preimages whose items omit TypeMeta.

## Snapshot size budget

Every captured snapshot (`open@*`, join captures and `fixed.json`) is capped at
`MaxCapturedSnapshotBytes` (4 MiB, the fastloop checkpoint limit on corpus
files). Three rules keep a capture under it:

- **No snapshot-answered readings.** A capture never keeps a reading the
  snapshot answers from its own frozen fields: a successful `TrafficWindow`,
  `MetricResult`, `QueryMetrics`, `AlertsResult` or `ServiceReachability` read
  whose answer it stores. Replay never consults those readings.
- **Objects stored once.** Each namespaced object is stored once, in
  `objects`. `nodes` is written as it is, so a snapshot with Nodes no longer
  falls back to the version-1 form, which also writes every typed list.
- **Trim order when over budget.** A capture over budget drops trimmable kinds
  first and re-measures. Only then, as a last resort, does it drop protected
  kinds (Pod, Deployment, StatefulSet, Service) and frozen observations or
  readings, largest first. `trimmed_objects` counts drops by kind, and counts
  observations by read method as `read:<Method>`.

Before these rules, a large app (about 50 Pods/Deployments/Services in a large
microservice namespace) failed the `fixed` capture with "the protected kinds
... alone are too large", and the incident never closed.

Read a nonzero protected-kind or `read:` count as an evidence gap in that
capture, not a capture failure. Own-incident replay reports such a NoMatch as
unverified, not failed.
