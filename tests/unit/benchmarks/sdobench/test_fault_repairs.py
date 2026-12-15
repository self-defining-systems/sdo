"""Per-fault repair times derived from a run's write evidence, using synthetic run directories."""

import base64
import hashlib
import json
from pathlib import Path

from benchmarks.sdobench.fault_repairs import main, member_repairs
from tests.unit.benchmarks.sdobench.test_row_metrics import at, put, transcript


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
        "arrival_source": "grader_injected_at",
        "effect_s": None,
        "effect_source": None,
        "state_repaired_s": None,
        "state_first_inactive_s": None,
        "state_source": None,
    }


def test_kubectl_writes_named_by_their_receipts_or_assignments_time_their_members(tmp_path: Path) -> None:
    # `set env` / `set image` name the object before their assignments; `rollout undo` in a loop acknowledges with
    # "rolled back" even when a later read in the same call is refused.
    record(
        tmp_path,
        [
            member("f1", ["deploy/frontend"]),
            member("f2", ["deploy/gateway"]),
            member("f3", ["deploy/db"]),
            member("f4", ["deploy/shipping"]),
        ],
    )
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    transcript(
        tmp_path,
        "operator/transcript.jsonl",
        [
            (
                10,
                40,
                "kubectl set env deploy/frontend -n app ADDR=catalog:8080 && kubectl rollout status deploy/frontend",
                False,
                'deployment.apps/frontend env updated\ndeployment "frontend" successfully rolled out',
            ),
            (12, 13, "kubectl set env deploy/gateway -n app TIMEOUT-", False, "deployment.apps/gateway env updated"),
            (14, 15, "kubectl -n app set image deploy/db db=db:17", False, "deployment.apps/db image updated"),
            (
                20,
                21,
                "for d in shipping db; do kubectl rollout undo deploy/$d -n app; done; kubectl get secrets -n app",
                False,
                "deployment.apps/shipping rolled back\ndeployment.apps/db rolled back\n"
                "Error from server (Forbidden): secrets is forbidden",
            ),
        ],
    )
    repairs = by_name(tmp_path)
    assert {name: (r["repaired_s"], r["confidence"]) for name, r in repairs.items()} == {
        "f1": (10, "object_write"),
        "f2": (12, "object_write"),
        "f3": (14, "object_write"),
        "f4": (20, "object_write"),
    }


def test_store_clients_that_change_state_through_settings_scripts_or_failed_calls_time_their_members(
    tmp_path: Path,
) -> None:
    record(
        tmp_path,
        [member("f1", ["deploy/cart-store"]), member("f2", ["deploy/timeline-redis"]), member("f3", ["deploy/feed"])],
    )
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    transcript(
        tmp_path,
        "operator/transcript.jsonl",
        [
            # A read is no write; the unpause is.
            (10, 11, "kubectl exec deploy/cart-store -- sh -c 'valkey-cli info clients'", False, "blocked_clients:0"),
            (12, 13, "kubectl exec deploy/cart-store -- sh -c 'valkey-cli client unpause'", False, "OK"),
            (
                20,
                21,
                "kubectl exec deploy/timeline-redis -- redis-cli EVAL \"redis.call('RENAME','bak:1','1')\" 0",
                False,
                "(nil)",
            ),
            # The call wrote (removed 60) and then a later command in it failed: an errored write, kept last.
            (
                30,
                31,
                "kubectl exec deploy/feed -- sh -c 'for k in $(redis-cli --scan); do redis-cli zrem $k x; done; false'",
                True,
                "removed 60\ncommand terminated with exit code 1",
            ),
        ],
    )
    repairs = by_name(tmp_path)
    assert {name: (r["repaired_s"], r["evidence"], r["confidence"]) for name, r in repairs.items()} == {
        "f1": (12, "claude_tool_start", "object_write"),
        "f2": (20, "claude_tool_start", "object_write"),
        "f3": (30, "claude_tool_start_errored", "errored_write"),
    }


