"""Per-fault repair times derived from a run's write evidence, using synthetic run directories."""

import hashlib
import json
from pathlib import Path

from benchmarks.fuzzops.fault_repairs import main, member_repairs
from tests.unit.benchmarks.fuzzops.test_row_metrics import at, put, transcript


def record(run: Path, members: list[dict[str, object]]) -> None:
    put(
        run,
        "record.json",
        {
            "fault": "synthetic",
            "valid": True,
            "window": {"BadSeconds": 10},
            "last_bad_second": 59,
            "recovered_in_window": True,
            "lifecycle": {"inject_at": at(0)},
            "members": members,
        },
    )
    put(run, "result.json", {"status": "done"})


def member(name: str, objects: list[str], *, arrived: int | None = None, repaired: bool = True) -> dict[str, object]:
    value: dict[str, object] = {
        "name": name,
        "role": "fault",
        "objects": objects,
        "injected": True,
        "injected_at": at(arrived or 0),
        "repaired": repaired,
        "active_at_end": not repaired,
    }
    if arrived is not None:
        value["arrived_after_s"] = arrived
    return value


def by_name(run: Path) -> dict[str, dict[str, object]]:
    return {repair.member: vars(repair) for repair in member_repairs(run)}


def test_plain_session_repair_is_the_first_write_on_the_members_objects_after_it_arrived(tmp_path: Path) -> None:
    record(
        tmp_path,
        [
            member("f1", ["svc/web"]),
            member("f2", ["deploy/db", "deploy/db-cache"], arrived=20),
            member("f3", ["deploy/queue"], arrived=25, repaired=False),
            member("f4", ["configmap/settings"], arrived=30),
        ],
    )
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    transcript(
        tmp_path,
        "operator/transcript.jsonl",
        [
            (10, 11, "kubectl patch svc web -p '{}'", False, "service/web patched"),
            # Before f2 arrived: it cannot have repaired f2.
            (15, 16, "kubectl exec deploy/db -- mongo app --eval 'db.items.insertOne({a: 1})'", False, "{}"),
            # A read on the member's pod is no repair.
            (22, 23, "kubectl exec db-6d4f8b7c9-abcde -- mongo app --eval 'db.items.find().count()'", False, "3"),
            (
                31,
                32,
                "kubectl exec db-6d4f8b7c9-abcde -- mongo app --eval 'db.items_old.renameCollection(\"items\")'",
                False,
                '{ "ok" : 1 }',
            ),
            (40, 41, "kubectl patch svc web -p '{}'", False, "service/web patched"),
            (45, 46, "kubectl rollout restart deploy/other", False, "deployment.apps/other restarted"),
        ],
    )
    repairs = by_name(tmp_path)
    assert {name: (r["arrived_s"], r["repaired_s"], r["repair_source"]) for name, r in repairs.items()} == {
        "f1": (0, 10, "plain_session"),
        "f2": (20, 31, "plain_session"),
        "f3": (25, None, None),
        "f4": (30, None, None),
    }
    assert repairs["f1"]["confidence"] == "object_write"
    assert repairs["f3"]["reason"] == "not_repaired"
    assert repairs["f4"]["confidence"] == "none"
    assert repairs["f4"]["reason"] == "no_write_on_member_objects"


def test_sdo_repairs_come_from_the_automatic_stage_the_responder_and_its_change_records(tmp_path: Path) -> None:
    record(
        tmp_path,
        [
            member("f1", ["svc/web"]),
            member("f2", ["deploy/db"], arrived=5),
            member("f3", ["configmap/settings"], arrived=5),
        ],
    )
    incident = "app-1"
    folder = f"operator/evidence/incidents/{hashlib.sha256(incident.encode()).hexdigest()[:32]}"
    put(
        tmp_path,
        "operator/evidence-manifest.json",
        {
            "timelines": [
                {"incident": incident, "opened_at": at(8), "health_cleared_at": at(70), "resolution_path": "responder"}
            ],
            "agents": [{"role": "responder", "incident": incident, "path": f"{folder}/claude/projects/w/s.jsonl"}],
        },
    )
    put(tmp_path, "operator/collect.json", {"page_source": "own", "sdo_page_at": at(8)})
    ref = {"api_version": "v1", "kind": "Service", "name": "web", "namespace": "app"}
    stage_plan = {
        "application_id": "application-1",
        "applied": True,
        "completed_at": at(12),
        "actions_applied": [{"reconcile_from_source": {"ref": ref}}],
    }
    put(
        tmp_path,
        f"{folder}/ledger.json",
        {
            "incident_id": incident,
            "outcome_document": {
                "plan_applications": [stage_plan],
                "prior_stages": [{"mitigations": [{"apply_receipt": stage_plan}]}],
                "agent_changes": [
                    {"at": at(50), "summary": "restored the config", "target": "ConfigMap/app/settings"},
                ],
            },
        },
    )
    transcript(
        tmp_path,
        f"{folder}/claude/projects/w/s.jsonl",
        [(40, 41, "kubectl rollout restart deploy/db", False, "deployment.apps/db restarted")],
    )
    repairs = by_name(tmp_path)
    assert {name: (r["repaired_s"], r["repair_source"]) for name, r in repairs.items()} == {
        "f1": (12, "sdo_automatic_stage"),
        "f2": (40, "sdo_responder"),
        "f3": (50, "sdo_responder"),
    }


