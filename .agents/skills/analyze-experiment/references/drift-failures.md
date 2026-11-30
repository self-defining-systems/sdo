# Drift and toy failure patterns

## Latent drift classification

**Signature:** a `latent` finding or an outcome `drift_events` entry names a matching program while health detectors remain clear, or a changed object is recorded as `unexplained` without an incident.

Join the event's ref, source revision, fields and responder evidence to the current incident. Declared spec drift still requires admitted owned fields and a successful source comparison. The source inventory additionally compares top-level non-secret informer objects against accepted deployment manifests, including initial listings: source-absent application objects, namespace-bound RBAC and deletion-pending declared objects become ordinary latent findings even with every health detector clear. Accepted PodSpec references (volumes/projected, environment refs, ServiceAccounts and image-pull names) and accepted RBAC subjects/roleRefs declare dependency identities; `referenced_dependency_content` gaps preserve unknown contents. References injected only into live objects grant no authority. Generated descendants of source objects, SDO-owned runtime objects, endpoint/event churn and status-only updates remain quiet. Source failure is never absence; the rolling detector-clear baseline never authorizes source-absent objects.

Unexplained inventory drift attaches to the open incident or batches for its own responder. An incident with only drift findings never early-closes while its responder runs (a close at about 15 s after dispatch with no repair action is a bug); it closes on health after the agent returns. Closure and self-check follow health alone: remaining drift is shown to the responder (`drift[]`) and recorded in `source_check_notes`, and a checked benign assessment with a nonempty reason and valid evidence is recorded without deciding closure. Closures before 2026-10-27 required removal, restoration or such an assessment. The existing outcome `drift_events` retain the explicit acceptance; it is not independently verified repair or learning evidence. `ControllerState.accepted_source_drift` retains checked assessments and `accepted_source_drift_revision` binds their application-source content identity. Memory-only commits preserve that identity; changed source, object incarnation, configuration or deletion metadata invalidates acceptance. Unknown and source errors stay unresolved. Historical releases skipped source-absent drift at closure; do not interpret those closures as full latent-fault repairs.

Adoption compiles memory without health authority. Matching broker `health_judge/initial/passed` inputs/objective suppress refresh; legacy prose or changed inputs require a judge and validation Job. Report setup cost separately. Refresh never consumes onboarding's attempt. A successful refresh may advance accepted health memory before the controller starts: onboarding retains its original install commit, identities and time only across a continuous single-parent chain of validated judge commits only, preserving source and objective. Source/objective changes, merges and unrelated publications reject that exception. Compare final and pending snapshots; inspect accepted lineage without rewriting evidence.

