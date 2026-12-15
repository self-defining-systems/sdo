"""Per-fault timing for SDOBench runs, from the evidence a run collected, without a cluster.

A run's record lists every member fault with its arrival, the Kubernetes objects it touched and whether it was
repaired at the end, but not when. A repaired member's repair time is the first operator write to one of its objects
at or after its arrival: a plain agent session's tool call, the SDO responder's tool call or change record, a
playbook plan the responder ran (`sdo mitigate`), an SDO automatic-stage plan, or a broker-deployed source repair.
Each write is timed when it was written (a plan's at its own write, never at the end of the waits that follow; see
row_metrics.plan_writes). A run with one injected fault takes the first write of any target when none names the
fault's objects.

When no operator write names the member, two arm-independent observations come next, both observed and never
imputed: the grader's own watch of the namespace (`lifecycle.observed.mutations`: an object of the member changed or
deleted after it arrived, outside the harness's churn and injects), then a tool call that wrote to the member's
objects but failed or reported no effect (a script can write before a later command fails). Otherwise the member
keeps no write time and says why. Times are seconds after the inject.

Every member also carries the grader's own state observation when the record has one (`repaired_at`: the first Active
sample of the final inactive stretch; sdobench samples each fault in the window), and its arrival with the source of
the arrival: the grader's `injected_at` is stamped when the inject returned, which can follow its effect (an inject
that waits for a rollout), so an object change the grader watched in that interval, or the record's own
`inject_started_at`, is the effect's time.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
from dataclasses import asdict, dataclass, replace
from datetime import timedelta
from pathlib import Path
from typing import TYPE_CHECKING

from benchmarks.sdobench.row_metrics import (
    Write,
    _applied_plan,
    _incident_writes,
    _number,
    _object,
    _objects,
    _read,
    _seconds,
    _target,
    _time,
    _transcript,
    inject_at,
    measure,
    plan_writes,
)

if TYPE_CHECKING:
    from collections.abc import Iterator
    from datetime import datetime

    from benchmarks.sdobench.row_metrics import Document


@dataclass(frozen=True)
class Evidence:
    write: Write
    #: Who wrote: plain_session (or <arm>_session); sdo_automatic_stage (a plan of the controller's deterministic
    #: stage), sdo_agent_playbook (a playbook plan the responder ran with `sdo mitigate`/`sdo apply`), sdo_responder
    #: (any other responder write) or sdo_source_repair; k8s_observer (the grader saw the object change; not
    #: attributable to one writer, never a harness churn or inject).
    actor: str


@dataclass(frozen=True)
class MemberRepair:
    run: str
    arm: str
    member: str
    fault: str | None
    objects: list[str]
    arrived_s: float | None
    #: The grader's end-of-run verdict; None when the record does not say.
    repaired: bool | None
    repaired_s: float | None
    repair_source: str | None
    #: The write evidence the time comes from (row_metrics' write source, e.g. claude_tool_start).
    evidence: str | None
    #: object_write (a write named one of the member's objects), object_write_during_inject (one before the recorded
    #: arrival, after the inject began), sole_fault (the run's only fault, any write), observed_object_change (the
    #: grader's watch saw a member object change), errored_write (a failed call that named the member) or none.
    confidence: str
    reason: str | None
    #: Where arrived_s comes from: grader_injected_at (when the inject returned) or grader_inject_started_at.
    arrival_source: str | None = None
    #: The effect's time when it is earlier than arrived_s: k8s_observer (the grader watched a member object change
    #: during the inject) or grader_inject_started_at (the record says when the inject began).
    effect_s: float | None = None
    effect_source: str | None = None
    #: The grader's own observation that the fault stopped being in effect (seconds after the inject).
    state_repaired_s: float | None = None
    state_first_inactive_s: float | None = None
    #: grader_active_sample when the record carries them; why not otherwise (active_sample_skipped: the reason).
    state_source: str | None = None


#: A Pod name of each workload kind: Deployment (ReplicaSet hash and Pod suffix), StatefulSet (ordinal), DaemonSet.
_POD_NAME = {
    "deployment": r"-[a-z0-9]{6,10}-[a-z0-9]{5}",
    "replicaset": r"-[a-z0-9]{5}",
    "statefulset": r"-\d+",
    "daemonset": r"-[a-z0-9]{5}",
}
_LABEL = re.compile(r"[a-z0-9](?:[-a-z0-9]*[a-z0-9])?")


def _covers(obj: str, target: str) -> bool:
    """Whether a write target is the member object, or a Pod of that workload (the container a client wrote through).

    A target of unknown kind (`*/name`: a store a client reached, an object a change record names) covers only a
    workload of that name, so a Service or ConfigMap of the same name is never repaired through its workload's data.
    """
    kind, _, name = obj.partition("/")
    target_kind, _, target_name = target.partition("/")
    if not name or not target_name:
        return False
    if target_name == name:
        return target_kind == kind or (target_kind == "*" and kind in _POD_NAME)
    pod = _POD_NAME.get(kind)
    return (
        target_kind in {"pod", "*"} and pod is not None and re.fullmatch(re.escape(name) + pod, target_name) is not None
    )


def _change_targets(text: object) -> tuple[str, ...]:
    """Objects a responder change record names: every `Kind/namespace/name` or `Kind/name` token, and a bare object
    name as the record's first word (the rest is prose)."""
    targets = []
    for index, token in enumerate(str(text or "").split()):
        parts = [part for part in token.strip("()[]'\"`,;:").split("/") if part]
        if len(parts) == 3 or (len(parts) == 2 and parts[0][:1].isupper()):
            targets.append(_target(parts[0], parts[-1]))
        elif len(parts) == 2 and _LABEL.fullmatch(parts[1]):
            targets.append(f"*/{parts[1]}")  # namespace/name
        elif index == 0 and len(parts) == 1 and _LABEL.fullmatch(parts[0]):
            targets.append(f"*/{parts[0]}")
        elif len(parts) == 1 and re.fullmatch(r"[a-z0-9][-a-z0-9]*" + _POD_NAME["deployment"], parts[0]):
            targets.append(f"pod/{parts[0]}")  # a Pod named anywhere in the record
    return tuple(targets)


