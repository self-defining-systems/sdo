# Native incident restart evidence

### Open incidents after controller restart

The controller is the only application writer. Within a process it applies a
plan, reports independent verification and leaves rollback to the responder (a partial multi-write failure is compensated). A restart
never replays or compensates a stored application, rollback or pending write.

`<IncidentJobName(incident_id)>-tools-state` still uses the CAS state store.
Its `runtime-state.json` is canonical `ControllerState` ProtoJSON;
`responder_tool_state_json` (field 35) is base64-encoded version-2 JSON with
`IncidentID`, `SourceCommit`, `Batches`, `MaxBatches` and `FailureSignals`.
These are attempt limits and revision-bound outcomes. Prepared plans, application
handles, patches, pre-images, rollback progress and tool histories are not saved.
Version-1 state contributes only identity, budgets and failure signals; its old
mutation records are ignored. A restart cannot restore an old handle or increase
the saved response budget. The responder continues or redispatches against live
state and prepares a fresh plan when needed.

Failed responder verification adds
`application_verification_failure:<program_id>@<accepted_dependency_revision>` to
`FailureSignals` and saves it; `apply` does not roll back. It survives any later
responder-issued rollback and restarts without retaining executable application state. A successful
retry does not erase the earlier revision's failure or restore its trust.

Incident-open `playbook_coverage` survives prepared-task replay and is copied unchanged into the outcome. No automatic apply or fast-path restart marker is used. Native receipts require responder Job evidence.

Outcome `PlanApplication` fields 11 (`pre_images`) and 13 (`patches`) are reserved.
Concrete `actions_applied`, verification and timing remain durable evidence.
Controller-state and broker-ledger readers discard only those retired fields
from prior builds; other unknown fields remain errors.
Rollback UID/resourceVersion guards and the refusal of reordered named lists
remain in process; there is no durable rollback owner or cursor.