Controller iteration logs identify `evaluated_detectors`. Each `findings` list contains only the selected detectors' fresh samples. An empty list on a resource-only iteration does not clear an omitted traffic detector; inspect its actual evaluation history and firing timeline before diagnosing a flap. The generated controller's read-only `--evaluate-once --namespace NS --app-root REPO --source-drift-report /absolute/full.json` (the deployment source comes from `REPO`'s `.sdo/deployment/plan.yaml`) prints a compact count and saves the complete inventory findings without starting probers, adopting fields, dispatching workers or writing to Kubernetes.

Reset must cancel and await all Jobs before cleaning capture sessions or checkouts. Fail-soft reset retains accepted outcomes and clears saved controller Pod identity; seed rollback drops benign labels with those outcomes. Compare drift clearance with timely attributed repair receipts before granting mitigation credit. A benign no-op closes as `cleared_without_action` without learning credit. New run metadata marks `responder-drift/v2` accounting: merged reasoning is charged once to responder tokens, and legacy `drift_tokens` is zero. Keep historical recorded costs intact.

## Toy real-cluster tier

Toy runs use `fastloop up --app toy`, the real production controller/broker, and
scripted registrations without the external SREGym checkout. The application and
fault/oracle definitions live in `apps/toy/`. Its `health-check` oracle kind also
checks repaired spec fields, not just pod readiness. The setup timing file
`toy_timings.json` separates cluster creation, image loading, CNI setup,
application deployment and controller readiness.

Require an actual `reflection_commit` in the native ledger before claiming that
a supplied invariant was accepted. A row can have `oracle.success=true` and
`error=null` while `reflection_decision.learning_decision=failed`; kindnet lets
the broker's default-deny isolation canary reach the API, so it refuses program
acceptance. The toy tier therefore uses Calico. For reuse, inspect the later
outcome's `drift.<program>` finding and the program run's `binding_source=hint`.
`--no-checkpoints` skips optional replay export, while preserving real outcomes,
strict receipts, corpus validation and broker decisions.

Routing capture now records actual `ProbeTCP` results for finding Services, then
Services the snapshot shows as suspect (selector with no ready Pod, or an integer
targetPort no selected Pod declares) even when no finding names them, then up
to two ready peer Services, including direct selected-Pod probes at numeric target
and declared candidate ports. Calls use captured Pod IPs in the existing isolated
prober; no credentials or cluster mutation are added. Automatic capture is capped
at 24 probes per phase, two Pods per Service, four backend ports per Pod, 200 ms
per probe and two seconds total. Open recordings live in the existing protected
`open@<phase>-recordings.json`; fixed observations carry `phase: fixed`. Per-phase
`*-routing.done` files prevent resampling an immutable capture. Missing, capped,
or failed reads remain Unknown, not a refused connection.

Absence: a captured snapshot carries `complete_kinds`, the kinds its capture listed completely for the application namespace (a kind whose objects the budget trim dropped is removed). Only for those kinds is a missing object absent (`Diff{LiveAbsent}`, `sdk.ErrObjectAbsent`); a legacy capture without the field asserts absence for no kind, so a missing object stays unavailable. The memory host answers the same way: the controller ships `complete_kinds` in the `MemoryObservation`, freezes the source diff of every declared-but-missing object (at most 256; over that nothing is frozen and the host answers unavailable) and one `AcceptedRefs` receipt holding the accepted inventory, and the host answers an object that is absent from a complete list and not in that inventory as `{SourceAbsent, LiveAbsent}`. An `unrecorded DiffAgainstSource` error in a host-path Diagnose therefore means the object was neither in the snapshot, nor bound, nor declared-and-missing (or its kind was not complete). `AcceptedRefs` is a host input and appears in recordings as a call no program made.

Source comparisons: from REPLAY1 the controller records `DiffAgainstSource` for
every non-derived namespace object and every accepted-source object at detect and
pre-apply (into the phase recordings) and in the healthy baseline's `readings`,
plus `AdmissionWebhooksFor` on the app Namespace,
capped at 20 s per boundary. Fixed observations repeat every open read on the
live repaired snapshot. Older captures recomputed fixed comparisons from the
redacted `fixed.json`, so a ConfigMap reads `changed: true` there even after a
correct repair; prefer the `readings` inside `fixed.json`, which come from the
live snapshot. Replay answers repeated state reads from the first recorded reply
and reports `unrecorded <Method> call with arguments ...` for a read no phase holds.

The accepted memory host owns routing primitives even without traffic workloads.
There is no separate prober binary, pod or URL. The controller routes reads and
bounded responder verification through the active host RPC; a missing host is
unavailable evidence, never proof of a refused application connection.

A routing Match needs a successful candidate-port TCP result and refused faulty
numeric target on selected ready Pods; declarations alone prove no listener.
Healthy-peer replay also needs recorded evidence. Service-targetPort-only
SetField replay retains original direct-Pod TCP observations only when the full
captured Pod object is unchanged. It never reuses Service probes or fixed answers
to prove an effect. The installed routing example exercises this stricter
predicate and informational repair-to-NoMatch replay through the shared compiler; a replay mismatch never blocks saving.

## Accepted source rendering

No rendered lock exists. `AcceptedManifest(s)`, adoption, drift and closure render accepted source
directly, like `kubectl diff` and `kubectl apply`, with the accepted deployment's image pins applied:
the controller reads them from the broker evidence ledger (`Broker.AcceptedImagePins`, keyed by the
effective tree), so a BuildKit or prebuilt deploy's digest is desired state, not drift. Without pins
(no deployment evidence, or the container's build inputs or declared image changed since the
deployed tree) the image string is the source's (tag or digest). A later accepted tree with no
deployment of its own (responder patch, values edit) keeps each pin whose image inputs are unchanged.
A `drift.unexplained` on an image right after install means the pins did not apply (ledger record
without inputs or base tree, or none); after an accepted patch it means that image's inputs changed
and a deployment must record new pins. A restart before the accepted-source
inventory loads makes a verified closure wait (bounded), never retire.
Publication errors retain the last accepted revision or explicitly recover the
broker's advanced HEAD; an empty publication result must never clear it.

Missing lock/indexed YAML, hash mismatch and per-object `error` mean evidence
gap, never absence or health. Inspect successful objects and retryable adoption
coverage separately: a consul image gap must not suppress reservation Service
drift. Lock publication uses an attributed `SDO-Actor: controller`,
`SDO-Phase: rendered` broker commit; a crash before it leaves a gap and retries
rollout observation, while a crash after it carries the accepted lock forward.
No phase-2 diff, quarantine or revalidation behavior is implied.


## Qualified scoped drift

State changes may carry `api_version` and `namespace`; qualify those together with kind/name before joining evidence. An empty namespace on admission webhooks is cluster scope, never the application namespace. Older app-local captures may omit both fields. Do not collapse same-name foreign Deployments from different namespaces.

Named Mutating/ValidatingWebhookConfiguration changes can enter unexplained drift after a successful accepted-source lookup, including proven source-absent creates/deletes. An unavailable source is not proven absence. Qualified read-only lookup still proves application-lock selection/freshness and supplies no foreign image/apply authority. Pending comparisons survive observation gaps; revoked targets are dropped from observation, while scope additions establish initial baselines without synthetic changes. Initial observations are suppressed. Foreign Endpoints turnover supplies qualified baseline evidence and detector wakeups without automatically opening a configuration drift incident. Per-target unobserved-kind strings qualify API version/kind/namespace/name. Failed reads retain the prior comparison baseline and do not manufacture removals.

## Source inventory with rendered evidence gaps

Object presence and generated-owner ancestry use accepted source identities after
validating the lock's selection and application-source freshness. Missing image
receipts or per-object rendered bytes do not remove declared identities or block
this inventory check. The read-only report includes `evidence_gaps` entries with
`kind: rendered_object`, the object `ref`, and a `reason`; its compact summary
counts them separately from unexplained objects. The live controller logs these
typed gaps when loading its cached inventory. Zero inventory findings with gaps
proves only the presence/ownership check, never image equality or global health.
Drift compares rendered accepted source directly; no lock or image evidence is needed.


## Verified onboarding acknowledgement

`namespace_onboarding` retains namespace, frozen install commit/time and acknowledged identities in controller/incident/reflection state. Native install stages immutable `sdo-namespace-onboarding-pending` without host probes. Rendering precedes inventory. Missing prerequisites never claim; one ready confirmed full sweep creates `sdo-namespace-onboarding-attempt`, and only clear/error-free evidence outside incidents publishes immutable `sdo-namespace-onboarding`. Sampling/rejection markers prevent interrupted processes from acquiring later authority. Supported reset retires five onboarding records, controller checkpoint and owned maintenance; absent maintenance defaults ACTIVE. Logs report `install_to_record`; final `onboarding.json` is ProtoJSON. Acknowledgement never expands or grants content, repair or learning authority. Unknown objects/RBAC and source-declared changes still block closure.

A fresh-lane row waits for the completed record only while onboarding can still finish. `admission/onboarding.json` records `rejected_reason` (the durable `sdo-namespace-onboarding-rejected` marker: the one evaluation was spent because an incident was open or a detector was not clear at install, so the row fails at once with the controller's reason and the app was unhealthy at bring-up) and `controller_failed` (the controller Job hit its backoff limit). `admission/onboarding-controller.log` keeps every controller pod's log from the failed wait.

ACTIVE→ACTIVE generation changes preserve samples. A genuine pause/resume restarts sampling/deadline while retaining frozen identities, prior configuration/serving evidence and invalidations. Completion requires post-resume samples. Distinguish an operational hook resetting observations from scheduler failure; never extend an old sample window or manufacture a final record.

For a read-only replay, export the installer's `onboarding.json` and pass `--source-drift-acknowledgement /absolute/ack.json` alongside the existing evaluator flags. Its report includes the `namespace_onboarding` object and typed dependency/render gaps. Missing acknowledgement grants no exception: never manufacture it from incident-time inventory or a rolling healthy baseline. A zero finding count remains inventory evidence only, not global health proof.


Probe windows still collecting confirmation samples appear as detector status `pending`, never `clear`, and do not consume the one onboarding attempt. The final immutable ConfigMap also contains `reachability-reference.json`, published atomically with `onboarding.json`. It records configuration-bound failed TCP samples for ports refused throughout an independently goal-healthy install window. These are typed `declared-but-never-served` observations in controller logs, not findings or verified repairs. A prior successful dial prevents capture; a later successful dial or target configuration change invalidates an exclusion. On a partial event-driven schedule, confirmation triggers one full detector sweep on the same snapshot; an omitted detector is never assumed clear. Ordinary detector deadlines and the confirmation budget are preserved. Late confirmation and observed install-window commit or inventory contradictions grant no authority. Three default probe rounds add 20 seconds of sample collection to install-to-record, plus probe/scheduling time, without extending the normal three-failure incident path. Reference data is restored from the finalized ConfigMap; pending identities and incident-time state cannot manufacture it.

**Clue lifetime:** an active `drift.unexplained` finding in `finding_states` clears (its `clears` count rises) once its drifted fields match accepted source again, however it was raised and with or without an incident: inventory clues on the next inventory pass, event clues when their object's configuration changes or within the one-minute recheck. Controllers before this rule (e712e0ef and earlier) cleared only inventory clues outside closure, so an event clue such as a scale-and-restore stayed active with `activations: 1, clears: 0`; that is the old bug, not live drift.