def _plan_evidence(doc: Document) -> Iterator[Evidence]:
    """Each applied plan's writes, by who ran it. The controller reports the automatic stage's plans under its
    `deterministic` stage and the plans the responder ran itself (`sdo mitigate`, `sdo apply`) under its `agent` stage
    and in `plan_applications`; an application is labelled by the stage that holds it, never by being in a stage."""
    stages: dict[object, str] = {}
    plans: list[Document] = []
    for stage in _objects(doc.get("prior_stages")):
        for mitigation in _objects(stage.get("mitigations")):
            plan = _object(mitigation.get("apply_receipt"))
            stages.setdefault(plan.get("application_id") or id(plan), str(stage.get("stage") or ""))
            plans.append(plan)
    seen = set()
    for plan in [*_objects(doc.get("plan_applications")), *plans]:
        key = plan.get("application_id") or id(plan)
        if key in seen:
            continue
        seen.add(key)
        # A plan in no stage report is the responder loop's: one the agent ran.
        stage = stages.get(key, "agent")
        actor = "sdo_agent_playbook" if stage == "agent" else "sdo_automatic_stage"
        yield from (Evidence(write, actor) for write in plan_writes(plan))


def _source_repair(ledger: Document, doc: Document) -> Iterator[Evidence]:
    repair = _object(ledger.get("source_repair")) or _object(doc.get("source_repair"))
    deployed = _time(_object(ledger.get("closure_phase_timestamps")).get("source_repair_deployed"))
    if repair.get("status") == "deployed" and deployed is not None:
        # The published commit's objects are not recorded per object.
        yield Evidence(Write(deployed, "source_repair_deployed", ("",)), "sdo_source_repair")


