# Worker authoring contract

## Decision and session envelope

The CLI decision file contains the unwrapped ReflectionResult below. The model's session answer contains incident_result=null and reflection=ReflectionResult. The worker task/result envelopes are transport-owned and are never authored by the model. The check_memory tool accepts the decision fields directly and writes the CLI file.

```json
{
 "type": "object",
 "properties": {
  "summary": {
   "type": "string"
  },
  "learning_decision": {
   "type": "string",
   "enum": [
    "updated",
    "no_change",
    "sdk_gap"
   ]
  },
  "no_change_reason": {
   "type": "string"
  },
  "proposed_artifact_ids": {
   "type": "array",
   "items": {
    "type": "string"
   }
  },
  "sdk_gaps": {
   "type": "array",
   "items": {
    "type": "object",
    "properties": {
     "fault_class": {
      "type": "string",
      "minLength": 1
     },
     "primitive": {
      "type": "string",
      "minLength": 1
     },
     "reason": {
      "type": "string",
      "minLength": 1
     },
     "scratch_script": {
      "type": "string",
      "minLength": 1
     },
     "resources": {
      "type": "array",
      "items": {
       "type": "object",
       "properties": {
        "api_version": {
         "type": "string"
        },
        "kind": {
         "type": "string"
        },
        "namespace": {
         "type": "string"
        },
        "name": {
         "type": "string"
        }
       },
       "required": [
        "api_version",
        "kind",
        "namespace",
        "name"
       ],
       "additionalProperties": false
      }
     }
    },
    "required": [
     "fault_class",
     "primitive",
     "reason",
     "scratch_script",
     "resources"
    ],
    "additionalProperties": false
   }
  },
  "decline_reason": {
   "type": "string",
   "enum": [
    "",
    "no_recorded_repair"
   ]
  }
 },
 "required": [
  "summary",
  "learning_decision",
  "no_change_reason",
  "proposed_artifact_ids",
  "sdk_gaps",
  "decline_reason"
 ],
 "additionalProperties": false
}
```

## Incident result ownership

Return only the agent-owned fields in the session output schema: `incident_id`, `status`, `confirmed_root_causes`, `applied_playbooks`, `repair_changes`, `verification_evidence`, `timing`, `drift_events`, `findings` (observations with where seen, explanations ruled out with how; required in every result, failed ones included; Go stores them in the outcome and shows them as unverified earlier attempts to a later incident with the same opening keys). Controller-owned fields, including drift counts, are derived independently. Contract validation feedback permits one correction in the same session; preserve completed repairs. Receipts and controller facts are never model-authored.

## Mitigation menu and responder continuity

The menu is a convenience over direct commands. It lists accepted Mitigators with their declared object and value parameters, plus registered raw actions as one-action plans. Execution uses the ordinary PlanExecutor under existing controller RBAC and always-on executor checks. The menu adds no selection ledger, quiescence, provenance, health-reader or credential-delta preconditions. Reports return what ran, per-action results, value provenance and any error to the same responder session, with up to five rounds per incident. Pick from the menu when an option fits; if it fails, read the report and pick another or fix it directly. Current unexplained objects have controller-checked removal options; typed failure reasons guide recovery. EnsureDatabaseUser accepts env or namespace-local ConfigMap key credential references, optionally narrowed to one literal assignment. Only the executor resolves values into private stdin; plans, receipts and recordings retain references. Direct Secret keys require a separate security review. Author Mitigators as self-contained repairs with declared parameters and specific failure context. Intermediate reports are not independent incident outcomes or program trust credit. prior_response_progress retains successful receipts and blockers from failed episodes of the same open problem. admission_blocked names the webhook/configuration that prevents rollout; applied writes remain.

## Controller verification and command reports

