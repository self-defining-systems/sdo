"""Per-fault repair times for FuzzOps runs, from the write evidence row_metrics already reads, without a cluster.

A run's record lists every member fault with its arrival, the Kubernetes objects it touched and whether it was
repaired at the end, but not when. A repaired member's repair time is the first operator write to one of its objects
at or after its arrival: a plain agent session's tool call, the SDO responder's tool call, change record or
`sdo mitigate` plan, an SDO automatic-stage plan, or a broker-deployed source repair. A run with one injected fault
takes the first write of any target when none names the fault's objects. Otherwise the member keeps no time and says
why. Times are seconds after the inject.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
from dataclasses import asdict, dataclass
from datetime import timedelta
from pathlib import Path
from typing import TYPE_CHECKING

from benchmarks.fuzzops.row_metrics import (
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
)

if TYPE_CHECKING:
    from collections.abc import Iterator
    from datetime import datetime

    from benchmarks.fuzzops.row_metrics import Document


@dataclass(frozen=True)
class Evidence:
    write: Write
    #: Who wrote: plain_session (or <arm>_session), sdo_responder, sdo_automatic_stage or sdo_source_repair.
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
    #: object_write (a write named one of the member's objects), sole_fault (the run's only fault, any write) or none.
    confidence: str
    reason: str | None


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


def _refs(value: object) -> Iterator[Document]:
    """The objects a plan's actions write: every namespaced object reference except what an action only observes."""
    if isinstance(value, dict):
        if isinstance(value.get("kind"), str) and isinstance(value.get("name"), str) and value.get("namespace"):
            yield value
        for key, item in value.items():
            if key != "observe":
                yield from _refs(item)
    elif isinstance(value, list):
        for item in value:
            yield from _refs(item)


def _plan_evidence(doc: Document) -> Iterator[Evidence]:
    stage = [
        _object(m.get("apply_receipt"))
        for s in _objects(doc.get("prior_stages"))
        for m in _objects(s.get("mitigations"))
    ]
    staged = {plan.get("application_id") for plan in stage if plan.get("application_id")}
    for plan in [*_objects(doc.get("plan_applications")), *stage]:
        if plan.get("applied") is not True or plan.get("dry_run") or plan.get("rolled_back"):
            continue
        at = _time(plan.get("applied_at")) or _time(plan.get("completed_at"))
        if at is None:
            continue
        refs = [
            *(_object(e.get("ref")) for e in _objects(plan.get("object_effects")) if e.get("confirmed")),
            *_refs([plan.get("actions_applied"), plan.get("plan")]),
        ]
        targets = tuple(dict.fromkeys(_target(r["kind"], r["name"]) for r in refs if r.get("kind") and r.get("name")))
        source = "plan_application_applied_at" if _time(plan.get("applied_at")) else "plan_application_completed_at"
        # The automatic stage's plans are its prior stages; every other applied plan is the responder's.
        automatic = plan in stage or plan.get("application_id") in staged
        yield Evidence(Write(at, source, targets), "sdo_automatic_stage" if automatic else "sdo_responder")


def _source_repair(ledger: Document, doc: Document) -> Iterator[Evidence]:
    repair = _object(ledger.get("source_repair")) or _object(doc.get("source_repair"))
    deployed = _time(_object(ledger.get("closure_phase_timestamps")).get("source_repair_deployed"))
    if repair.get("status") == "deployed" and deployed is not None:
        # The published commit's objects are not recorded per object.
        yield Evidence(Write(deployed, "source_repair_deployed", ("",)), "sdo_source_repair")


def _sdo_evidence(run: Path) -> Iterator[Evidence]:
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
        yield from _plan_evidence(doc)
        yield from _source_repair(ledger, doc)
        for change in _objects(doc.get("agent_changes")):
            if at := _time(change.get("at")):
                yield Evidence(Write(at, "agent_change_at", _change_targets(change.get("target"))), "sdo_responder")
        paths = responders.get(folder.name, [])
        if not paths and folder.name not in with_agents:
            paths = [*folder.glob("claude/projects/**/*.jsonl"), *folder.rglob("rollout-*.jsonl")]
        changes = {"agent_changes": doc.get("agent_changes")}
        yield from (Evidence(w, "sdo_responder") for w in _incident_writes(changes, paths))