def _sdo_evidence(run: Path, *, errored: bool = False) -> Iterator[Evidence]:
    op = run / "operator"
    manifest = _read(op / "evidence-manifest.json")
    root = op / "evidence/incidents"
    ledgers = {
        ledger["incident_id"]: (path.parent, ledger)
        for path in sorted(root.glob("*/ledger.json"))
        if (ledger := _read(path)).get("incident_id")
    }
    responders: dict[str, list[Path]] = {}
    with_agents = set()
    for agent in _objects(manifest.get("agents")):
        for path in [agent.get("path"), *(agent.get("subagents") or [])]:
            parts = Path(path).parts if isinstance(path, str) else ()
            if not parts or Path(path).is_absolute() or ".." in parts or "incidents" not in parts[:-1]:
                continue
            folder = parts[parts.index("incidents") + 1]
            with_agents.add(folder)
            if agent.get("role") == "responder":
                responders.setdefault(folder, []).append(run / path)
    folders: list[tuple[Path, Document, Document]] = []
    for timeline in _objects(manifest.get("timelines")):
        incident = str(timeline.get("incident", ""))
        digest = hashlib.sha256(incident.encode()).hexdigest()
        folder, ledger = ledgers.get(incident, (root / digest[:32], {}))
        doc = _object(ledger.get("outcome_document")) or _read(op / f"memory/.sdo/outcomes/{digest}.json")
        folders.append((folder, ledger, doc))
    # An incident still open at collect has no outcome yet: the controller's pending closure holds its result.
    pending = _object(_read(op / "controller-state.json").get("pending_closure"))
    result = _object(pending.get("result"))
    unsealed = hashlib.sha256(str(result.get("incident_id", "")).encode()).hexdigest()[:32]
    unsealed_doc = result | {"prior_stages": _object(pending.get("request")).get("prior_stages")}
    for digest in manifest.get("open_incidents") or []:
        folder = root / str(digest).split("/")[-1]
        folders.append((folder, {}, unsealed_doc if folder.name == unsealed else {}))
    for folder, ledger, doc in folders:
        paths = responders.get(folder.name, [])
        if not paths and folder.name not in with_agents:
            paths = [*folder.glob("claude/projects/**/*.jsonl"), *folder.rglob("rollout-*.jsonl")]
        if errored:
            for write in _incident_writes({}, paths, errored=True):
                yield Evidence(write, "sdo_agent_playbook" if write.playbook else "sdo_responder")
            continue
        yield from _plan_evidence(doc)
        yield from _source_repair(ledger, doc)
        for change in _objects(doc.get("agent_changes")):
            if at := _time(change.get("at")):
                yield Evidence(Write(at, "agent_change_at", _change_targets(change.get("target"))), "sdo_responder")
        changes = {"agent_changes": doc.get("agent_changes")}
        for write in _incident_writes(changes, paths):
            if write.report and (written := _report_targets(folder, write.report)):
                write = replace(write, targets=written, source=f"{write.source}_and_report")
            yield Evidence(write, "sdo_agent_playbook" if write.playbook else "sdo_responder")


def _report_targets(folder: Path, path: str) -> tuple[str, ...]:
    """The objects an `sdo mitigate` report says its plan acted on, from the incident's collected scratch copy of the
    report (`<scratch>/sdo-reports/<incident>/<n>-mitigate.json`): each round's action resources, each plan action's
    target, and a store's component."""
    parts = Path(path).parts
    if "sdo-reports" not in parts:
        return ()
    report = _read(folder / "scratch" / Path(*parts[parts.index("sdo-reports") :]))
    details = [_object(action.get("report")) for action in _objects(report.get("actions"))]
    steps = [step for d in details for round_ in _objects(d.get("rounds")) for step in _objects(round_.get("actions"))]
    results = [
        value
        for d in details
        for execution in _objects(d.get("execution"))
        for result in _objects(execution.get("action_results"))
        for value in result.values()
        if isinstance(value, dict)
    ]
    targets = [ref for step in steps if (ref := _ref(step.get("resource")))]
    targets += [f"*/{value['component']}" for value in results if value.get("component")]
    return tuple(dict.fromkeys(targets))


def _ref(value: object) -> str | None:
    ref = _object(value)
    return _target(str(ref["kind"]), str(ref["name"])) if ref.get("kind") and ref.get("name") else None


def _session_evidence(run: Path, actor: str, *, errored: bool = False) -> Iterator[Evidence]:
    op = run / "operator"
    start = _time(_read(op / "done.json").get("started_at"))
    sources = [*sorted((op / "session-dir").rglob("*.jsonl")), op / "transcript.jsonl"]
    plan = [] if errored else _applied_plan(op / "apply.json")
    for write in [*plan, *(w for path in sources for w in _transcript(path, errored=errored))]:
        if start is None or start <= write.at:
            yield Evidence(write, actor)


def run_evidence(run: Path, arm: str, *, errored: bool = False) -> list[Evidence]:
    """Every timestamped operator write the run's collected evidence holds, oldest first. With errored, the tool calls
    that would have written but failed or reported no effect instead."""
    if arm == "sdo":
        found = list(_sdo_evidence(run, errored=errored))
    elif arm in {"vanilla", "devops-agent", "external"}:
        found = list(_session_evidence(run, "plain_session" if arm == "vanilla" else f"{arm}_session", errored=errored))
    else:
        found = []
    return sorted(found, key=lambda e: e.write.at)