Sources: `controller_state.proto`, `program.proto`,
`runtime/kubernetes_job_dispatcher_state.go`, `runtime/responder_loop_state.go`,
`runtime/plan_executor{,_receipt}.go` and `runtime/playbook_coverage.go`. For accepted success/failure evidence, see
[program trust evidence](fastloop-results.md#program-trust-evidence).

Foreign NetworkPolicy drift uses the existing typed DriftEvent evidence: `source` states absence from accepted source and the `spec` field records create/edit values. Admission requires a confirmed source-absence read and reviewed kind, not a failed source lookup. Current repeats require findings from independent learned detectors; accepted-source drift remains `drift.unexplained`, and source verification checks policy deletion. Historical `drift.networkpolicy-service-isolation` entries came from the retired proactive path. Normal controller churn remains excluded.

Current controllers have no namespace sweep or program confirmation timer. Retired `program_sweep_cursors` are discarded at durable-state decoding; synthetic program tracker and batch entries are retired on restore, while registered detectors and accepted-source drift are preserved.

Primitive recordings now carry optional `phase` metadata (`open`, `fixed`, or `healthy`); omitted phases mean `open` only. Generalization and rename replay select the matching phase instead of reusing open answers. Since the captured healthy snapshot equals fixed, healthy replay uses fixed observations unless explicit healthy observations exist. The responder source tool records `DiffAgainstSource` through the same live read view, including source absence, even before any program exists. At verified closure the controller repeats inspected primitives against the captured fixed snapshot and appends actual `fixed` observations to each protected open recordings file. Missing later observations yield Unknown, never invented healthy answers.

Program revision identity includes the accepted program directory and its transitive shared-library import closure. Unrelated libraries do not reset trust; changed imported helper sources do.

Memory publication keeps compilation, imports, changed-source formatting, ownership, hygiene and receipt provenance checks. All replay/test verdicts are informational: open NoMatch, post-plan Match, unavailable observations and missing cases never reject saving. Replay still uses production planning and effect semantics where evidence exists. Existing `mitigation_replay_notes` retain results and reasons; inconclusive replay uses `STATUS_SKIPPED_UNREPLAYABLE_EFFECT`. `program.replay-observation` notes persist in the incident reflection ledger and accepted commit trailers. These notes grant no live effect proof or trust.

Corpus acceptance supplies no origin credit; current trust consumes only persisted covered instances. Verified successes and revision-attributed failures are informational counters. Equivalent
ad-hoc repairs retain bound plan-equivalence receipts and post-repair NoMatch;
unrelated repairs in the outcome do not suppress credit. Every planned resource
needs a successful receipt, exact observed plan equivalence, and independent
outcome success. Match-to-NoMatch alone earns nothing. Summaries distinguish verification and mutation. Each program earns at most one
success per outcome; failed applications retain their writes for the responder and increment failure evidence.

Source-comparison recordings preserve the accepted manifest fields and the full observed fields in `result.text` as `accepted: <JSON>\nobserved: <JSON>`, even when `changed` is false. Missing objects use `null`. The accepted side never contains live fields retained by the server's normalization. Compare relevant fields directly, including absence: `changed` describes whether replacing the object by accepted source (a server dry-run update; declared-field projection offline) changes it, so a foreign list entry or a swapped probe handler is a change, while an undeclared map key another manager added counts only through the acceptance record. Source revision and kubectl last-applied bookkeeping annotations are excluded. Existing archived recordings are unchanged.


One agent session works an incident at a time, and SDO never escalates (records before this change may carry `escalated_at` and the `escalated` class). The dispatcher persists one task record per session (`Continuation` in the responder tool journal, `Attempts` fixed at 1, `Generation` = `IncidentRequest.session_generation`). A finish before Recovered is answered with Go's facts plus the fixed ask `NotRecoveredAsk`: in the turn for Claude (log `responder_finish_denied`), and after a turn by resuming the same provider session in the same worker once SDO's last write settled and one stability window passed (`responder_session_resumed`; the worker polls with the `finish` tool command, which records no tool call). Two resumed turns that cleared no member of the failing alert set, an unresumable session (`responder_session_unresumable`) or the response deadline end the worker; the controller then starts a fresh session (`responder_session_restarted` with `generation` and `start_at`; the request carries `session_generation` and `prior_session`), paced 2 min doubling to 30 min after turns without progress (`ControllerState.session_progress` holds the baseline, no-progress count and delay). Count sessions per incident from those log lines and the Jobs' `session_generation`; an open incident always publishes `busy_until`. Inspect responder tool state, the per-task checkpoint and controller verification evidence; optional usage totals remain unknown if any component is unknown.

A request-metrics alert in the alert set (opening or `joined_keys`) is held by its incident: it clears only when a later step confirms recovery, the newest window is quiet, or the whole lookback is failure free. While held without a failure its summary reads `recovery not confirmed (newest 30s window: N requests, ...)`; records before this change printed `0 of 0 requests failed` instead. Counts are what the application answered beyond SDO's own probe requests, and a residue within one step's worth of them plus one (Prometheus `increase()` extrapolation) counts as none, so a route only the probes call is quiet. If such an alert outlives users' recovery, look at its route's volume beyond the probes and its routine 4xx share.


Controller verification also emits `controller.rollout/deployment-rollout-pending` findings for incomplete Deployment generations and active old-template Pods related to current findings or recorded writes in the incident namespace, including recorded-action repairs without a plan application. Evidence joins Deployment → ReplicaSet → Pod by owner UID and names ReplicaSet failures, Pod scheduling/container failures and owned Warning events. These findings use the existing `findings` and continuation `still_broken` fields; an accepted template write or old Ready replica does not establish recovery. Service selectors and owner identities preserve the incident scope; helper workloads, unrelated Deployments and other namespaces are excluded.


Verification after a completed responder is controller-owned work. The dispatcher returns promptly rather than polling observation windows; `ControllerState.verification_deadline_at` is retired. `sdo verify` exposes `verification_blockers: [{detector_id, reason}]`. A verified closure whose closure-time recheck never saw a complete observation window still commits a receipted `unconfirmed` closure, never `OwnerLost`; its `unconfirmed_detail` names incomplete observations and its partial pending evaluations reach `OutcomeRecord.detector_history`. A live controller recovering a harvested result owns closure even during maintenance.

On a closure failure or missing receipt, the benchmark preserves `sdo-controller-state.json` in the row's artifact directory and controller logs under `sdo_runtime/controller_logs/` before any subsequent lane wipe. Export attempts are independent: an unreadable state does not suppress logs or replace the original error. Deferred receipt publication copies the state snapshot too. These are eval diagnostics, never production verification inputs.

When the state contract refuses a controller state, the controller drops only the refused records, keeps the rest, and reports `invalid controller state repaired` (after a restart, `invalid saved controller state repaired`) with the dropped field paths. An open incident stays open and its responder dispatch is kept; the note is also in the deterministic stage report's `error` as `records dropped from invalid controller state: ...`. Only a closure that had already begun and whose payload cannot be stored commits as failed with `state_persistence_failure={reason: state_persistence_invalid, detail: ...}`; runs of earlier builds also recorded that on incidents whose alerts were still active. Do not credit dropped action or health evidence as a repair. Database action/repair `failure_reason` uses the common contract vocabulary (`execution_failed`, `authorization_denied`, `outcome_unknown`); safe database-stage diagnostics remain in the application error.

A source reconcile with post-write admission or rollout residuals records `source_residual` in both the action report and controller repair receipt. This is failed convergence evidence, not a rejected receipt: preserve its timing and applied writes through pending-closure persistence. Historical builds whose repair-receipt vocabulary omitted this value instead produced `state_persistence_invalid` and discarded the affected result; do not interpret their missing timing or usage as zero.

### Responder to reflection writer hand-off

The built-in worker stores versioned writer ownership under the incident session's
`thread-ownership/<sha256(provider:session_id)>.json`, serialized by a stable
sibling `.lock` file. `active` means the writer has not confirmed closure;
`released` is persisted after process reaping or a positive Kubernetes observation
that the recorded owner cannot still write. The owner records its namespace, Pod
name, immutable UID and container from the downward API before exposing its
provider session. For the exact UID, a terminal Pod phase or the current agent
container terminated under `restartPolicy: Never` permits release; an exact named
GET returning NotFound also confirms absence of that recorded Pod. Another UID,
lastState alone, deletion/heartbeat age, timeouts and API errors never confirm
release. `termination_confirmation` in the same record retains the observed
worker identity, kind/reason, observation time and available container finish,
exit and resource-version evidence through subsequent resumes. Reflection
waits at most 30 seconds (within its existing turn budget) for that release,
then exclusively claims the same session. The role transfers from responder to
reflection permanently; stale responders cannot reclaim it. An OS lock released
by a process crash does not itself prove writer release. Restart reads the same
record and may obtain the positive Kubernetes confirmation above:
missing/malformed identity yields `session_handoff_invalid`, an unreleased writer
yields `session_handoff_timeout`, and an unavailable provider session yields
`session_unavailable`. These are terminal failed reflection decisions, with no
provider resume retry or implicit fresh-session fallback.

Responder tool checkpoints now retain `ApplicationEvidence` as ProtoJSON application facts plus a pending marker alongside `CompletedRepairs`. Controller-only owner chains also persist alongside the display receipt, remaining excluded from responder feedback. Recovered application IDs, program IDs and verification results reach final and early-closure outcomes through the evidence-only `ApplicationEvidence()` projection. `PlanApplications()` remains process-local; restart restores neither live application handles nor rollback authority, and retains the consumed repair budget. Missing application evidence in older checkpoints can leave a program receipt unowned; do not infer hand repair from its `program-plan` kind alone.

A worker's `failed` self-check can precede rollout settlement. After independent
stable recovery, the controller freezes a completed result with no unresolved
findings, preserving the earlier failed report in verification evidence named
`responder_report_before_recovery`. The original worker result is unchanged.
Dispatch/Job failures, external completion without detector authority, and
incomplete recovery never receive this projection. Program credit still requires
complete API history and settled application evidence; successful incident
closure does not certify those separate facts.