`sdo detect` runs the detectors on reads taken now; `sdo detect TEST` sends that user test's scheduled request now; `sdo detect` leads with the findings new since the handoff (active, not handed to the agent at dispatch, not in the alert set; drift shows field, writer and time). `sdo detect --wait SECONDS` waits up to SECONDS and returns early when the result of the agent's last known change is in, on a finding new since the handoff that no detect has shown, or on a change of the incident's state: an alert-set member clears or raises again, a user test joins the alert set, or the incident recovers. The last known change is read with the recording off: the responder field manager's managedFields times and the loop's plan applications after the incident opened; its result is in when each written workload's rollout is done (or a Pod it created crash loops or cannot pull) and each failing alert-set user test has a scheduled sample after that. Each change is reported once. Changing counts or text and failed reads never end it. When no detector runs (mode external without external_clues; the task's typed `detect_signal` is `DETECT_SIGNAL_NONE`), it returns at once saying no recovery signal will come, and no tool answer suggests `sdo detect` as a next command. For an alert-opened incident, the incident work is over when Recovered holds; done is that verdict on every alert of the incident, joined ones too, and a return before then is answered with SDO's facts and resumes the same session. When to return is the task's typed `responder_return`, rendered as one line of the first message: `RESPONDER_RETURN_GIVE_UP` when SDO decides recovery, `RESPONDER_RETURN_WHEN_FIXED` when no detector clears the incident's page or external alert. After verified closure, incident_verified adds an informational timestamp and message to every normal result; reads and reports continue. New mutations receive a typed incident_verified rejection receipt. While recovered: no, `sdo detect` names what Recovered waits on and since when (a write in flight, a pending rollout, an alert, the stability window left). A `kubectl port-forward` is a tunnel, not a write, and never holds Recovered; a new one is refused once recovered. An exec or attach session counts as a write while bytes flow on it: Recovered holds one stability window after its last bytes, so an idle shell does not hold it and a running command does. Under the recovered fence the session's input waits; it goes through if recovery is withdrawn. If an alert fires before SDO publishes, `sdo detect` shows recovered: no, commands say `recovery withdrawn` and name the alert (kubectl prints it as a warning), and writes are accepted again: retry.

Mutating commands always store complete per-action results, evidence, program runs, reports and receipts under $SDO_SESSION_SCRATCH/sdo-reports/<incident>/<sequence>-<command>.json. Their compact output states action and incident verdicts separately, compares controller cached finding sets by fingerprint and evidence (fixed/new/unchanged), and prints the file path and generated schema. A failed action line names the failure reason, exit code and first error line.

```json
{
  "actions": "array of {command,summary,program_runs,report,option_reports}: complete independent option outputs/receipts; overlapping writes refused",
  "findings": "array of {summary,status,detector_id,fingerprint,primary_resource,evidence}: current findings with full evidence",
  "fixed": "array of Finding (findings[] shape): absent since the before snapshot",
  "new": "array of Finding (findings[] shape): new fingerprint or changed evidence; possible regression",
  "option_reports": "array of {status,rounds,attempt_id}: typed per-option execution reports in selection order",
  "unchanged": "array of Finding (findings[] shape): same fingerprint and evidence"
}
```

<!-- replay:on -->
## Supported open phase selections

- When captured, filename: open@detect.json; provenance open_at: detect.
- When captured, filename: open@pre-apply.json; provenance open_at: pre-apply.
- When alerts joined the open incident or a new finding first appeared in it, filename: open@join-<n>.json; provenance open_at: join-<n>. It is the state a later fault first shows in. It can follow SDO's or the agent's writes: join-<n>-context.json says whether a known write preceded it, and a Diagnose matching there may be matching state a write made.
- Fixed capture: fixed.json; selected open recordings: open@<phase>-recordings.json.
Select only files actually supplied by the controller. Supported phase values do not promise capture availability. Captures store each object once, in objects; capture_fields serves the typed sections.
<!-- /replay:on -->

## Tool reply budget

A reflection tool reply over 8192 bytes is saved whole to a file; the reply names its size and path with a short partial head. Search or extract from that file; the head is not the whole result.

## authoring_reference

Read shipped authoring references: a section index, or one section by heading or declaration.

The full topic text is saved once to the file named in the reply; search
that file instead of re-reading the reference. The sdk topic starts with
the SDK card: exact signatures grouped by fault, one line each.

<!-- replay:on -->
## create_corpus

Create a positive replay fixture from recorded session observations or optional captures.

Pass observations to use the snapshot and primitive replies already in
the responder session; include accepted_json for source-reading plans.
Missing controller captures do not block this mode. Without observations,
copy the selected available capture and peer context. repair_receipt_ids
names the outcome's hand repairs these programs encode; their exact
RepairReceipt entries replace unrelated receipt links in either mode.
Replay snapshots and verdicts are informational.
<!-- /replay:on -->

<!-- replay:on -->
## evidence_inventory

List capture digests, counts and a few resource names, bound to the accepted outcome.

Recorded method counts cover the whole file. Use recordings_index to locate
primitive calls without reading result payloads. Full immutable evidence
remains available through capture_fields and to
independent validation. Read relevant fields rather than entire captures.
<!-- /replay:on -->

<!-- replay:on -->
## capture_fields

Read captured resource fields or primitive recordings on demand.

Fields are dotted paths; list indices are numeric (spec.containers.0.image).
Null collections are empty. Sections of a capture that stores each object
once, in objects, are rebuilt from those objects. Results are paginated; the shared reply cap
saves large complete pages to a session file. Extract relevant fields
from that file. Missing fields are null, never evidence that a primitive succeeded.
<!-- /replay:on -->

<!-- replay:on -->
## recordings_index

Index primitive calls by original position, phase, method, bound object and error.

Filters search the entire recording. next_offset marks incomplete pages;
a truncated page does not establish that a primitive was unrecorded.
Empty recorded phases mean open. phase_index locates the call within that
phase's capture_fields page. Error excerpts report omitted characters.
open_phase selects the protected recording file, including its fixed observations.
Result payloads remain available through capture_fields.
<!-- /replay:on -->