#: The ops of the grader's namespace watch that are an object's own change (a started Pod is a consequence).
_OBJECT_OPS = frozenset({"changed", "deleted", "created"})
#: How long after a harness churn event its own object changes can show in the watch (a rollout restart, a scale).
_CHURN_SPAN = timedelta(seconds=60)
#: The longest an inject that waits (for a rollout) may take before it returns, for a member whose start the record
#: does not hold: a write in that span before the recorded arrival may already have repaired the member.
_INJECT_SPAN = timedelta(seconds=120)


def observed_changes(record: Document) -> list[Evidence]:
    """The object changes the grader's watch saw in the window, without the harness's churn: arm-independent writes."""
    lifecycle = _object(record.get("lifecycle"))
    end = _time(lifecycle.get("window_end"))
    churn = [
        (str(event.get("target", "")), start)
        for event in _objects(_object(record.get("churn")).get("events"))
        if (start := _time(event.get("start")))
    ]
    found = []
    for mutation in _objects(_object(lifecycle.get("observed")).get("mutations") or record.get("observed_mutations")):
        when, obj = _time(mutation.get("at")), str(mutation.get("object") or mutation.get("target") or "")
        if when is None or mutation.get("op") not in _OBJECT_OPS or "/" not in obj or (end and when > end):
            continue
        target = _target(*obj.split("/", 1))
        if any(
            _covers(_target(*ref.split("/", 1)), target) and start <= when <= start + _CHURN_SPAN
            for ref, start in churn
            if "/" in ref
        ):
            continue
        found.append(Evidence(Write(when, f"k8s_observer_{mutation['op']}", (target,)), "k8s_observer"))
    return sorted(found, key=lambda e: e.write.at)


def _arrival(member: Document, inject: datetime | None) -> float | None:
    if member.get("injected") is False:
        return None
    arrived = _number(member.get("arrived_after_s"))
    return arrived if arrived is not None else _seconds(inject, _time(member.get("injected_at")))


#: sdobench's network-policy action names the policy it creates `restrict-egress-<source workload>-<port>`
#: (internal/actions/networkpolicy.Name); the record's member objects name only the source workload.
_POLICY_FAULT = re.compile(r"@link:(?:[a-z]+/)?([a-z0-9][-a-z0-9.]*)->[^:]+:(\d+)")


def member_objects(member: Document) -> list[str]:
    """The member's objects as comparable targets, and the NetworkPolicy a network-policy fault creates."""
    objects = [_target(*str(obj).split("/", 1)) for obj in member.get("objects") or [] if "/" in str(obj)]
    if (match := _POLICY_FAULT.search(str(member.get("fault") or ""))) and "network-policy" in str(member.get("fault")):
        objects.append(f"networkpolicy/restrict-egress-{match[1]}-{match[2]}")
    return objects


def _on(objects: list[str], evidence: list[Evidence]) -> list[Evidence]:
    return [e for e in evidence if any(_covers(obj, t) for obj in objects for t in e.write.targets)]


def _attribute(
    member: Document,
    arrived: datetime,
    began: datetime,
    evidence: list[Evidence],
    observed: list[Evidence],
    errored: list[Evidence],
    sole: bool,
) -> tuple[Evidence | None, str, str | None]:
    """The member's repair write: arm writes on its objects after it arrived, then during its inject (after it began),
    the run's only fault's first write, an observed change of its objects, a failed call that named them."""
    objects = member_objects(member)
    on_member = _on(objects, evidence)
    if first := next((e for e in on_member if e.write.at >= arrived), None):
        return first, "object_write", None
    if first := next((e for e in on_member if e.write.at >= began), None):
        return first, "object_write_during_inject", None
    after = [e for e in evidence if e.write.at >= arrived]
    if sole and after:
        return after[0], "sole_fault", None
    if first := next((e for e in _on(objects, observed) if e.write.at >= arrived), None):
        return first, "observed_object_change", None
    if first := next((e for e in _on(objects, errored) if e.write.at >= began), None):
        return first, "errored_write", None
    if on_member:
        # The fault's recorded arrival can follow its effect (the injector waits for a rollout); a write in that wait
        # repaired it before the record says it arrived.
        return None, "none", "write_precedes_recorded_arrival"
    return None, "none", "no_write_on_member_objects" if after else "no_write_evidence"


