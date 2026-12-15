# Outcome and program evidence

## Outcome records

Programs live in `.sdo/playbooks/<fault-class>/` (`diagnose.go`, optional `mitigate.go`, tests and guidance), helpers in `.sdo/lib/`, and labeled captures in `.sdo/corpus/`. Reflection edits isolated checkouts; broker acceptance requires the shared compile/generalization/rename replay validator. Presence alone proves neither use nor mitigation: join outcomes to accepted commits.

For every new captured corpus case, including additions for an existing program, `open.json` must copy controller capture bytes from `open@detect` or first-mutation `open@pre-apply` (historically also `open@settle`). See [capture boundaries](capture-boundaries.md) for phases and evidence gaps. Reflection copies selected open/fixed/primitive recordings into corpus files and labels their incident ID, selected `provenance.open_at`, digests, bindings and root-cause IDs. The healthy snapshot is the verified fixed capture with a same-kind peer binding. Cases store each distinct snapshot once: a missing `healthy.json` (or `open.json`, for fixed-no-match and session cases) means `fixed.json`, and the broker removes byte copies of `fixed.json` from new cases. Older cases keep their copies and stay readable. Private captures live under `.sdo-runtime/sessions/<incident-hash>/corpus/` until pruning.

Go-written cases (`RecordCorpus`, from the native broker) also label `opening_keys` (the alerts the incident opened on, from `recovery_verification.opening_keys`) and `suspects` (the resources its findings named); schema 8, both optional, absent on earlier cases. A playbook the closing turn introduced gets its first case the same way, from the incident's own capture, with `root_cause_program_ids: [<new id>]` and an empty `peer_bindings` (a healthy peer is the second instance of a program; an absent one replays the healthy capture on the case's own bindings). If no such case exists for a new playbook, the controller log has `corpus_case_not_recorded` with the reason (missing capture file, or the playbook declares object roles). A playbook's match key is derived from outcomes at load time and never stored: `runtime.ProgramCreditIndex` credits (opening key, bound `component` object) pairs to a playbook only from a `success` closure whose last write was that playbook's own verified application (a later write that is not the application's, or an escalated, failed, unconfirmed or rolled-back closure, credits nothing). A playbook with no pairs keeps today's finding binding.

The shared validator compares added cases against protected captures; missing context is `program.capture-unavailable`, and incident/hash/byte mismatches are `program.capture-provenance`. Self-reported digests are insufficient. Captures omit sensitive environment values and Kubernetes write metadata. Synthetic NoMatch cases require `no_match_program_ids` and `synthetic_no_match_reason`; older cases without provenance are author reconstructions. Every accepted case, including legacy or synthetic cases, is immutable against the base commit (`program.corpus-immutable`). Add new IDs for new evidence. Changed Go must already be gofmt-formatted; the broker preserves authored bytes.

Reflection may report `learning_decision=sdk_gap` with `fault_class`, missing `primitive`, `reason` and `scratch_script`; an updated decision may also carry gaps. Join ledger `reflection_decision` to the immutable outcome by incident ID and commit. A gap is not an accepted program. Acceptance requires the reflection commit and broker validation. Partial playbooks may save individual mechanical or receipt-linked RunScript steps plus README orchestration; `updated` with scoped `sdk_gaps` records useful learning alongside remaining gaps, including within one repair. Verified, specific README-only guidance is accepted memory but supplies no executable coverage and is never auto-applied. Replay verdicts never gate saving. Results and reasons are retained as `program.replay-observation` entries in the incident reflection ledger and accepted reflection commit trailers; existing mitigation replay notes also report them. Compilation and receipt provenance remain required, and global recovery still needs independent closure.

An exhausted output correction records a failed worker result, ledger `learning_decision=failed`, its error, and `reflection_processed=true`; closure completes without a reflection commit. The previously committed successful outcome remains the mitigation record. Repeated identical requests are not distinct learning attempts.

`OutcomeRecord` is defined in `sdo/contracts/proto/sdodev/contracts/v1alpha1/outcome.proto`. Go stores versioned per-incident documents at `.sdo/outcomes/<sha256(incident_id)>.json`; only the broker writes them. Reflection receives typed current/prior records. Only the current schema is supported: retired outcome streams and renamed fields are not read or imported, and an incompatible repository fails before memory is read. Join incident IDs and outcome commits to the native ledger and `production-receipt/v2`. Fields include:

- `incident_id`, `source_commit`, `deployed_commit`;
- `drift_events` retain controller-observed refs, bounded old/source/new fields, manager/operation/time and `classification` (`fault` for a learned match, otherwise `unexplained`). Current ordinary responder results may return exact event assessments with legacy `investigation_verdict`, `investigation_reason` and `investigation_evidence` spelling. Go validates them against incident observations; a bug requires source contradiction plus relation or impact evidence. Only checked benign labels in accepted outcomes suppress the identical manager and current/source observation after restart/reset. Bug and unsure never suppress repeats. A benign no-op is `cleared_without_action`, with no mitigation/trust/learning credit. State retains bounded drift history plus exact checked source-inventory acceptances in `accepted_source_drift`, bound to application-source identity in `accepted_source_drift_revision`; these acceptances do not grant cause verification or repair credit. Health and every retained synthetic drift finding must clear; source errors, missing bindings and Unknown remain unresolved. Learned deletion needs explicit NoMatch per retained binding. Ordinary captures use the incident session's `open@detect` phase. Ownership adoption retains counts, managers and retry diagnostics. Historical runs may contain investigator state and a separate verdict ConfigMap; current releases remove both.
- detector history, findings, and final health-detector state;
- surfaced, inspected, confirmed, rejected, and applied playbooks;
- confirmed root causes. Newer results give each cause `evidence` (live items only: `detector-finding`, `synthetic-traffic`, `state-change`, or `live-observation`, each with `source` and `observation`), `explained_detectors` (detectors that must clear after the fix), `static_context` (scripts, manifests, ConfigMap bodies, or notes that motivated the hypothesis but prove nothing), and `cause_class` (SDO's closed mechanism vocabulary, such as `network-delay`, `config-value-wrong` or `data-corrupt`; `other` when none fits) and `reach` (`in-scope` or `out-of-reach`). Responder-reported causes always carry both; controller-synthesized causes and older records have them empty;
- `classification`: current records use `failed` (responder Job or dispatch failure, or an `incidents reset`; no verification timeout closes an incident any more), `escalated` (historical only: before SDO stopped escalating, the responder ended before Recovered held and no agent turn followed; new closures have no `escalated_at` and an incident stays open with fresh sessions until Recovered, reset or a page's bound), `cleared_without_action` (verified health with no accepted source repair, no successful repair action and no SDO plan application that wrote between detection and the clear; in older outcomes a handed-off stage write whose receipt read FAILED for credit reasons, such as a stale `rollout_pending` error or a `SUPERSEDED` settlement, also left the clear `cleared_without_action`), `unconfirmed` (verified closure whose closure-time recheck saw only incomplete detector windows or unavailable observers until its bound; a denied observer instead fails the closure with `OBSERVER_DENIED`; the closure carries `unconfirmed_reason`/`unconfirmed_detail` and its final states moved to `partial_detector_states`; not a failure and not strict mitigation; `CLOSURE_UNCONFIRMED_REASON_DATA_MAY_BE_LOST` (no longer written since the no-restart-rules change; data effects are recorded evidence only) was health-clear, but a `holds_data` workload lost its Pods during the incident with nothing persistent to restore it; such an outcome's `detector_history` holds a pending `controller.data-at-risk` entry whose `reason` names the workload, and it still reads as holding no verified repair or publishable learning; `CLOSURE_UNCONFIRMED_REASON_OBSERVATION_INCOMPLETE` whose `unconfirmed_detail` reads `not recovered by the verification bound: ...` is health-clear, but an opening user test had not passed again after SDO's last write settled when the closure froze; `recovery_verification` has `opening_keys`, `since`, `writes_settled`, per-write `writes[].settled_at` and `stable_since` (records from #1175 until the Recovered change also carried `probed` and per-component `components[]` strengths, now retired and dropped on read; such v7 closures that were `unconfirmed` for weak strength keep their label; historic receipts may carry `plan_applications[].restored_source`, likewise retired)), or `success` (verified health and a repair). Data effects are evidence, never a classification input: the closure's `source_check_notes` carry one `data effect: a <verb> reached <Kind/name> (holds_data) with effect <class>` line per applied effect, and for `unknown`/`data-write` whether a backup of this incident held the records it could change; the responder's tool-response `action_reports[]` carry `store_backup` records (item count, bytes, SHA-256, store facts) and `data_repair` (before/affected/after counts, named `backup` and `backup_covers`, an invalidation's `source_state`), `store_restore` (a `RestoreStoreItem`'s item key with its `baseline`, `prior` and verified `after` values, `already`, `sessions_ended`) and `store_credential` (a `CheckStoreCredential`'s `result` ok/denied/unreachable and `class`), which the persisted `ActionReport` receipt does not hold; dumps stay in the controller volume under `.sdo-runtime/backups/<sha256(incident)>/<id>/`. Successful outcomes remain eligible for prior-outcome recall. Failed outcomes can dispatch reflection only for independently verified repaired causes, with filtered learning evidence (see [partial repair reflection](native-broker.md#partial-repair-reflection)); their classification and full-mitigation/trust credit remain failed. Root-cause claims are no longer independently verified: current outcomes omit `diagnosis_verification`, and closures/state omit `observed_state_changes`/`incident_observed_changes`. Historical outcomes may contain those fields and the retired `partial`, `external_recovery`, `false_positive`, `false_negative` and `cancelled` classes; interpret them under their original policy rather than treating them as current success;
- the request's `opening_keys` (newer records) are the finding keys the incident opened on: failing user tests or held Kubernetes conditions. Recovery waited on those and on `joined_keys` (user tests or failing user traffic that started failing before the responder returned, recorded in `recovery_verification.joined_keys`); every other request finding is a clue. Records without it opened on all their findings. An incident ended by an operator reset (`sdo-operator incidents reset`, a benchmark harness between problems) has no outcome record: it is an archived failed closure with `CLOSURE_FAILURE_REASON_RESET` and earns no learning credit;
- repair and memory commits, plus structured live repair-action receipts; newer receipts carry `resources`, the objects each action mutated (older ones only a free-form `target`, parsed as `[namespace/]Kind/name` when possible). A receipt says what happened to the action, not whether the incident recovered: report it FAILED only when `failure_reason` is set; `success: true` is applied and verified (for a `program-plan`/`run-script` receipt, its own per-application verification passed); `success: false` with an empty `failure_reason` is **applied**, an action whose own verification never ran because the responder verifies the incident as a whole (typically a responder-driven `program-plan` receipt saying "controller confirmed N applied resource effects"). Current binaries set a reason on every failure path: `rolled_back`, `rollback_failed`, `application_error`, `settlement_rejected`, `application_pending` and `verification_failed` (application-level, on `program-plan`/`run-script` receipts; `rolled_back` also on a rolled-back `mitigation-menu` receipt), plus the per-action `authorization_denied`, `execution_failed`, `delete_not_confirmed`, `outcome_unknown`, `refused_by_sdo_not_run`, `incident_verified`, `source_residual`. **Older records** (binaries before these reasons, including every run of the 2026-11-11 campaign) leave rollbacks, errors and pending applications at `success: false` with no reason. For those, fall back to `success`: treat a reasonless `success: false` receipt as failed, unless it is a `program-plan`/`run-script` receipt (`sdo-program-<application_id>[-...]`) whose plan application in the same record's `plan_applications` was applied with no `error`, not `rolled_back`, no `rollback_error`, no `rollout_pending`, no `settlement_rejection_reason` and `verification_completed` false; that one is applied. `sdo.contracts.repair_action_state` (Python) and `runtime.RepairActionFailed` (Go) implement exactly this. Gates (partial-repair credit, classification, time-to-fix, out-of-reach confirmation) still read `success`;
- responder backend/model and transport-reported usage (`llm_calls`, `input_tokens`, `cache_read_input_tokens`, `cache_write_input_tokens`, `cache_write_1h_input_tokens`, `uncached_input_tokens`, `output_tokens`, `reasoning_output_tokens`, `model_requests`, and `total_cost_usd` when the provider reports it). `cached_input_tokens` is the deprecated alias of cache reads; a record without `cache_read_input_tokens` predates agentshim 0.7, and on Claude its `cached_input_tokens` also counted cache writes (subtract `cache_write_input_tokens` to get reads);
- detected, dispatched, mitigated, verified, and completed timestamps.
- `program_tool_calls` (command, time, request and response JSON, error), `program_runs` (program ID, finding fingerprint, binding source, bindings, verdict, duration, program revision, optional `can_mitigate`), and `plan_applications` (application ID, program IDs, plan, applied/dry-run flags, verification, error, duration, rollback state, applied actions, timing and optional final-equivalence proof; rollback pre-images and patches are not durable outcome fields). `binding_source` is `finding`, `hint`, or `sweep`; sweep runs have no finding fingerprint. Older runs omit this field. `response_loops_used` counts apply batches; `response_loop_exhausted` marks an unresolved budget stop. `program_failure_signals` distinguishes a matching diagnosis after apply, residual detector findings, newly surfaced findings, and ad-hoc coverage gaps. Read the [program trust rules](fastloop-results.md#program-trust-evidence) before counting successes. Every recurrence dispatches a responder; coverage and counters inform its choices. See [agent-selected repair evidence](automatic-repair.md) for selection and attribution.

Tool responses expose logical playbook IDs. The outcome keeps a structured summary with `truncated: true` when a full tool response would exceed 2 KiB. A clean `verify` omits the unrelated namespace sweep. For verified repairs, `timestamps.mitigated_at` is the latest successful repair completion no later than closure completion, falling back to responder completion when no valid completed repair receipt exists.

When a responder completes but health does not clear within the controller's verification window, the controller closes the incident with empty `final_detector_states`; the outcome is classified `failed`. Remaining drift, including admitted owned-field drift and source-comparison errors, never decides this: a health-clear incident closes as success and the outcome keeps the `drift_events` and a `source_check_notes` line per object still differing ("unexplained drift remains on Kind/name"). Late drift can attach after dispatch to the same incident, so inspect the final closure/outcome rather than only the frozen worker request. Historical dev closures before FX2 checked health alone; do not retrospectively assume they ruled out admitted drift. No outcome schema or classification names changed.

Useful queries for the active per-incident outcome documents:

```bash
jq -s 'map({incident_id, classification, repair_commit, memory_commit})' .sdo/outcomes/*.json
jq -s 'group_by(.classification) | map({classification: .[0].classification, count: length})' .sdo/outcomes/*.json
```

Program-run `read_trace` lists the external reads the Diagnose made (`op`, `target`, `outcome`), in order; absent on older evidence. A NoMatch belongs to the condition behind its last read: a trace ending at `log_matches` with `0 lines matched` means the log condition failed and no command ran; one ending at `observe` with `exit 0` means the cause-state check found nothing. An empty trace means the program decided from the snapshot alone.

Program-run `can_mitigate` records whether the compiled registry has a mitigator; `false` means diagnosis-only, and an absent field on older evidence means unknown. It does not establish trust, plan validity or replay support. Responder prompts omit NoMatch runs and report `omitted_no_match_program_runs`; durable requests, outcomes and captures retain the full runs.

Go may add deterministic `repeat-<digest>` corpus cases through normal reflection validation and broker publication without dispatching an LLM, when every cause/matched binding has verified plan-equivalent repair evidence. Corpus-only decisions are `updated` with no changed playbook IDs; no README annotation is needed. Trust consumes only the covered instances in the controller-owned, pre-commit eligibility result; adding corpus files supplies no independent credit. Runtime dependency revisions now exclude `_test.go` as well as Markdown; older runs can reset trust on test-only changes. A cleared bound program with another explicit open resource finding is not a failed application; global health is independently required for the final outcome. Older traces can contain false `diagnosis_clear_detectors_firing` and application-failure signals from composite incidents, which prevent trust even when each bound apply response is NoMatch.

When the agent leaves `learning_decision` empty, `validate.DeriveReflectionDecision` completes it from the diff: an empty diff is `no_change` (with the agent's reason, else "the proposal changed no memory file"), any other diff is `updated` listing exactly the playbooks whose files changed; an explicit decision is never replaced. Publication also stamps each changed playbook README's `schema_version`, `owner: responder` and `originating_incident` when absent (`NormalizeAuthoredPlaybooks`, with the broker's incident ID); a value already set is kept.

OutcomeRecord.reflection_eligibility version 1 durably stores Go-owned typed items before the outcome commit. ReflectionRequest.cause_work carries those items grouped by the exact confirmed_root_causes indices/resources; unassigned_work contains ungrouped observations. Covered items require verified equivalent repair; fixed_capture_match items preserve exact fixed snapshots as required NoMatch corpus cases. No other question grants credit. PlanApplication.final_equivalence_verified must be affirmatively true for covered eligibility; false or absent means unproven. An absent fixed verdict is also a question. Fixed negative corpus cases have only no_match_program_ids and provenance naming the SDK fixed-negative phase; they cannot earn origin credit. Validation retries retain the responder session and typed work/diagnostics.

Current reflection workers can materialize positive cases through the typed `create_corpus` tool. It copies the controller open/fixed/recording bytes and derives phase values and SHA-256 provenance; it does not grant acceptance. The broker still compares the proposed bytes independently. The typed `check_memory` input is unwrapped ReflectionResult fields; the final model reply retains the session envelope with `reflection` populated and `incident_result` null. The generated worker guide is `sdo/skills/sdo-memory/references/runtime.md`; generated program API documentation is `sdo/skills/sdo-playbook-authoring/references/program-sdk.md`.

Reflection evidence browsing is a bounded projection only: inventory and field pages carry the accepted outcome commit, incident ID and capture digests. Oversized page items require narrower field selection, not a conclusion that evidence is absent. Full captures and the committed outcome remain authoritative.

`reflection_no_repair_count` on the native ledger and first-party incident row counts the `question/no_recorded_repair`
items of the eligibility: confirmed causes with no recorded successful repair, which leave nothing to save. Before
LEARN3 (2026-10-27) it counted resource/phase pairs with no recorded observation; Go no longer creates those, so
older rows are not comparable. `IncidentRecord` still loads dev-branch rows that carry `reflection_evidence_gap_count` by reading it as `reflection_no_repair_count`. Historical absence is unknown, not zero. `decline_reason=no_recorded_repair` identifies an
actual no-change decline. A nonzero count alone does not establish blocked learning, and already-proven covered
repairs still skip the model.

`no_recorded_repair` items and their count (`no_repair_count`; it replaced `evidence_gap_count`, and older rows are not comparable) are part of the same pre-commit `reflection_eligibility` result. The native ledger projects that saved count for receipts; it does not reclassify recordings during reflection retries. Historical outcomes without an indexed count remain unknown, rather than zero.


Structured plan effects: `SetField.value_from_source` selects the incident-bound accepted manifest; `document_format` and `document_path` identify a JSON/YAML entry within a ConfigMap key. Intent is not health proof. Current execution uses incident namespace scope, current field/UID checks, informer barriers, independent verification and rollback. Missing or stalled observations remain unknown. Preimages stay process-local; durable protobuf applications never acquire mutation journals or replay authority. Historical XV1 traces additionally used expiring content authorization; see [automatic repair evidence](automatic-repair.md).

Object lifecycle receipts add `PlanApplication.object_effects`: operation (`create`, `delete`, or confirmed `patch`), ref, server UID, state (`not_applied`/`applied`/`unknown`), confirmed direct observation, irreversibility, and a `reason` when the executor made an effect the action did not name (a RestartRollout deletes the Pods the workload controller will not roll: OnDelete, or an OrderedReady StatefulSet waiting on an unready Pod). A delete includes a `deleted_pre_image` for inspection only; it is never a restart mutation journal or recreation authority. Create ownership requires its server UID receipt; an identical object after a lost create reply is still unknown. Successful API deletion without confirmed named absence is not verified repair. Create/delete effects report `skipped_unreplayable_effect` in corpus replay and earn no origin credit. Patch effects retain only the UID observed for a completed verified write across the receipt boundary; they serialize no preimages and grant no additional write/replay authority.

Plan application JSON patch `Authorization` describes value provenance in GS1. See [automatic repair evidence](automatic-repair.md) for current labels and historical policy-grant meanings. It does not establish verification or trust credit.


Plan applications now expose `action_reports`: each report names its action index, status (`prepared`,
`applied`, `refused`, or `unknown`), an optional `observed: terminating` for an applied Pod delete whose Pod was still readable, and value provenance. Source values retain `source_commit`, reference and
field path; observed values retain the invocation snapshot's `resource_version`, reference and path; scalar
parameters retain their declaration name. Reports contain no resolved value. Exec reports only `exit_code`,
never stdout/stderr; a refusal or unknown outcome is not verification evidence. DeletePod records an
irreversible named UID effect without a Pod body or recreation authority. ScaleWorkload verifies replicas
through a direct read. Captured snapshots preserve resourceVersions for observed-value provenance while
stripping UID and write metadata. Program bindings now separate `objects` and scalar `values`; object-only
historical corpus bindings remain readable. These receipts describe evidence, never restart mutation journals.
Controller restart state externalizes verbose incident request/result/closure evidence above 32 KiB to immutable canonical ProtoJSON under `<repository-mount-path>/.sdo-runtime/controller-evidence/<sha256>.json`. The ConfigMap annotation `sdo.dev/state-evidence-sha256` binds those bytes to the state revision. The restart document omits initial program runs, result program runs/tool calls and frozen task bytes, including their pending-closure copies. Read the archive for full evidence when inspecting state offline; the storage edge hydrates it before closure/outcome/receipt derivation. Missing or corrupt archives fail closed. Archives are written and synced before the ConfigMap CAS and retained across ambiguous writes and proposal cleanup. Outcomes and strict receipts retain their existing complete evidence contracts; this is a restart-storage split, not a truncation of program history. A state document still over the 768 KiB ConfigMap budget after that split is archived whole there: the annotation then reads `document:<sha256>` and the ConfigMap's `runtime-state.json` is a fitted copy whose long strings end in `…[elided by the controller state budget: N bytes]` (or only `version` when a fitted copy would break the contract). Read the archive, not the ConfigMap, for such a state. Builds before this crash-looped instead ("controller ConfigMap ... over the 786432 byte budget").


Host-owned primitive reads return typed
receipts that enter the existing controller program evidence/corpus sink.
They retain PrimitiveCall interpretation. A host error is not detector clearance
or a successful program run. Correlate activation using host commit/digest and the
native ledger activation receipt; the controller stays long-lived.

Cold partial reflection uses the latest complete controller verification after a
trusted timed recorded mutation; no installed program is required. Over-cap verify
records retain a bounded typed `verification_summary` with complete open-resource
coverage and detector evaluation times. Missing/overflowed summaries cannot prove
absence. Resource-related findings and later mutations block clearance. The full
failed outcome remains authoritative; reflection receives only independently
repaired cause groups and scoped verification evidence. This is learning eligibility,
not global health or program trust; authored program bytes still pass the existing
capture provenance and corpus replay validator. No fixed snapshot is fabricated.

A complete healthy controller verify with zero findings also proves individual
repairs when the global closure is failed. It requires all evaluated detectors
clear and no unresolved flag; classification stays failed. No peer fault is required.

RL1 typed SDK gaps include resources to scope a decline to one confirmed cause; another verified cause still requires its program and detector. First-encounter replay learning can earn one trust credit even when the program did not exist during the repair. This requires a broker-validated reflection commit associated with the controller-verified origin; a later verified program failure is not erased by replay. Controller corpus provenance is optional for session-evidence fixtures; no benchmark grade or recovery verdict is a verification source.

### Applied writes with a pending rollout

`plan_applications[].rollout_pending` is controller-owned evidence that writes landed but a rollout did not complete within its per-mitigation budget (90 seconds, capped by the original response deadline). Its blockers contain resource identities, observed conditions and owned warning events, including Pod creation/admission errors. It is not a verified repair: `verification_completed` and `verification_passed` remain false and the verdict is Unknown. Pending writes stay applied; rollback remains an explicit responder decision. A pending rollout supplies no success/failure credit by itself. Later independent verification remains authoritative. A truncated tool record may retain only a bounded blocker excerpt; the typed native application keeps full evidence.

Incident-open `playbook_coverage` is copied from the controller request into outcome field 35. The match and unexplained-finding lists retain their initial deterministic ordering. Match IDs and bindings link to application/action receipts; coverage alone is not repair attribution. See [agent-selected repair evidence](automatic-repair.md).

The responder's first message is `responder.instructions`: one short instruction line (investigate and fix;
the `sdo` command is available and its skills are named but not required; the return line; never print a
credential), the page (the incident, its opening alerts and onset, the candidate block), earlier attempts' notes and
the result-field line. The return line and the opening come from the task's typed `opening` and
`responder_return` (IncidentRequest fields 48 and 49, chosen by Go's composition): `GIVE_UP` reads "Done is SDO's
recovered verdict; it ends your work. Until then, return only to give up." (before these fields the line read "On
detector alerts, done is SDO's recovered verdict; it ends your work."); `WHEN_FIXED` (a page or an external alert,
which no detector clears) tells the agent to return `completed` once it verified the reported problem is fixed, or
`failed` to give up. Under `response.findings: hidden` the opening is `INCIDENT_OPENING_ALERTS_WITHHELD` and the
task carries no `page`; the first message says SDO's alerts opened it and withholds its findings. A task without
the fields (older runs) is read from `external_message`, `page` and `opening_keys`. It holds no finding and no request JSON,
tells the agent to read no skill and prescribes no first command. The model-facing incident result is only
`findings` and `agent_changes`; the worker fills `incident_id`, `status` and `timing`. Warm/cold strategy,
`responder.incident_data`, inlined playbook bodies and their former part names
were removed. Optional transport instructions remain `responder.additional_context`.
The request still carries controller-built playbook coverage; `sdo detect` shows it. Full worker
requests and durable outcomes remain authoritative. Reflection prompt context
and responder-session resume behavior are unchanged by this responder rewrite.

Failed closures retain fresh post-response detector observations in typed closure `partial_detector_states` (field 21), projected into outcome `detector_history`, including health-detector peers. `final_health_detector_state` remains empty when global closure is unverified; partial clear evidence never establishes recovery. Clearing persistence must finish before a finding is absent from the closure observation. The broker binds trusted mutation receipts and opening primary-resource findings to the latest confirmed detector observation, retains only independently repaired causes/actions in the reflection learning view, and leaves excluded causes as evidence-gap questions. A reflection `no_change_reason` describes that filtered view, not missing evidence in the complete durable outcome. Pending, error, stale or still-present findings confer no executable-learning authority.

Early closure groups synthesized opening findings by repaired primary resource. If a final report arrives before responder quiescence, its cause owns the resource and retains the independent opening evidence/detector links from the synthesized cause. Final narration does not hold outcome publication after the shared recovery proof and worker quiescence. Missing-report, returned-report and late-closure outcomes use the same independent repair validator; synthesized duplicates must not remove reflection eligibility. Overlapping model-authored claims remain subject to the ordinary ambiguous-ownership rejection.

Working program tools retain `program_revision=working-tree:<digest>` in program runs, menu options and recorded tool responses. The digest uses the same source/import-closure calculation as accepted program revisions, excluding Markdown and test-only files. The prefix explicitly distinguishes unpublished checkout code. `program_revisions` in plan/apply/mitigate responses binds each program to that executed revision; prepared plans keep their own revision through later edits. Outcome enrichment preserves working revisions rather than replacing them with accepted-source hashes. Treat these as separate revisions for trust; successful execution does not publish memory. The broker projects source-only repairs and carries working playbook/shared-library diffs into reflection for the usual memory check and independent validation.


## Shell code path

An explicit `code_path` object records the selected programming model and optional
seam overrides; absent means the default Go path. `name: shell` uses ordinary
versioned `.sdo/outcomes/<sha256(incident_id)>.json` outcome documents and the same
controller closure evidence. A fired-script finding carries its path and bounded
stdout/stderr evidence, plus accepted-commit/activation metadata. Empty playbook
coverage is intentional; shell learning has no Go compile/replay or program schema.

Accepted scripts live under `.sdo/diagnostics/detectors/{health,incidents}/<id>/`;
notes and scripts live under `.sdo/playbooks/<id>/`. Ownership remains judge health,
responder incident/playbooks, and controller outcomes. Check reflection paths and
accepted commits to identify learned files. Do not infer Go-program credit from
shell notes. Script timeouts/crashes are detector errors, never repaired faults.

With `agent.recording` off (the default) there is no recording: the outcome's repair actions hold only plan applications and
menu repairs, no `sdo-api-*` receipt exists, `unbound_write` items come only from those, and the closing turn carried no change
list (a `success` closure learns unless every known change, the agent's reported `agent_changes` included, is a plain restore). Below describes the recording on.

The agent's writes are derived by Go from the recording of its Kubernetes calls (`memory.AgentWrites`, the one reader;
settle detection, the closure guard, the outcome's repair records and reflection's change list all use it, never an
agent-written journal). Receipts have stable `sdo-api-<digest>` IDs and `kind=api-<verb>` (`api-create`,
`api-patch`, `api-put`, `api-delete`, `api-exec`, `api-attach`). A write is a paired, non-dry-run 2xx
POST/PUT/PATCH/DELETE on any resource or subresource (not the review creates that persist nothing), or an established
exec/attach session spanning to `session_end`; Details hold the changed field paths, or the redacted command and
"exit status and effect not observed". A write to an object the agent created in the incident, or to a Pod, ReplicaSet
or Job that stood in the open capture with no owner, has kind `api-helper-<verb>` and binds to no cause unless it is a
cause resource. Reads, failed and refused requests, port-forwards and interrupted watches are not receipts.
`manifest.json` `write_gaps` counts only lost write records (a lost start/end envelope of a write or session, a
recorder restart, a stale generation, a short event file); lost bodies, 300 KB lists and stopped watches are `dropped`
but not gaps. A gap is a write at `write_gap_at`: `AgentWrites` returns a receipt of kind `api-gap` there (it moves
settle, never reaches the outcome), so a gap can delay Recovered by one settle horizon and never advance it. A request
with a start and no end is pending while the recorder is live (an open exec keeps settle pending) and a gap at its
start once it is not. Plan settlement (`IncidentAPIRecoveryReceipts`) stays unknown on any write gap. Go drops a worker result's
`repair_actions` entries whose ID is not Go-issued (`sdo-api-*`, `sdo-program-*`); `sdo act` and its journal are gone, and
older runs' `sdo-act-*` receipts are historical. These receipts still need fresh
independent finding clearance through the unchanged verified-cause gate.
Opaque external commands continue to require recorded-action or RunScript
receipts. The script replay basis remains `observed-transition`.

LRN observation conformance adds `OutcomeRecord.undetected_causes` (field51), each with one resource,
original successful `repair_action_id`, open/fixed configuration digests and observation times. These
are controller-captured same-UID transitions on repaired resources that no opening finding/cause
named. They grant reflection an `observed_transition` learning basis for diagnosis, mitigation and
new detector coverage; they do not establish independent application recovery, root-cause truth or
program success credit. Authored corpus configuration must match both captured digests. Failure,
stale/unchanged state, identity replacement and missing captures confer no authority. Normal
finding-cleared causes retain their existing proof. Mixed `updated` results carry scoped `sdk_gaps`
for peers in the same outcome; a peer gap never excuses learnable work. No benchmark verdict is used.

No-fault setup and setup-proof reuse run `sdo-observation-check` in the controller Pod under its
installed identity. `observation-conformance.json` names each primitive, reference-only target,
passed status and safe failure stage. DatabaseUsers is the first supported conformance family.
Empty inventories and mismatched selectors fail `workload-discovery`; an empty observation list
passes only when the full nonempty application inventory has no matching database workload.

Conformance fills explicit `target.auth` from declared root env references or one unambiguous
literal bootstrap username/password pair in a ConfigMap mounted by that container. It uses
executor-private ConfigMap reads and returns references only. It never reads Secret objects,
evaluates scripts or changes the typed action's nil-auth semantics. The report makes the actual
source references visible so missing authentication cannot masquerade as a missing SDK feature.

Successful typed EnsureDatabaseUser actions record the measured opening catalog and direct
readback as a `DatabaseUsers` primitive with `phase=fixed` through the same protected recorder.
The action receipt retains reference-bearing inputs/status; a safe `recording_error` makes an
unavailable fixed capture visible. Fixed catalogs never replace the immutable opening catalog.

Shell pre-injection admission records `code_path: shell` and `shell_runner` in
`admission/stabilization-*.jsonl`. Its evidence binds the complete executable
Git inventory to the runner's accepted commit, activation time, fresh zero-exit
results and stable `healthy` signal. Fresh clear `shell.detectors` controller
observations and no incident work remain required, followed by the independent
benchmark traffic oracle. Shell has no Go prober/scenario-window requirement;
Go admission retains both. Missing, stale, errored or incomplete shell evidence
blocks injection, including a nonzero script before its second firing run.

Successful global closure (verified healthy) filters the controller's executable
cause-work list to causes a recorded successful repair touched. Causes with no
recorded repair keep their original resources as unassigned `question/no_recorded_repair`
items; no clearance, attribution or pre-incident capture is required for the rest. Failed-outcome projection keeps its existing handling.

`drift_reprompt` is retired: SDO no longer sends the agent an extra drift turn. Outcomes written before that change may carry it; read it as history.

A fresh live Match can select RunScript. `RepairActionReceipt.script_digest` names the exact executed script bytes. The Job retains exit code, duration and API receipts, while stdout and stderr are discarded. Recordings of older Jobs may contain raw output.

Accepted-source/config restoration may also recycle blocked dependent Pods once within the same rollout budget. These are ordinary irreversible `PlanApplication.object_effects` delete receipts bound to the old Pod UID; the aggregate repair receipt includes confirmed deleted Pods and is not reversible. A stale service consumer is recycled only after a selector-related backend is observed Ready. API deletion or terminating evidence is not proof of application recovery. Generated ConfigMaps come from the accepted commit's local Kustomize inputs; Secret generators are excluded before input loading and Secret manifests remain identity references.

Source inventory drift events with `source="missing from live inventory"` describe accepted declarations absent from an informer-ready live set, including generated ConfigMaps. They are restoration work, distinct from `absent from accepted source` removal candidates. Restoration clears the absence finding; Secret contents never enter the accepted inventory.

Admission repair plans may append `retry_admission` actions for affected ReplicaSets in the incident namespace. The executor records their live metadata write and preserves replicas/templates; this is an irreversible controller requeue, not admission or application recovery proof. A recovery failure does not compensate the completed webhook repair. Use the final independent verification and Pod/rollout evidence when measuring recovery after a webhook delete, fail-open or CA sync.

Program records: `ProgramRun.verdict` carries optional `cause_class` and `reach` (the
`ConfirmedRootCause` vocabulary). A plan `ActionReport.source_change_json` is a
`ProposeSourceChange` with its resolved value (`{ref, path, value, reason}`); nothing was written.
After a `success` outcome Go edits the object's source file and commits it as the responder in the
reflection checkout (`memory.CaptureSourceProposals`, one commit per proposal); a proposal
whose object has no single YAML source file is logged `source_proposal_not_captured` and left to
reflection. Out-of-reach stage attempts appear in `prior_stages` with result `out_of_reach` (`escalated` in older records).

`source_repair` (broker append after the acknowledgment; absent on older runs): `status` is `deployed`, `published` (accepted without a deployment), `held` (not accepted; `detail` says why) or `none`; `commit` is the accepted source commit; `uncaptured_paths` are uncommitted app files that were discarded. It never changes the classification: recovery was verified before the source was published.

Tool responses that run repository code (`diagnose`, `menu`, `plan`, `apply`, `mitigate`, `rollback`) carry `provenance` in the recorded response (and so in `scratch/sdo-reports` command files and the outcome's `program_tool_calls`): `commit` (the checkout `HEAD` the tool ran on; for the automatic stage, the accepted commit), `dirty` (the working tree differed from it), `snapshot` (a commit object holding the differing tree, including untracked files, never moved onto a ref) and `operator_build`. `memory check --json` reports the same `commit`, `dirty` and `operator_build` fields in `MemoryCheckReport`, and `memory test` prints a `checked <commit>` line. Tools that run no repository code (`detect`, `changes`, `timeline`, `map`, `status`) carry none.

`sdo changes` has a `running_commit` column: for an agent write (a recorded API write or an `sdo mitigate` application) the checkout `HEAD` at write time, suffixed `+dirty` when the working tree differed; for the automatic stage the accepted commit; empty for Kubernetes and other writers. The same `running_commit`/`running_dirty` fields ride on the recorded write's `RepairActionReceipt` and on `PlanApplication`, so outcomes keep them.

Historical plan actions that cannot be encoded appear as a typed `unencodable` action in closure, ledger and outcome receipts. It retains the action type, object identity when known, and a value-free error class. The placeholder grants no exact repair credit. Read independent health clearance from the closure as usual.
