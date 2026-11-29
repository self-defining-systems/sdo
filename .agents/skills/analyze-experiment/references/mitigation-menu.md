# Mitigation menu receipts

The menu is a convenience over direct commands. Operator config `response.menu` (default on; host env
`SDO_RESPONSE_MENU`) decides it, and the controller passes it to workers as `SDO_RESPONDER_MENU=1`; `0` leaves it off. `menu` lists accepted Mitigators
with declared object/value parameters and registered raw actions as one-action plans.
`mitigate NAME [--bind NAME=VALUE ...] [--rounds N]` and multi-fix calls use the ordinary PlanExecutor,
existing controller RBAC and always-on executor checks. There are no menu-specific
selection-ledger, fencing, quiescence, provenance, health-reader or credential-delta gates.

For an incident with no findings to rank playbooks by (`mode: external`), the menu response also carries
`playbooks[]` (`id`, `description`, `diagnose`, `mitigate`): every playbook of the response, sorted by ID, each with
its README's own description, unranked; the CLI prints it whole. With `response.playbooks: none` the response's
registry holds no learned playbook, so neither options nor the listing name one. The agent's incident checkout then
has an isolated history: its one commit (not the accepted base) holds no learned playbook, library, corpus case,
outcome document or learned detector, and learned detectors' findings never appear in the agent's tool answers.
A `git log` the agent ran in the checkout shows one commit; that is expected, not a broker fault. In `mode: external`, `sdo verify`
re-runs the Diagnose of each playbook the agent applied and returns those `program_runs`. Program options bind only to
the evidence the agent's view shows: with `response.findings: hidden` no option is bound from a finding or from
incident-open coverage, so options carry empty bindings unless the agent names them.

## Multiple options and pending rollouts

Several independent fixes can be applied in one call, separated by `--`:
`sdo mitigate A --bind ... -- B --bind ...`. The CLI sends `targets` (name, raw
`--bind` parameters, finding fingerprints); Go resolves each to a catalog selection
(`program-<digest of program ID and bindings>` for playbooks, the action name for
built-ins) and builds the `MitigationSelectionSet`. The controller prepares all
options before writes. Same-object write sets are refused together with typed
`write_set_conflict` naming both options and the object; no option is half-applied
because of a detected conflict. A selection set writes within the current response loop.
Each option still uses ordinary ownership, identity and conditional-write checks.

Responses retain `option_reports` in selection order, a combined `report`, and
per-option `report.execution` rows. Option reports identify `option_id` and
`application_id`; action receipts retain their existing typed effect states.
A selection set's two program applications are two attribution records and one
round, not two incidents. Execution failures after successful preflight remain
per-option outcomes; independent applied fixes are left for the responder to assess.

Menu mitigation and ordinary plan apply observe rollout once and return
`rollout_pending` plus application identity while it settles. Read-only tools
continue serving. `pending_write_conflict` refuses later mutations touching a
reserved object, while disjoint targets remain available. Reservations survive
controller restart as observation state, without restoring write/rollback authority.
Fresh tool observations release settled reservations and update in-process reports;
pending is never independent repair or incident closure evidence.

## Reports and incident evidence

A typed report identifies the incident/session, request/attempt and each round/action.
Read what ran, each action's result, value provenance and the error together.
`APPLIED` means an effect landed; `NOT_APPLIED` and `UNKNOWN` never prove recovery.
Ordinary executor compensation is reported separately. No raw pre-image or credential
value is required to interpret these facts.

Reports return into the same responder session. A failed option may be followed by
another option or direct repair. Up to five response loops share the incident allowance across
options and ordinary plan batches; smaller configured limits remain effective. A loop is one
act→verify cycle: every write before the next `verify` (or the controller's check after a
turn) shares one loop, and a call that fails before writing spends none. Runs before LOOP1 counted every
mitigate call as a loop, including planning failures.
Session identity, reports, repair receipts and counters use the existing tool-state snapshot. Immutable plan/application repair receipts persist at completion, before continuation feedback exists.
Session/checkpoint messages remain presentation state, not mutation authority. There is no
menu ledger, report outbox or automatic replay; historical ledger fields are retired on this path.
Fully applied options that fail verification remain applied. Each execution identifies its
application and states whether changes remain, with the error and compensation status.
The existing explicit rollback command works for in-process menu applications; rollback
preimages are never persisted or restored. Only partial write failures auto-compensate.
A report query reflects a later explicit rollback; already returned response snapshots stay stable.