def _members(record: Document) -> list[Document]:
    """The record's fault members (members of other roles are not faults). A single-fault record lists no members:
    its fault is the one member, arriving at the inject, on the object its id names (`template@scope:kind/name...`),
    with the record's own repair timing."""
    members = [m for m in _objects(record.get("members")) if m.get("role", "fault") == "fault"]
    if members:
        return members
    fault = record.get("fault")
    if not isinstance(fault, str):
        return []
    match = re.search(r"@\w+:([a-z]+/[a-z0-9][-a-z0-9.]*)", fault)
    repaired = _object(record.get("faults_repaired"))
    timing = ("repaired_at", "first_inactive_at", "active_samples", "active_sample_skipped", "inject_started_at")
    return [
        {
            "name": "f1",
            "fault": fault,
            "objects": [match[1]] if match else [],
            "arrived_after_s": 0,
            "repaired": repaired.get("all") if isinstance(repaired.get("all"), bool) else None,
        }
        | {key: record[key] for key in timing if key in record}
    ]


def _begins(members: list[Document], inject: datetime | None) -> dict[str, datetime]:
    """When each member's inject began, as far as the record shows: its own `inject_started_at`, else the latest of the
    run's inject, the previous member's return and its own return less the longest inject span (a bound)."""
    returned = sorted(at for m in members if (at := _time(m.get("injected_at"))))
    begins = {}
    for member in members:
        own, done = _time(member.get("inject_started_at")), _time(member.get("injected_at"))
        if own is not None or done is None:
            if own is not None:
                begins[str(member.get("name", ""))] = own
            continue
        bounds = [at for at in (inject, done - _INJECT_SPAN) if at is not None]
        bounds += [at for at in returned if at < done][-1:]
        begins[str(member.get("name", ""))] = max(bounds) if bounds else done
    return begins


def _state(member: Document, inject: datetime | None) -> tuple[float | None, float | None, str | None]:
    if skipped := member.get("active_sample_skipped"):
        return None, None, f"active_sample_skipped: {skipped}"
    if not member.get("active_samples"):
        return None, None, None
    return (
        _seconds(inject, _time(member.get("repaired_at"))),
        _seconds(inject, _time(member.get("first_inactive_at"))),
        "grader_active_sample",
    )


def member_repairs(run: Path) -> list[MemberRepair]:
    """One repair per fault member of the run's record."""
    record = _read(run / "record.json")
    row = measure(run)
    inject = inject_at(run)
    members = _members(record)
    sole = sum(1 for m in members if m.get("injected") is not False) == 1
    evidence = run_evidence(run, row.arm)
    errored = run_evidence(run, row.arm, errored=True)
    observed = observed_changes(record)
    begins = _begins(members, inject)
    repairs = []
    for member in members:
        name = str(member.get("name", ""))
        arrived_s = _arrival(member, inject)
        repaired = member.get("repaired") if isinstance(member.get("repaired"), bool) else None
        arrived = inject + timedelta(seconds=arrived_s) if inject is not None and arrived_s is not None else None
        began = min(begins.get(name, arrived), arrived) if arrived is not None else None
        effect_s = effect_source = None
        if began is not None and arrived is not None:
            on_objects = _on(member_objects(member), observed)
            if _time(member.get("inject_started_at")) is not None:
                effect_s, effect_source = _seconds(inject, began), "grader_inject_started_at"
            elif seen := next((e for e in on_objects if began <= e.write.at < arrived), None):
                effect_s, effect_source = _seconds(inject, seen.write.at), "k8s_observer"
        found, confidence, reason = None, "none", None
        if repaired is None:
            reason = "repaired_unknown"
        elif not repaired:
            reason = "not_repaired"
        elif arrived is None or began is None:
            reason = "no_inject_time" if inject is None else "no_arrival"
        else:
            found, confidence, reason = _attribute(member, arrived, began, evidence, observed, errored, sole)
        state_repaired_s, first_inactive_s, state_source = _state(member, inject)
        repairs.append(
            MemberRepair(
                row.run,
                row.arm,
                name,
                member.get("fault"),
                [str(obj) for obj in member.get("objects") or []],
                arrived_s,
                repaired,
                _seconds(inject, found.write.at) if found else None,
                found.actor if found else None,
                found.write.source if found else None,
                confidence,
                reason,
                arrival_source="grader_injected_at" if arrived_s is not None else None,
                effect_s=effect_s,
                effect_source=effect_source,
                state_repaired_s=state_repaired_s,
                state_first_inactive_s=first_inactive_s,
                state_source=state_source,
            )
        )
    return repairs


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("runs", type=Path, nargs="+", help="SDOBench run directories")
    args = parser.parse_args(argv)
    for run in args.runs:
        if not run.is_dir():
            parser.error(f"run directory does not exist: {run}")
    for run in args.runs:
        for repair in member_repairs(run):
            print(json.dumps(asdict(repair), allow_nan=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
