"""Per-fault repair times derived from a run's write evidence, using synthetic run directories."""

import base64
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
                "prior_stages": [{"stage": "deterministic", "mitigations": [{"apply_receipt": stage_plan}]}],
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


def test_a_playbook_the_responder_ran_is_its_own_never_the_automatic_stages(tmp_path: Path) -> None:
    # The automatic stage is off: the controller reports the responder's `sdo mitigate` under its `agent` stage.
    record(
        tmp_path,
        [
            member("f1", ["svc/web"]),
            member("f2", ["deploy/db"]),
            member("f3", ["deploy/cache"]),
            member("f4", ["deploy/queue"]),
            member("f5", ["deploy/api"]),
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

    def plan(app: str, name: str, second: int) -> dict[str, object]:
        ref = {"api_version": "apps/v1", "kind": "Deployment", "name": name, "namespace": "app"}
        return {
            "application_id": app,
            "program_ids": ["synthetic-playbook"],
            "applied": True,
            "completed_at": at(second),
            "actions_applied": [{"reconcile_from_source": {"ref": ref}}],
        }

    agent_plan, unstaged_plan, stage_plan = plan("a-1", "db", 20), plan("a-2", "cache", 30), plan("s-1", "queue", 12)
    put(
        tmp_path,
        f"{folder}/ledger.json",
        {
            "incident_id": incident,
            "outcome_document": {
                "plan_applications": [agent_plan, unstaged_plan, stage_plan],
                "prior_stages": [
                    {"stage": "deterministic", "mitigations": [{"apply_receipt": stage_plan}]},
                    {"stage": "agent", "mitigations": [{"apply_receipt": agent_plan}]},
                ],
            },
        },
    )
    transcript(
        tmp_path,
        f"{folder}/claude/projects/w/s.jsonl",
        [
            (40, 41, "sdo mitigate synthetic-playbook --bind ref=Service/app/web", False, "applied"),
            (45, 46, "kubectl rollout restart deploy/api", False, "deployment.apps/api restarted"),
        ],
    )
    repairs = by_name(tmp_path)
    assert {name: (r["repaired_s"], r["repair_source"]) for name, r in repairs.items()} == {
        "f1": (40, "sdo_agent_playbook"),
        "f2": (20, "sdo_agent_playbook"),
        "f3": (30, "sdo_agent_playbook"),
        "f4": (12, "sdo_automatic_stage"),
        "f5": (45, "sdo_responder"),
    }


def test_a_plan_repair_is_timed_at_its_write_never_at_the_wait_that_follows(tmp_path: Path) -> None:
    # The plan patches deploy/db, then a script deletes a web Pod and waits for the rollout until 200 s; an object
    # action after the script has no recorded write time, so it keeps the completion, marked as such.
    record(
        tmp_path,
        [
            member("f1", ["deploy/db"]),
            member("f2", ["deploy/web"]),
            member("f3", ["configmap/settings"]),
            member("f4", ["deploy/cache"]),
        ],
    )
    incident = "app-1"
    folder = f"operator/evidence/incidents/{hashlib.sha256(incident.encode()).hexdigest()[:32]}"
    put(
        tmp_path,
        "operator/evidence-manifest.json",
        {"timelines": [{"incident": incident, "opened_at": at(8), "resolution_path": "deterministic"}]},
    )
    db = {"api_version": "apps/v1", "kind": "Deployment", "name": "db", "namespace": "app"}
    pod = {"api_version": "v1", "kind": "Pod", "name": "web-6d4f8b7c9-abcde", "namespace": "app"}
    settings = {"api_version": "v1", "kind": "ConfigMap", "name": "settings", "namespace": "app"}
    script = {
        "receipts": [
            {"method": "get", "path": "/api/v1/namespaces/app/pods", "started_at": at(21), "completed_at": at(21)},
            # A failed write and a request passed through to the workload wrote nothing.
            {
                "method": "delete",
                "path": "/api/v1/namespaces/app/configmaps/settings",
                "status": 404,
                "started_at": at(21),
            },
            {
                "method": "create",
                "path": "/api/v1/namespaces/app/services/settings/proxy",
                "status": 200,
                "started_at": at(21),
            },
            {
                "method": "delete",
                "path": "/api/v1/namespaces/app/pods/web-6d4f8b7c9-abcde",
                "status": 200,
                "written": [pod],
                "started_at": at(22),
                "completed_at": at(23),
            },
            # An exec writes through the container; the receipt names no written object, its path does.
            {
                "method": "create",
                "path": "/api/v1/namespaces/app/pods/cache-6d4f8b7c9-abcde/exec",
                "status": 101,
                "started_at": at(24),
            },
        ]
    }
    actions = [
        {"patch_object": {"ref": db, "type": "json", "patch_json": "W10="}},
        {"run_script": {"script": "kubectl delete pod ...; kubectl rollout status ...", "timeout": "180s"}},
        {"patch_object": {"ref": settings, "type": "json", "patch_json": "W10="}},
    ]
    plan = {
        "application_id": "application-1",
        "applied": True,
        "started_at": at(20),
        "completed_at": at(200),
        "plan": {"actions": actions},
        "actions_applied": actions,
        "action_reports": [
            {"status": "applied"},
            {
                "action_index": 1,
                "status": "applied",
                "script_result_json": base64.b64encode(json.dumps(script).encode()).decode(),
            },
            {"action_index": 2, "status": "applied"},
        ],
        "object_effects": [
            {"ref": pod, "operation": "delete", "confirmed": True},
            {"ref": db, "operation": "patch", "confirmed": True},
        ],
    }
    put(
        tmp_path,
        f"{folder}/ledger.json",
        {
            "incident_id": incident,
            "outcome_document": {
                "plan_applications": [plan],
                "prior_stages": [{"stage": "deterministic", "mitigations": [{"apply_receipt": plan}]}],
            },
        },
    )
    repairs = by_name(tmp_path)
    assert {name: (r["repaired_s"], r["evidence"], r["repair_source"]) for name, r in repairs.items()} == {
        "f1": (20, "plan_application_started_at", "sdo_automatic_stage"),
        "f2": (22, "plan_script_write_started_at", "sdo_automatic_stage"),
        "f3": (200, "plan_application_completed_at", "sdo_automatic_stage"),
        "f4": (24, "plan_script_write_started_at", "sdo_automatic_stage"),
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
                "prior_stages": [{"stage": "deterministic", "mitigations": [{"apply_receipt": exec_plan}]}],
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