def test_a_store_write_repairs_the_workload_it_reached_never_a_same_named_service_or_a_longer_name(
    tmp_path: Path,
) -> None:
    record(
        tmp_path,
        [
            member("f1", ["deploy/cache"]),
            member("f2", ["svc/cache"]),
            member("f3", ["deploy/front"]),
            member("f4", ["deploy/user"]),
        ],
    )
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    transcript(
        tmp_path,
        "operator/transcript.jsonl",
        [
            # A helper Pod flushes the cache; its health check of another service writes nothing there.
            (
                10,
                11,
                "kubectl run flush --rm -i --restart=Never --image=busybox -- "
                "sh -c 'printf \"flush_all\\r\\n\" | nc cache 11211; nc -z user 8086'",
                False,
                "OK",
            ),
            (20, 21, "kubectl rollout restart deploy/front-proxy", False, "deployment.apps/front-proxy restarted"),
        ],
    )
    repairs = by_name(tmp_path)
    assert {name: r["repaired_s"] for name, r in repairs.items()} == {"f1": 10, "f2": None, "f3": None, "f4": None}


def test_a_sole_fault_takes_the_first_write_when_none_names_its_objects(tmp_path: Path) -> None:
    record(tmp_path, [member("f1", ["deploy/db"])])
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    transcript(
        tmp_path,
        "operator/transcript.jsonl",
        [(20, 21, "kubectl rollout restart deploy/frontend", False, "deployment.apps/frontend restarted")],
    )
    (repair,) = member_repairs(tmp_path)
    assert (repair.repaired_s, repair.repair_source, repair.confidence) == (20, "plain_session", "sole_fault")


def test_a_single_fault_record_is_one_member_on_the_object_its_id_names(tmp_path: Path) -> None:
    # Single-fault records list no members. The automatic stage's exec plan names the workload's Pod.
    record(tmp_path, [])
    data = json.loads((tmp_path / "record.json").read_text())
    data.pop("members")
    put(
        tmp_path,
        "record.json",
        data | {"fault": "cache-garbage@dependency:deploy/cache:11211", "faults_repaired": {"all": True}},
    )
    incident = "app-1"
    folder = f"operator/evidence/incidents/{hashlib.sha256(incident.encode()).hexdigest()[:32]}"
    put(
        tmp_path,
        "operator/evidence-manifest.json",
        {"timelines": [{"incident": incident, "opened_at": at(8), "resolution_path": "deterministic"}]},
    )
    pod = {"api_version": "v1", "kind": "Pod", "name": "cache-6d4f8b7c9-abcde", "namespace": "app"}
    exec_plan = {
        "application_id": "application-1",
        "applied": True,
        "completed_at": at(14),
        "actions_applied": [{"ensure_exec": {"ensure": {"container": "cache", "pod": pod}}}],
    }
    put(
        tmp_path,
        f"{folder}/ledger.json",
        {
            "incident_id": incident,
            "outcome_document": {
                "plan_applications": [exec_plan],
                "prior_stages": [{"mitigations": [{"apply_receipt": exec_plan}]}],
            },
        },
    )
    (repair,) = member_repairs(tmp_path)
    assert (repair.member, repair.objects, repair.arrived_s) == ("f1", ["deploy/cache"], 0)
    assert (repair.repaired_s, repair.repair_source, repair.confidence) == (14, "sdo_automatic_stage", "object_write")


def test_cli_prints_one_line_per_member(tmp_path: Path, capsys) -> None:
    record(tmp_path, [member("f1", ["deploy/db"], repaired=False)])
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    assert main([str(tmp_path)]) == 0
    (line,) = capsys.readouterr().out.splitlines()
    assert json.loads(line) | {"run": ""} == {
        "run": "",
        "arm": "vanilla",
        "member": "f1",
        "fault": None,
        "objects": ["deploy/db"],
        "arrived_s": 0,
        "repaired": False,
        "repaired_s": None,
        "repair_source": None,
        "evidence": None,
        "confidence": "none",
        "reason": "not_repaired",
    }