Menu action receipts enter `IncidentResult.repair_actions` with action identity,
resources, timing, details and success; a rolled-back menu action has `success: false` and
`failure_reason: rolled_back` (older records: no reason; read the [receipt rule](outcome-records.md)).
Menu reports are not legacy PlanApplication
proof and add no positive program trust credit. Intermediate rounds are not independent
incidents. Terminal menu success alone is not controller health verification, broker
ACK or a strict benchmark receipt.

## Mitigation health scope

`apply` and `mitigate` return after their writes and touched-resource rollout checks, then take one health observation; they never poll global health while unrelated faults remain. The built-in verifier retains the original target finding fingerprints independently of the written objects. Explicit repair scope (`--finding FINGERPRINT` on plan/mitigate) is validated before writes; otherwise authored finding/playbook links and coverage supply targets. Unidentified scope requires the whole single sample to clear. Unavailable health observations fail closed.

Live responses include `mitigation_health` (written resources, original target fingerprints, current health findings, targeted findings and both health verdicts) and `targeted_healthy`. A cleared program diagnosis also gates the menu's targeted success. `STATUS_SUCCESS`, plan `verification_passed` and `targeted_healthy` describe the completed mitigation, and may coexist with `healthy: false` and named peer findings. Round `independently_healthy` retains the whole-health observation. Truncated tool records retain `targeted_healthy`; scope/findings may be omitted by the existing record size cap. None of these facts independently proves incident closure, broker ACK or a benchmark receipt. Read `sdo verify`/controller closure evidence for global recovery.

## Scripted production check

The hermetic production test goes through real `RunWithOptions`, `LoopFactory`,
KubernetesJobDispatcher, Python CLI and the native broker with a synthetic Kubernetes
API. It selects a failing option, consumes its typed report, selects a successful
alternate in the same session, then requires independently derived success, broker ACK
and the benchmark adapter's strict receipt. This proves interface wiring, not live
cluster behavior or admission policy.

A missing required repair receipt field previously rejected the enriched dispatch
result; retry then lost process-local evidence and closed as `cleared_without_action`.
Read classification and ACK separately. The menu now supplies required receipt details,
and a focused incident-contract test guards that failure before the end-to-end check.

`--bind NAME=VALUE` on `diagnose` and `mitigate` is typed by Go against the playbook's declared parameters; a wrong or missing role is an error that names what the playbook takes (never an Unknown verdict). Without `--bind`, `mitigate NAME` uses the single recorded coverage or finding-derived binding; several candidates are an error listing each as a command. A binding failure consumes no mitigation batch. A fix that applied, whose diagnosis no longer matches while independent verification still waits, reports reason `applied_awaiting_recovery` (the verdict is unchanged).

The reviewed mixed10 source policy includes the deployed chart identity `opentelemetry-demo` mapped exactly to `astronomy-shop`, alongside `astronomy_shop`. A scope refusal with adopted memory can be an application-identity mismatch rather than missing corpus evidence: compare the incident's `application` and `namespace` with the committed policy map. The control namespace is not an application repair scope. Accepted-source contents and metadata UID checks still govern each action.


## Unexplained object removal and failed receipts