def test_a_write_during_the_members_inject_repairs_it_and_the_watched_change_times_its_effect(tmp_path: Path) -> None:
    # f2's inject began when f1's returned (3 s) and returned at 23 s after waiting; the grader's watch saw its Service
    # change at 6 s and the automatic stage restored it at 18 s, before the recorded arrival.
    record(tmp_path, [member("f1", ["deploy/db"], arrived=3), member("f2", ["svc/cache", "deploy/rate"], arrived=23)])
    record_doc = json.loads((tmp_path / "record.json").read_text())
    record_doc["lifecycle"]["observed"] = {
        "mutations": [
            {"at": at(6), "object": "service/cache", "op": "changed", "target": "service/cache"},
            {"at": at(18), "object": "service/cache", "op": "changed", "target": "service/cache"},
        ]
    }
    put(tmp_path, "record.json", record_doc)
    incident = "app-1"
    folder = f"operator/evidence/incidents/{hashlib.sha256(incident.encode()).hexdigest()[:32]}"
    put(
        tmp_path,
        "operator/evidence-manifest.json",
        {"timelines": [{"incident": incident, "opened_at": at(8), "resolution_path": "deterministic"}]},
    )
    ref = {"api_version": "v1", "kind": "Service", "name": "cache", "namespace": "app"}
    plan = {
        "application_id": "application-1",
        "applied": True,
        "started_at": at(18),
        "completed_at": at(19),
        "actions_applied": [{"reconcile_from_source": {"ref": ref}}],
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
    f2 = by_name(tmp_path)["f2"]
    assert (f2["repaired_s"], f2["repair_source"], f2["confidence"]) == (
        18,
        "sdo_automatic_stage",
        "object_write_during_inject",
    )
    assert (f2["arrived_s"], f2["effect_s"], f2["effect_source"]) == (23, 6, "k8s_observer")


def test_the_graders_watch_times_a_repair_no_operator_write_names_but_never_its_churn(tmp_path: Path) -> None:
    record(
        tmp_path,
        [
            member("f1", ["deploy/api"]),
            member("f2", ["deploy/orders"], arrived=1),
            member("f3", ["deploy/worker"], arrived=2),
            member("f4", ["deploy/queue"], arrived=2),
        ],
    )
    doc = json.loads((tmp_path / "record.json").read_text())
    doc["fault"] = "synthetic"
    doc["members"][1]["fault"] = "network-policy-deny@link:orders->db:3306"
    doc["lifecycle"]["window_end"] = at(100)
    doc["churn"] = {"events": [{"kind": "rollout-restart", "target": "deploy/worker", "start": at(40)}]}
    doc["lifecycle"]["observed"] = {
        "mutations": [
            {"at": at(30), "object": "deployment/api", "op": "changed"},
            {"at": at(31), "object": "pod/api-6d4f8b7c9-abcde", "op": "pod-started"},
            # The NetworkPolicy the network-policy fault created, deleted by someone.
            {"at": at(35), "object": "networkpolicy/restrict-egress-orders-3306", "op": "deleted"},
            # The harness's churn restarted worker: not a repair.
            {"at": at(45), "object": "deployment/worker", "op": "changed"},
            # After the window: not counted.
            {"at": at(110), "object": "deployment/queue", "op": "changed"},
        ]
    }
    put(tmp_path, "record.json", doc)
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    repairs = by_name(tmp_path)
    assert {name: (r["repaired_s"], r["repair_source"], r["confidence"]) for name, r in repairs.items()} == {
        "f1": (30, "k8s_observer", "observed_object_change"),
        "f2": (35, "k8s_observer", "observed_object_change"),
        "f3": (None, None, "none"),
        "f4": (None, None, "none"),
    }


def test_the_graders_own_state_samples_are_carried_with_their_source(tmp_path: Path) -> None:
    sampled = member("f1", ["deploy/db"]) | {
        "active_samples": 9,
        "active_sample_every_s": 10,
        "first_inactive_at": at(40),
        "repaired_at": at(50),
    }
    skipped = member("f2", ["deploy/cache"]) | {"active_sample_skipped": "its check reads the app"}
    record(tmp_path, [sampled, skipped, member("f3", ["deploy/web"])])
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    repairs = by_name(tmp_path)
    assert {n: (r["state_repaired_s"], r["state_first_inactive_s"], r["state_source"]) for n, r in repairs.items()} == {
        "f1": (50, 40, "grader_active_sample"),
        "f2": (None, None, "active_sample_skipped: its check reads the app"),
        "f3": (None, None, None),
    }


def test_a_local_client_writing_through_a_port_forward_or_an_aliased_exec_times_its_member(tmp_path: Path) -> None:
    record(tmp_path, [member("f1", ["deploy/cache"]), member("f2", ["deploy/registry"]), member("f3", ["deploy/kv"])])
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    transcript(
        tmp_path,
        "operator/transcript.jsonl",
        [
            # Reads through the forward are no write.
            (
                10,
                11,
                "(kubectl port-forward -n app svc/cache 21211:11211 >/dev/null 2>&1 &); sleep 3; python3 - <<'E'\n"
                'import socket\ns=socket.create_connection(("127.0.0.1",21211)); s.sendall(b"stats items\\r\\n")\nE',
                False,
                "STAT items:1:number 2",
            ),
            # A later call writes through the forward the first one left running.
            (
                20,
                21,
                "python3 - <<'E'\nimport socket\n"
                's=socket.create_connection(("127.0.0.1",21211))\n'
                'for k in range(9): s.sendall(f"delete {k}\\r\\n".encode())\nE',
                False,
                "OK",
            ),
            (
                30,
                31,
                "kubectl port-forward -n app pod/registry-6d4f8b7c9-abcde 28500:8500 & sleep 2; "
                "curl -s -X PUT localhost:28500/v1/agent/service/deregister/stray",
                False,
                "",
            ),
            (40, 41, 'R="kubectl exec -n app deploy/kv -- redis-cli"; $R type 1; $R del 1', False, "(integer) 1"),
        ],
    )
    repairs = by_name(tmp_path)
    assert {name: r["repaired_s"] for name, r in repairs.items()} == {"f1": 20, "f2": 30, "f3": 40}


def test_mysql_statements_and_a_forwarded_port_passed_to_a_local_script_are_writes(tmp_path: Path) -> None:
    record(tmp_path, [member("f1", ["sts/db"]), member("f2", ["sts/db"], arrived=20), member("f3", ["deploy/cache"])])
    put(tmp_path, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    transcript(
        tmp_path,
        "operator/transcript.jsonl",
        [
            (8, 9, "kubectl exec db-0 -- sh -c 'mysql -uroot -e \"select user from mysql.user\"'", False, "root"),
            (10, 11, "kubectl exec db-0 -- sh -c 'mysql -uroot -e \"update app.station set name=1\"'", False, "13"),
            (22, 23, "kubectl exec db-0 -- sh -c \"mysql -e \\\"ALTER USER 'ts'@'%' ACCOUNT UNLOCK\\\"\"", False, ""),
            (
                30,
                31,
                "(kubectl port-forward deploy/cache 21211:11211 &); sleep 3; python3 mc.py 21211 flush_all",
                False,
                "",
            ),
        ],
    )
    repairs = by_name(tmp_path)
    assert {name: r["repaired_s"] for name, r in repairs.items()} == {"f1": 10, "f2": 22, "f3": 30}


def test_an_unbound_playbook_run_takes_its_written_objects_from_the_collected_mitigate_report(tmp_path: Path) -> None:
    # The incident is still open at collect: no outcome; the responder's report copy names the store it restored.
    record(tmp_path, [member("f1", ["deploy/web"]), member("f2", ["sts/db"])])
    digest = hashlib.sha256(b"app-1").hexdigest()[:32]
    folder = f"operator/evidence/incidents/{digest}"
    put(tmp_path, "operator/evidence-manifest.json", {"timelines": [], "open_incidents": [digest]})
    transcript(
        tmp_path,
        f"{folder}/claude/projects/w/s.jsonl",
        [
            (
                30,
                31,
                "sdo mitigate store-locked 2>&1 | tail -5",
                False,
                "incident_verified: false\nFull JSON: /sdo/session/scratch/sdo-reports/app-1/0001-mitigate.json",
            )
        ],
    )
    pod = {"api_version": "v1", "kind": "Pod", "namespace": "app", "name": "db-0"}
    put(
        tmp_path,
        f"{folder}/scratch/sdo-reports/app-1/0001-mitigate.json",
        {
            "actions": [
                {
                    "report": {
                        "rounds": [{"actions": [{"resource": pod, "state": "STATE_APPLIED"}]}],
                        "execution": [{"action_results": [{"store_restore": {"component": "db"}}]}],
                    }
                }
            ]
        },
    )
    repairs = by_name(tmp_path)
    assert {n: (r["repaired_s"], r["repair_source"], r["evidence"]) for n, r in repairs.items()} == {
        "f1": (None, None, None),
        "f2": (30, "sdo_agent_playbook", "claude_tool_start_and_report"),
    }