def _session_evidence(run: Path, actor: str) -> Iterator[Evidence]:
    op = run / "operator"
    start = _time(_read(op / "done.json").get("started_at"))
    sources = [*sorted((op / "session-dir").rglob("*.jsonl")), op / "transcript.jsonl"]
    for write in [*_applied_plan(op / "apply.json"), *(w for path in sources for w in _transcript(path))]:
        if start is None or start <= write.at:
            yield Evidence(write, actor)


def run_evidence(run: Path, arm: str) -> list[Evidence]:
    """Every timestamped operator write the run's collected evidence holds, oldest first."""
    if arm == "sdo":
        found = list(_sdo_evidence(run))
    elif arm in {"vanilla", "devops-agent", "external"}:
        found = list(_session_evidence(run, "plain_session" if arm == "vanilla" else f"{arm}_session"))
    else:
        found = []
    return sorted(found, key=lambda e: e.write.at)


def _arrival(member: Document, inject: datetime | None) -> float | None:
    if member.get("injected") is False:
        return None
    arrived = _number(member.get("arrived_after_s"))
    return arrived if arrived is not None else _seconds(inject, _time(member.get("injected_at")))


def _attribute(
    member: Document, arrived: datetime, evidence: list[Evidence], sole: bool
) -> tuple[Evidence | None, str, str | None]:
    objects = [_target(*str(obj).split("/", 1)) for obj in member.get("objects") or [] if "/" in str(obj)]
    on_member = [e for e in evidence if any(_covers(obj, t) for obj in objects for t in e.write.targets)]
    after = [e for e in evidence if e.write.at >= arrived]
    if first := next((e for e in on_member if e.write.at >= arrived), None):
        return first, "object_write", None
    if sole and after:
        return after[0], "sole_fault", None
    if on_member:
        # The fault's recorded arrival can follow its effect (the injector waits for a rollout); a write in that wait
        # repaired it before the record says it arrived.
        return None, "none", "write_precedes_recorded_arrival"
    return None, "none", "no_write_on_member_objects" if after else "no_write_evidence"


def _members(record: Document) -> list[Document]:
    """The record's fault members (members of other roles are not faults). A single-fault record lists no members:
    its fault is the one member, arriving at the inject, on the object its id names (`template@scope:kind/name...`)."""
    members = [m for m in _objects(record.get("members")) if m.get("role", "fault") == "fault"]
    if members:
        return members
    fault = record.get("fault")
    if not isinstance(fault, str):
        return []
    match = re.search(r"@\w+:([a-z]+/[a-z0-9][-a-z0-9.]*)", fault)
    repaired = _object(record.get("faults_repaired"))
    return [
        {
            "name": "f1",
            "fault": fault,
            "objects": [match[1]] if match else [],
            "arrived_after_s": 0,
            "repaired": repaired.get("all") if isinstance(repaired.get("all"), bool) else None,
        }
    ]


def member_repairs(run: Path) -> list[MemberRepair]:
    """One repair per fault member of the run's record."""
    record = _read(run / "record.json")
    row = measure(run)
    inject = inject_at(run)
    members = _members(record)
    sole = sum(1 for m in members if m.get("injected") is not False) == 1
    evidence = run_evidence(run, row.arm)
    repairs = []
    for member in members:
        arrived_s = _arrival(member, inject)
        repaired = member.get("repaired") if isinstance(member.get("repaired"), bool) else None
        found, confidence, reason = None, "none", None
        if repaired is None:
            reason = "repaired_unknown"
        elif not repaired:
            reason = "not_repaired"
        elif inject is None or arrived_s is None:
            reason = "no_inject_time" if inject is None else "no_arrival"
        else:
            arrived = inject + timedelta(seconds=arrived_s)
            found, confidence, reason = _attribute(member, arrived, evidence, sole)
        repairs.append(
            MemberRepair(
                row.run,
                row.arm,
                str(member.get("name", "")),
                member.get("fault"),
                [str(obj) for obj in member.get("objects") or []],
                arrived_s,
                repaired,
                _seconds(inject, found.write.at) if found else None,
                found.actor if found else None,
                found.write.source if found else None,
                confidence,
                reason,
            )
        )
    return repairs


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("runs", type=Path, nargs="+", help="FuzzOps run directories")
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