`remove-unexplained` menu options bind the exact finding, resource UID and resourceVersion. Go rechecks current accepted-source absence, onboarding acknowledgement, SDO ownership and control namespace at execution; the controller performs the conditional delete through a dedicated non-workload user `sdo-unexplained-removal:<control-namespace>`. Generic menu/program transports retain their original identity and reject control-namespace object/API/exec access. No removal ServiceAccount/token exists; co-located installations keep added removal authority disabled. Worker permissions are unchanged. Shared cluster authorization is excluded using the complete live binding graph (including foreign RoleBindings); built-in/bootstrap/system roles and aggregation exports are protected. Findings carry `metadata.removal_blocker=shared_ownership`; the object is never offered for removal. Remaining source-absent objects are drift information: `drift[]` and the outcome's `source_check_notes` record them, and they never hold or fail verification. Menu `unexplained_removal_blockers` (always the controller's unexplained-object assessment; with `response.findings: hidden` the agent's copy drops both the removal options and the blockers) lists each omitted current finding with its fingerprint, resource and typed reason (`shared_ownership`, `missing_object_identity`, `protected_object`, `source_declared`, `object_unavailable`, `inventory_unavailable`, or `removal_unavailable`). Both namespaced and relevant cluster inventory objects use the same path. Reports retain exact object identities and ordinary tool/application audit evidence.

`RepairActionReceipt.failure_reason` and `ActionReport.failure_reason` distinguish `authorization_denied`, `execution_failed`, `delete_not_confirmed`, `outcome_unknown` and `refused_by_sdo_not_run`. The last one is a RunScript SDO refused before its first command (`script_result_json.refused` names why): nothing ran and it costs the playbook no trust. Builds before it report such a refusal as `outcome_unknown`; the Job log `script runner identity conflict` tells them apart. A command exit zero alone does not prove every declared deletion: CLI readback and independent Go ingestion check absence. Unconfirmed effects earn no success receipt. Continuation `already_done[].receipt.failure_reason` retains failures across restart. When every remaining resource has a typed authorization denial, the result is `error=authorization_denied_no_progress`; it does not claim loop-budget exhaustion or recovery. Health windows and pending rollouts retain independent controller verification grace. Failed-decision timestamps remain distinct from verified recovery.

`IncidentResult.unresolved_findings` records Go's terminal verification and is omitted from worker model output. Named raw DELETE paths resolve to their typed target; conflicting references are rejected and unconfirmed absence reports `delete_not_confirmed`, including receipts with zero executed targets. Inventory fingerprints include observed incarnation/configuration values; status/resourceVersion-only churn is excluded. Tool output distinguishes `mitigation_rounds_used/allowed` from `response_loops_used/allowed`; legacy `loops_used/allowed` describe write batches. Final `response_loops_used` counts provider executions. A missing API transport is refused before dispatch and never claims `changes_remain`.

## RunScript evidence

`Action.run_script` carries inline bash, Env Values, timeout and reason. Scripts
are first-class learnable mitigations; typed actions remain optional upgrades.
`ActionReport.script_result_json` retains the application ID, Job name/UID, script
digest, input provenance, API receipt metadata, selected repair scope and touched
object references. Scope identifies the selected repair and is not proof that an
object was written. Script output is discarded. The stage reports the exit status,
duration and object references from Kubernetes API receipts. First-write preimages,
settled postimages and per-request receipts live in private ConfigMaps owned by the
nonretrying Job. The Job and its ConfigMaps expire 24 hours after finishing.

On cancellation or controller restart, the controller rejoins the original Job
reservation and reads the final result and separate API receipts. The script
deadline plus a fixed shutdown margin bounds that wait. If the Job still has
live pods, the controller requests foreground deletion and reports unknown
effects alongside any observed writes. Script image prewarm runs independently
of controller readiness. Root-squashed storage must grant the trusted runner
access to the private incident gate directory and its lock through the storage
UID mapping and permissions. The runner does not change ownership of that directory.

Offline replay does not execute scripts. Live repair credit requires a fresh
NoMatch diagnosis and clearance of the target findings. Whole-app closure still
requires global health. Script preimages do not authorize automatic undo.

At final settlement, `PlanApplication.final_verification_basis` is
`observed-transition` only after a fresh bound Diagnose NoMatch and scoped health
clearance of the recorded target fingerprints. `final_equivalence_verified` stays
unset for opaque scripts. The controller normalizes actual script menu invocation
metadata into the existing bound plan/application evidence; this is provenance of
the executed invocation, never simulated shell effects.
