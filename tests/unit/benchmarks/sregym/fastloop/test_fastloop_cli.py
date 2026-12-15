from __future__ import annotations

import argparse
import json
from datetime import datetime, timedelta, timezone
from pathlib import Path
from types import SimpleNamespace
from typing import Any

import httpx
import pytest

from benchmarks.sregym.adapter.deployment_source import raw_source
from benchmarks.sregym.fastloop.baseline_recovery import load_application_baseline
from benchmarks.sregym.fastloop.cli import (
    build_parser,
    format_incidents,
    format_summary,
    main,
    resolve_node_limits,
)
from benchmarks.sregym.fastloop.environment import FastloopEnvironment
from benchmarks.sregym.fastloop.host_limits import DEFAULT_MEMORY_LIMIT
from benchmarks.sregym.fastloop.records import IncidentRecord, OracleVerdict, append_record
from benchmarks.sregym.fastloop.stream import load_stream, load_stream_config
from tests.unit.benchmarks.sregym.fastloop.accepted_source_fixture import commit_accepted_source

T0 = datetime(2026, 9, 27, 12, 0, 0, tzinfo=timezone.utc)


def _record(index: int, agent: str) -> IncidentRecord:
    return IncidentRecord(
        run_id=f"run-{agent}",
        index=index,
        agent=agent,
        problem_id="missing_configmap_hotel_reservation",
        model="gpt-6-luna",
        injection={"state": "injected", "started_at": T0, "finished_at": T0 + timedelta(seconds=6)},
        detected_at=T0 + timedelta(seconds=9) if agent == "sdo" else None,
        mitigation_applied_at=T0 + timedelta(seconds=45),
        oracle=OracleVerdict(kind="sregym-mitigation-oracle", success=True),
        incident_wall_seconds=150.0,
        warm_path=True if agent == "sdo" else None,
    )


def test_summary_reads_every_incidents_file_under_a_run_dir(tmp_path: Path, capsys: pytest.CaptureFixture[str]) -> None:
    append_record(tmp_path / "results" / "a" / "incidents.jsonl", _record(0, "sdo"))
    append_record(tmp_path / "results" / "a" / "incidents.jsonl", _record(1, "sdo"))
    append_record(tmp_path / "results" / "b" / "incidents.jsonl", _record(0, "codex"))

    assert main(["summary", str(tmp_path)]) == 0

    output = capsys.readouterr().out
    assert "run-sdo" in output
    assert "run-codex" in output
    assert "inj->det_s" in output
    assert "9.0" in output


def test_summary_of_nothing_fails(tmp_path: Path) -> None:
    assert main(["summary", str(tmp_path)]) == 1


def test_tables_have_one_row_per_incident_and_per_agent() -> None:
    records = [_record(0, "sdo"), _record(1, "sdo"), _record(0, "codex")]

    assert len(format_incidents(records).splitlines()) == 4
    assert len(format_summary(records).splitlines()) == 3


def test_run_requires_an_environment_from_up(tmp_path: Path) -> None:
    with pytest.raises(FileNotFoundError, match="fastloop up"):
        FastloopEnvironment.load(tmp_path)


def test_environment_round_trips_all_paths_through_saved_file(tmp_path: Path) -> None:
    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="kind-test",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel",
        application="hotel",
        workspace=tmp_path / "workspace",
        sregym_dir=tmp_path / "sregym",
        private_tmp=tmp_path / "private",
    )

    environment.save()

    assert FastloopEnvironment.load(tmp_path) == environment


@pytest.mark.parametrize("attach_only", [False, True])
def test_up_persists_a_dns_application_name_and_loads_legacy_display_names(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, attach_only: bool
) -> None:
    from benchmarks.sregym.fastloop import cli, lane_installability
    from benchmarks.sregym.fastloop.lane_installability import LaneTopology

    monkeypatch.setattr(cli, "up_preflight", lambda _args: None)
    (tmp_path / "application_workspace").mkdir()
    fenced_config = tmp_path / "existing.kubeconfig"
    fenced_config.write_text("existing lane")
    monkeypatch.setenv("KUBECONFIG", str(fenced_config))

    class Worker:
        def __init__(self, *_args: object, **kwargs: Any) -> None:
            # Kubernetes caches KUBECONFIG at import time, before the cluster op.
            assert kwargs["env"]["KUBECONFIG"] == str(
                fenced_config if attach_only else tmp_path / "kubeconfigs/worker_0.kubeconfig"
            )

        def __enter__(self) -> Worker:
            return self

        def __exit__(self, *_args: object) -> None:
            pass

        def request(self, op: str, **_kwargs: object) -> dict[str, object]:
            if op in {"cluster", "attach_existing"}:
                assert op == ("attach_existing" if attach_only else "cluster")
                return {"kubeconfig": str(fenced_config if attach_only else tmp_path / "worker.kubeconfig")}
            if op == "deploy":
                (tmp_path / "cluster_baseline_state.json").write_text('{"namespaces": ["observe"]}', encoding="utf-8")
                return {"deployed": True}
            assert op == "app_info"
            return {"app_name": "Hotel Reservation", "namespace": "hotel-reservation", "descriptions": "hotel"}

    monkeypatch.setattr(cli, "SregymWorker", Worker)
    monkeypatch.setattr(cli, "application_namespaces", lambda *_args: ("hotel-reservation",))

    class Cluster:
        def __init__(self, _kubeconfig: Path) -> None:
            pass

        def list_objects(self, namespace: str) -> list[dict[str, Any]]:
            return [{"kind": "Deployment", "metadata": {"name": "mongo", "namespace": namespace}, "spec": {}}]

    monkeypatch.setattr(cli, "KubectlApplicationCluster", Cluster)
    # Topology capture has its own contract tests; here it must not spawn kubectl against a synthetic kubeconfig.
    monkeypatch.setattr(lane_installability, "capture_topology", lambda *_args, **_kwargs: LaneTopology())
    extra = ["--reuse-cluster-only"] if attach_only else []
    assert main(["up", "--no-dev-mount", "--run-dir", str(tmp_path), "--builder", "", "--no-sandbox", *extra]) == 0
    assert FastloopEnvironment.load(tmp_path).application == "hotel-reservation"
    baseline = load_application_baseline(tmp_path / "cluster_baseline_state.json", "hotel-reservation")
    assert baseline is not None
    assert baseline[0].objects[0]["metadata"]["name"] == "mongo"

    path = tmp_path / "fastloop.json"
    old = json.loads(path.read_text(encoding="utf-8"))
    old["application"] = "Hotel Reservation"
    path.write_text(json.dumps(old), encoding="utf-8")
    assert FastloopEnvironment.load(tmp_path).application == "hotel-reservation"


def test_parser_defaults_match_the_benchmark_configuration() -> None:
    args = build_parser().parse_args(["run", "--run-dir", "x", "--agent", "sdo"])

    assert (args.model, args.provider, args.incidents) == ("gpt-6-luna", "codex", 1)
    # Operator knobs left unset take the configured value (docs/config.md), not a fastloop default.
    assert (args.reasoning_effort, args.lifecycle_timeout) == (None, None)
    assert args.replay == "on"
    assert build_parser().parse_args(["run", "--run-dir", "x", "--agent", "sdo", "--replay", "off"]).replay == "off"
    up = build_parser().parse_args(["up", "--run-dir", "x"])
    resolve_node_limits(up)
    assert (up.cpu_limit, up.lane_cpus, up.memory_limit) == (None, "6", DEFAULT_MEMORY_LIMIT)
    assert up.cluster_prefix == "fastloop-w"
    assert up.no_sandbox is False
    assert up.kind_worker_nodes == 1


def test_end_of_row_recovery_makes_every_arm_recover_at_its_row_end() -> None:
    """An SDO row that wiped at start used to defer its recovery to the next row; the flag makes it pay it."""
    from benchmarks.sregym.fastloop.cli import row_start_tier2

    parser = build_parser()
    base = ["run", "--run-dir", "d", "--agent", "sdo"]
    default = parser.parse_args(base)
    assert default.end_of_row_recovery is False
    assert row_start_tier2(default, wiped_at_start=True, incidents=1) is True
    ending = parser.parse_args([*base, "--end-of-row-recovery"])
    assert row_start_tier2(ending, wiped_at_start=True, incidents=1) is False
    assert row_start_tier2(ending, wiped_at_start=False, incidents=1) is False  # vanilla never wiped, always recovers
    assert row_start_tier2(default, wiped_at_start=True, incidents=3) is False  # multi-incident streams recover


def test_run_checks_sdo_credentials_before_worker_setup(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    from benchmarks.sregym.fastloop import cli

    FastloopEnvironment(
        run_dir=tmp_path,
        cluster="kind-test",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel",
        application="hotel",
        workspace=tmp_path / "workspace",
        sregym_dir=tmp_path / "sregym",
        private_tmp=tmp_path / "private",
    ).save()
    checked: list[list[str]] = []

    def missing_secret(args: list[str], **_kwargs: object) -> SimpleNamespace:
        checked.append(args)
        return SimpleNamespace(
            returncode=1, stderr='Error from server (NotFound): secrets "sdo-agent-credentials" not found'
        )

    from benchmarks.sregym.fastloop import fault_tracker

    # Injector admission precedes credential preflight; this test isolates the
    # credential contract from external harness discovery.
    monkeypatch.setattr(fault_tracker, "describe_sregym_problems", lambda *_a, **_kw: {})
    monkeypatch.setattr(cli, "kubectl", missing_secret)
    monkeypatch.setattr(cli, "_worker", lambda _environment: pytest.fail("worker started before credential preflight"))

    with pytest.raises(SystemExit, match="credentials Secret.*sdo-agent-credentials.*missing"):
        main(["run", "--run-dir", str(tmp_path), "--agent", "sdo", "--allow-no-evidence-sink"])

    assert checked == [["get", "secret", "sdo-agent-credentials", "-o", "name"]]


def test_detection_timeout_reaches_single_and_composite_sdo_stages(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    from benchmarks.sregym.fastloop import cli, composite

    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="fastloop-w0",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel-reservation",
        application="hotel-reservation",
        workspace=tmp_path / "workspace",
        sregym_dir=tmp_path / "sregym",
        private_tmp=None,
    )
    monkeypatch.setattr(cli, "_cluster_ops", lambda *_args: object())
    monkeypatch.setattr(composite, "reader_for", lambda *_args: lambda *_read: None)
    default = build_parser().parse_args(["run", "--run-dir", str(tmp_path), "--agent", "sdo"])
    selected = build_parser().parse_args(
        ["run", "--run-dir", str(tmp_path), "--agent", "sdo", "--detection-timeout", "12"]
    )

    assert (
        cli._sdo_agent(default, environment, tmp_path).stage_inputs("stage", tmp_path, "fp").detection_timeout_seconds
        is None
    )
    for composite_mode in (False, True):
        agent = cli._sdo_agent(selected, environment, tmp_path, composite=composite_mode)
        assert agent.stage_inputs("stage", tmp_path, "fp").detection_timeout_seconds == 12


def test_default_response_budget_reaches_fastloop_runtime(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    from benchmarks.sregym.fastloop import cli

    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="fastloop-w0",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel-reservation",
        application="hotel-reservation",
        workspace=tmp_path / "workspace",
        sregym_dir=tmp_path / "sregym",
        private_tmp=None,
    )
    monkeypatch.setattr(cli, "_cluster_ops", lambda *_args: object())
    args = build_parser().parse_args(
        [
            "run",
            "--run-dir",
            str(tmp_path),
            "--agent",
            "sdo",
        ]
    )
    agent = cli._sdo_agent(args, environment, tmp_path)
    runtime_config = agent.stage_inputs("stage", tmp_path, "fp").runtime_config
    # Unset knobs are decided by the benchmark profile and the production defaults, not by fastloop.
    assert runtime_config.max_response_loops is None
    assert runtime_config.repair_policy is None
    assert runtime_config.lifecycle_timeout_seconds is None
    assert runtime_config.config_files == ()


def test_fastloop_config_files_follow_the_benchmark_profile(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    from benchmarks.sdobench.config import BENCH_PROFILE
    from benchmarks.sregym.adapter import native_install_config
    from benchmarks.sregym.fastloop import cli

    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="fastloop-w0",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel-reservation",
        application="hotel-reservation",
        workspace=tmp_path / "workspace",
        sregym_dir=tmp_path / "sregym",
        private_tmp=None,
    )
    monkeypatch.setenv("KUBECONFIG", str(tmp_path / "kubeconfig"))
    monkeypatch.delenv("SREGYM_BASE_KUBECONFIG", raising=False)
    args = build_parser().parse_args(
        ["run", "--run-dir", str(tmp_path), "--agent", "sdo", "--config", str(tmp_path / "lane.yaml")]
    )
    args.reasoning_effort = "high"
    native = native_install_config(cli._runtime_config(args, environment, tmp_path))
    assert native.config_files == (BENCH_PROFILE, tmp_path / "lane.yaml")
    assert native.environment()["SDO_AGENT_EFFORT"] == "high"


def test_sdo_repair_policy_is_configured_unless_selected(tmp_path: Path) -> None:
    args = build_parser().parse_args(["run", "--run-dir", str(tmp_path), "--agent", "sdo"])
    assert args.repair_policy is None
    selected = build_parser().parse_args(
        [
            "run",
            "--run-dir",
            str(tmp_path),
            "--agent",
            "sdo",
            "--repair-policy",
            "commit",
        ]
    )
    assert selected.repair_policy == "commit"


def test_sdo_accepts_scripts_registration_override(tmp_path: Path) -> None:
    registrations = tmp_path / "registrations"
    registrations.mkdir()
    args = build_parser().parse_args(
        ["run", "--run-dir", str(tmp_path), "--agent", "sdo", "--agent-registrations", str(registrations)]
    )
    assert args.agent_registrations == registrations


def test_up_builds_the_same_one_worker_kind_lane_as_the_experiments(tmp_path: Path) -> None:
    from benchmarks.sregym.fastloop.cli import up_worker_environment

    args = build_parser().parse_args(
        ["up", "--run-dir", str(tmp_path), "--cluster-prefix", "assure-s", "--worker-id", "1"]
    )
    environment = up_worker_environment(args, workspace=tmp_path / "workspace")

    assert environment["SREGYM_KIND_CLUSTER_NAME"] == "assure-s1"
    assert environment["SREGYM_KIND_WORKER_NODES"] == "1"
    assert environment["SREGYM_APP_SOURCE_DIR"] == str(tmp_path / "workspace")
    assert environment["SREGYM_KIND_REQUIRE_NETWORK_POLICY"] == "1"


def test_dev_kind_config_mounts_the_worktree_on_every_node(tmp_path: Path) -> None:
    import yaml

    from benchmarks.sregym.fastloop.dev import write_kind_config

    source = tmp_path / "kind.yaml"
    source.write_text("kind: Cluster\nnodes:\n  - role: control-plane\n  - role: worker\n", encoding="utf-8")
    worktree = tmp_path / "worktree"
    worktree.mkdir()
    result = write_kind_config(source, tmp_path / "dev.yaml", worktree)

    nodes = yaml.safe_load(result.read_text(encoding="utf-8"))["nodes"]
    assert all(node["extraMounts"] == [{"hostPath": str(worktree), "containerPath": "/opt/sdo-dev"}] for node in nodes)


def test_dev_kind_config_mounts_the_evidence_root_on_every_node(tmp_path: Path) -> None:
    import yaml

    from benchmarks.sregym.fastloop.dev import EVIDENCE_NODE_ROOT, prepare_evidence_root, write_kind_config

    source = tmp_path / "kind.yaml"
    source.write_text("kind: Cluster\nnodes:\n  - role: control-plane\n  - role: worker\n", encoding="utf-8")
    worktree = tmp_path / "worktree"
    worktree.mkdir()
    evidence = prepare_evidence_root(tmp_path / "evidence")
    assert evidence.stat().st_mode & 0o777 == 0o777
    result = write_kind_config(source, tmp_path / "dev.yaml", worktree, evidence_root=evidence)

    nodes = yaml.safe_load(result.read_text(encoding="utf-8"))["nodes"]
    assert all(
        {"hostPath": str(evidence), "containerPath": EVIDENCE_NODE_ROOT} in node["extraMounts"] for node in nodes
    )


def test_up_cache_requires_every_node_to_have_the_requested_image_digests(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    from benchmarks.sregym.fastloop import cli
    from benchmarks.sregym.fastloop.environment import Images

    calls: list[list[str]] = []

    def run(argv: list[str], **_kwargs: object) -> object:
        calls.append(argv)
        value = "node-a\nnode-b\n" if argv[:3] == ["kind", "get", "nodes"] else "sha256:one\n"
        if argv[:3] == ["docker", "exec", "node-b"]:
            value = '{"status":{"id":"sha256:other"}}'
        elif argv[:2] == ["docker", "exec"]:
            value = '{"status":{"id":"sha256:one"}}'
        return type("Result", (), {"returncode": 0, "stdout": value})()

    monkeypatch.setattr(cli.subprocess, "run", run)
    images = Images(controller="controller:pbprog", responder="responder:pbprog")

    assert cli.node_images_match("fastloop-w0", images) is False
    assert any(call[:3] == ["docker", "exec", "node-b"] for call in calls)


def test_up_rejects_a_negative_worker_count(tmp_path: Path) -> None:
    with pytest.raises(SystemExit, match="kind-worker-nodes"):
        main(["up", "--run-dir", str(tmp_path), "--kind-worker-nodes", "-1"])


def test_stream_accepts_ordered_single_and_composed_incidents(tmp_path: Path) -> None:
    stream = tmp_path / "stream.json"
    stream.write_text('["single", ["target-port", "incorrect-image"]]', encoding="utf-8")

    assert load_stream(stream) == (("single",), ("target-port", "incorrect-image"))


def test_stream_config_sets_grading_mode_and_cli_can_override(tmp_path: Path) -> None:
    stream = tmp_path / "stream.json"
    stream.write_text(
        '{"diagnosis_grading":"deferred","judge_model_id":"codex-gpt-6-luna","incidents":["one",["two","three"]]}',
        encoding="utf-8",
    )

    config = load_stream_config(stream)
    assert config.incidents == (("one",), ("two", "three"))
    assert config.diagnosis_grading == "deferred"
    args = build_parser().parse_args(["run", "--run-dir", "x", "--agent", "sdo", "--diagnosis-grading", "inline"])
    assert args.diagnosis_grading == "inline"
    assert build_parser().parse_args(["run", "--run-dir", "x", "--agent", "sdo"]).diagnosis_grading is None


def test_stream_config_rejects_unknown_grading_mode(tmp_path: Path) -> None:
    stream = tmp_path / "stream.json"
    stream.write_text('{"diagnosis_grading":"later","incidents":["one"]}', encoding="utf-8")
    with pytest.raises(ValueError, match="diagnosis_grading"):
        load_stream_config(stream)


def test_playbook_experiment_streams_defer_diagnosis_grading() -> None:
    root = Path(__file__).resolve().parents[5]
    for name in ("pbprog_smoke.json", "pbprog_explicit.json"):
        config = load_stream_config(root / "tests" / "fixtures" / "sregym" / "fastloop" / name)
        assert config.diagnosis_grading == "deferred"
        assert config.judge_model_id == "codex-gpt-6-luna"


def test_mf_stream_launches_with_both_component_probes(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    from benchmarks.sregym.fastloop import cli

    root = Path(__file__).resolve().parents[5]
    stream = root / "tests" / "fixtures" / "sregym" / "fastloop" / "pbprog_smoke.json"
    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="fastloop-w0",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel-reservation",
        application="Hotel Reservation",
        workspace=tmp_path / "workspace",
        sregym_dir=root / "third_party" / "sregym",
        private_tmp=None,
    )
    monkeypatch.setattr(FastloopEnvironment, "load", lambda _path: environment)

    # A legacy capture must carry its recovered reference closure into every
    # subsequent driver's cleanup, rather than deleting the restored account.
    from benchmarks.sregym.fastloop.baseline_recovery import ApplicationBaseline, save_application_baseline

    workload = {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "metadata": {"name": "reservation", "namespace": environment.namespace},
        "spec": {"template": {"spec": {"serviceAccountName": "reservation-reader"}}},
    }
    account = {
        "apiVersion": "v1",
        "kind": "ServiceAccount",
        "metadata": {"name": "reservation-reader", "namespace": environment.namespace},
    }
    environment.baseline_path.write_text("{}")
    save_application_baseline(environment.baseline_path, (ApplicationBaseline(environment.namespace, [workload]),))
    commit_accepted_source(environment.workspace, [account], namespace=environment.namespace, kustomize_root=True)
    rehearsed: list[str] = []

    class Worker:
        def __enter__(self) -> Worker:
            return self

        def __exit__(self, *_args: object) -> None:
            pass

        def request(self, op: str, **kwargs: object) -> dict[str, object]:
            if op == "rehearse_oracles":
                rehearsed.append(str(kwargs["problem_id"]))
                return {"success": True, "details": {"oracle_invalid": 1}}
            assert op == "deploy"
            return {}

    captured: dict[str, object] = {}

    def agent(*_args: object, **kwargs: object) -> object:
        captured.update(kwargs)
        return object()

    monkeypatch.setattr(cli, "_worker", lambda _env: Worker())
    monkeypatch.setattr(cli, "kubectl", lambda *_args, **_kwargs: SimpleNamespace(returncode=0))

    def driver(*_args, **kwargs):
        captured["driver_baseline"] = kwargs["baseline"]
        return object()

    monkeypatch.setattr(cli, "SregymFaultDriver", driver)
    monkeypatch.setattr(cli, "_sdo_agent", agent)
    monkeypatch.setattr(cli, "run_incidents", lambda *_args, **_kwargs: [])
    from benchmarks.sregym.fastloop.fault_tracker import FaultSpec
    from benchmarks.sregym.faults.description import ProblemDescription

    monkeypatch.setattr(
        "benchmarks.sregym.fastloop.fault_tracker.describe_sregym_problems",
        lambda ids, **_kwargs: {
            problem_id: ProblemDescription(
                problem_id=problem_id,
                composite=True,
                faults=(
                    FaultSpec("target_port", "reservation"),
                    FaultSpec("incorrect_image", "rate", declared_index=1),
                ),
                injection_order=(0, 1),
            )
            for problem_id in ids
        },
    )

    assert (
        main(
            [
                "run",
                "--run-dir",
                str(tmp_path),
                "--agent",
                "sdo",
                "--allow-no-evidence-sink",
                "--stream",
                str(stream),
                "--diagnosis-grading",
                "off",
            ]
        )
        == 1
    )
    assert rehearsed == list(dict.fromkeys(problem for ids in load_stream(stream) for problem in ids))
    assert captured["composite"] is True
    faults = captured["stream_faults"]
    assert {key: len(value) for key, value in faults.items()} == {
        "mf__hotel_reservation__n2__s1773744812__v_": 2,
        "mf__hotel_reservation__n2__s1085951852__v_": 2,
    }

    assert any(
        value["kind"] == "ServiceAccount" and value["metadata"]["name"] == "reservation-reader"
        for baseline in captured["driver_baseline"]
        for value in baseline.objects
    )


@pytest.mark.parametrize("content", ["[]", "[[]]", '["a", ["a", "a"]]', "[4]"])
def test_stream_rejects_invalid_incidents(tmp_path: Path, content: str) -> None:
    stream = tmp_path / "stream.json"
    stream.write_text(content, encoding="utf-8")

    with pytest.raises(ValueError, match="stream"):
        load_stream(stream)


class _StopAtProxy(Exception):
    pass


def test_codex_run_hands_the_worker_an_agent_kubeconfig_path_it_can_write(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    from benchmarks.sregym.fastloop import cli

    codex_home = tmp_path / "codex-home"
    codex_home.mkdir()
    (codex_home / "auth.json").write_text("{}", encoding="utf-8")
    monkeypatch.setenv("CODEX_HOME", str(codex_home))
    requested: list[Path] = []

    class Worker:
        def request(self, op: str, **args: object) -> dict[str, object]:
            assert op == "proxy"
            requested.append(Path(str(args["kubeconfig"])))
            raise _StopAtProxy

    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="fastloop-w0",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel-reservation",
        application="Hotel Reservation",
        workspace=tmp_path / "workspace",
        sregym_dir=tmp_path / "sregym",
        private_tmp=None,
    )
    args = build_parser().parse_args(["run", "--run-dir", str(tmp_path), "--agent", "codex"])
    results_dir = tmp_path / "results" / "fresh-run"

    with pytest.raises(_StopAtProxy):
        cli._run_codex(args, environment, results_dir, Worker(), None, None)  # type: ignore[arg-type]

    assert requested == [results_dir / "agent.kubeconfig"]
    assert results_dir.is_dir()


@pytest.mark.parametrize("stream_name", ["pbprog_repeat.json", "pbprog_compose.json"])
def test_codex_prompt_and_oracle_cover_every_playbook_stream_incident(
    stream_name: str, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    from benchmarks.sregym.fastloop import cli, codex_agent, composite
    from benchmarks.sregym.fastloop.fault_driver import SregymFaultDriver
    from benchmarks.sregym.fastloop.fault_tracker import FaultSpec
    from benchmarks.sregym.fastloop.loop import LoopConfig

    root = Path(__file__).resolve().parents[5]
    incidents = load_stream(root / "tests" / "fixtures" / "sregym" / "fastloop" / stream_name)
    registered = {problem for ids in incidents for problem in ids}
    auth_home = tmp_path / "codex-home"
    auth_home.mkdir()
    (auth_home / "auth.json").write_text("{}", encoding="utf-8")
    monkeypatch.setenv("CODEX_HOME", str(auth_home))

    class Worker:
        def __init__(self) -> None:
            self.prompts: list[str] = []
            self.injected: list[str] = []
            self.oracles: list[tuple[tuple[str, ...], int | None, bool]] = []
            self.recoveries: list[tuple[str, ...]] = []
            self.recovered = False

        def request(self, op: str, **args: Any) -> dict[str, Any]:
            if op == "proxy":
                return {"kubeconfig": args["kubeconfig"]}
            if op == "codex_prompt":
                problem_id = args["problem_id"]
                if problem_id not in registered:
                    raise ValueError(f"Problem ID {problem_id} not found in registry")
                self.prompts.append(problem_id)
                return {
                    "prompt": "You are an SRE agent tasked with diagnosing and fixing issues in a Kubernetes "
                    "application.\nApplication: Hotel Reservation\nNamespace: hotel-reservation\n"
                    "Investigate the incident.\nThe submission endpoint is: " + args["api_base"] + "/submit\n"
                }
            if op == "inject":
                if not args.get("compose"):
                    self.injected = []
                    self.recovered = False
                self.injected.append(args["problem_id"])
                return {"started_at": 1790000000.0, "finished_at": 1790000001.0, "fault": len(self.injected) - 1}
            if op == "oracle":
                self.oracles.append((tuple(self.injected), args.get("fault"), self.recovered))
                return {"kind": "sregym-mitigation-oracle", "success": True}
            if op == "recover":
                self.recoveries.append(tuple(self.injected))
                self.recovered = True
                return {"seconds": 0.0}
            if op == "health":
                return {"healthy": True}
            raise AssertionError(op)

    def run_codex(command: list[str], **kwargs: Any) -> SimpleNamespace:
        prompt = command[-1]
        endpoint = prompt.split("The submission endpoint is: ", 1)[1].splitlines()[0]
        httpx.post(endpoint, json={"solution": "application incident"})
        httpx.post(endpoint, json={"solution": ""})
        kwargs["stdout"].write('{"type":"turn.completed","usage":{"input_tokens":1}}\n')
        return SimpleNamespace(returncode=0)

    monkeypatch.setattr(codex_agent.subprocess, "run", run_codex)
    monkeypatch.setattr(composite, "reader_for", lambda *_args, **_kwargs: lambda *_read: None)
    worker = Worker()
    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="fastloop-w0",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel-reservation",
        application="Hotel Reservation",
        workspace=tmp_path / "workspace",
        sregym_dir=root / "third_party" / "sregym",
        private_tmp=None,
    )
    args = build_parser().parse_args(["run", "--run-dir", str(tmp_path), "--agent", "codex"])
    config = LoopConfig(
        run_id="codex-test",
        problems=tuple(ids[0] for ids in incidents),
        incidents=len(incidents),
        results_path=tmp_path / "results" / "incidents.jsonl",
        stream=incidents,
    )
    tracked = {
        "+".join(ids): tuple(FaultSpec("incorrect_image", f"component-{index}") for index in range(len(ids)))
        for ids in incidents
        if len(ids) > 1
    }
    driver = SregymFaultDriver(worker, namespace=environment.namespace)

    records = cli._run_codex(args, environment, tmp_path / "results", worker, driver, config, stream_faults=tracked)

    assert len(records) == len(incidents)
    assert all(record.error is None and record.oracle and record.oracle.success for record in records)
    assert worker.prompts == [ids[0] for ids in incidents]
    assert worker.recoveries == list(incidents)
    for index, ids in enumerate(incidents):
        prompt = (tmp_path / "results" / f"{index:03d}_{'+'.join(ids)}" / "prompt.txt").read_text(encoding="utf-8")
        assert "Application: Hotel Reservation" in prompt
        assert all(problem not in prompt for problem in ids)
        expected_faults = [None]  # official aggregate oracle, including nested composites
        assert [
            fault for injected, fault, recovered in worker.oracles if injected == ids and not recovered
        ] == expected_faults
        assert [
            fault for injected, fault, recovered in worker.oracles if injected == ids and recovered
        ] == expected_faults


def test_sdo_agent_selects_the_applications_deployed_manifests(tmp_path: Path) -> None:
    from benchmarks.sregym.fastloop import cli

    workspace = tmp_path / "workspace"
    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="kind-test",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="astronomy-shop",
        application="opentelemetry-demo-astronomy-shop",
        workspace=workspace,
        sregym_dir=tmp_path / "sregym",
        private_tmp=tmp_path / "private",
    )
    args = build_parser().parse_args(["run", "--run-dir", str(tmp_path), "--agent", "sdo"])
    agent = cli._sdo_agent(args, environment, tmp_path / "results")
    assert agent.stage_inputs("stage", tmp_path, "fp").runtime_config.deployment_source == raw_source(
        ("kubernetes/astronomy-shop.yaml",)
    )


def test_toy_agent_keeps_detection_running_and_checks_activation_continuity(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    from benchmarks.sregym.fastloop import cli, sdo_agent

    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="test",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="toy",
        application="toy",
        workspace=tmp_path / "workspace",
        sregym_dir=tmp_path / "sregym",
        app="toy",
        private_tmp=None,
    )
    args = cli.build_parser().parse_args(["run", "--run-dir", str(tmp_path), "--agent", "sdo", "--timeout", "300"])
    monkeypatch.setattr(sdo_agent, "SdoPersistentAgent", lambda settings, **kwargs: (settings, kwargs))
    settings, kwargs = cli._sdo_agent(args, environment, tmp_path / "results")
    assert settings.verification_timeout_seconds == 600
    assert kwargs["keep_running"]
    assert kwargs["check_continuity"]


def test_native_install_runs_without_a_selective_reset_because_the_row_start_wipe_owns_it(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    from benchmarks.sregym import adapter
    from benchmarks.sregym.adapter import native_operator
    from benchmarks.sregym.fastloop import cli, sdo_agent
    from tests.unit.benchmarks.sregym.fastloop.test_fastloop_sdo_agent import FakeOps, _clock, _inject

    environment = FastloopEnvironment(
        run_dir=tmp_path,
        cluster="test",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel-reservation",
        application="hotel-reservation",
        workspace=tmp_path / "workspace",
        sregym_dir=tmp_path / "sregym",
        private_tmp=None,
    )
    ops = FakeOps()
    calls: list[str] = []
    monkeypatch.setattr(cli, "_cluster_ops", lambda *_args: ops)
    # Setup-usage capture has its own tests; here it must not spawn kubectl against a synthetic kubeconfig.
    monkeypatch.setattr(sdo_agent.SdoPersistentAgent, "_worker_configmaps", lambda _self: [])

    real_execute = native_operator.execute_operator

    def execute(command: str, args: list[str], **_kwargs: Any) -> str:
        if command not in {"stop", "reset-control-state"}:
            return real_execute(command, args, **_kwargs)
        assert args[args.index("--control-namespace") + 1] == "hotel-reservation-sdo"
        assert args[args.index("--kubeconfig") + 1] == str(environment.kubeconfig)
        calls.append(command)
        return json.dumps(
            {"removed": [], "leftovers": []}
            if command == "stop"
            else {"control_namespace": "hotel-reservation-sdo", "deleted": ["sdo-namespace-onboarding"]}
        )

    def install(config: Any, *_args: Any) -> None:
        calls.append("install")
        ops.install(config)

    monkeypatch.setattr(native_operator, "execute_operator", execute)
    monkeypatch.setattr(adapter, "launch_native_lifecycle", install)
    from benchmarks.sregym.adapter.driver import DeployedLifecycle, DeployedLifecycleContext

    monkeypatch.setattr(
        adapter,
        "deployed_lifecycle",
        lambda _namespace: DeployedLifecycle(
            context=DeployedLifecycleContext(health_objective="objective", active_resources=[]),
            fingerprint="test-topology",
        ),
    )
    args = build_parser().parse_args(["run", "--run-dir", str(tmp_path), "--agent", "sdo", "--no-checkpoints"])
    for fresh in range(2):
        if fresh:
            environment.state_path.unlink()
        agent = cli._sdo_agent(args, environment, tmp_path / "results")
        agent._clock = _clock()
        agent.learn(agent.resolve(0, "p", _inject))
        assert calls == ["install"] * (fresh + 1)
        # A new CLI invocation and the warm reset/reinstall path retain memory.
        state = adapter.PersistentState.load(environment.state_path)
        record = state.controllers[environment.namespace]
        record.controller_pod_uid = ""
        record.controller_pod_name = ""
        state.save(environment.state_path)
        ops.delete_controller("hotel-reservation-sdo")
        ops.namespace_exists = lambda _namespace: True
        warm = cli._sdo_agent(args, environment, tmp_path / "results")
        warm._clock = _clock()
        warm.learn(warm.resolve(1, "p", _inject))
        assert calls == ["install"] * (fresh + 1)


def test_gitlab_lane_defaults_to_a_node_sized_for_gitlab() -> None:
    gitlab = build_parser().parse_args(["up", "--run-dir", "x", "--app", "gitlab"])
    resolve_node_limits(gitlab)
    assert (gitlab.cpu_limit, gitlab.memory_limit) == ("8", "20g")
    explicit = build_parser().parse_args(["up", "--run-dir", "x", "--app", "gitlab", "--cpu-limit", "5"])
    resolve_node_limits(explicit)
    assert (explicit.cpu_limit, explicit.memory_limit) == ("5", "20g")


class _ProbeWorker:
    """Fails the traffic probe until the application is recreated (when it can recover)."""

    def __init__(self, healthy_after_recreate: bool) -> None:
        self.recreated = False
        self.healthy_after_recreate = healthy_after_recreate

    def request(self, op: str, **_kwargs: object) -> dict[str, object]:
        assert op == "rehearse_oracles"
        ok = self.recreated and self.healthy_after_recreate
        return {"success": ok, "details": {"traffic_ok": ok}}


def _repair_env(tmp_path: Path) -> FastloopEnvironment:
    return FastloopEnvironment(
        run_dir=tmp_path,
        cluster="c",
        kubeconfig=tmp_path / "kubeconfig",
        namespace="hotel-reservation",
        application="Hotel Reservation",
        workspace=tmp_path / "workspace",
        sregym_dir=tmp_path,
        private_tmp=None,
    )


def test_failing_traffic_probe_recreates_application_and_records_repair(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    from benchmarks.sregym.fastloop import cli

    worker = _ProbeWorker(healthy_after_recreate=True)
    reasons: list[str] = []

    def recreate(_env, w, reason, *_args, **_kwargs):
        reasons.append(reason.trigger.value)
        w.recreated = True

    monkeypatch.setattr(cli, "recreate_application", recreate)
    repair = cli.ApplicationRepair()
    for index in range(2):
        cli.rehearse_with_repair(_repair_env(tmp_path), worker, tmp_path, f"p{index}", index, repair, revision=None)
    assert reasons == ["traffic_probe_failed"]
    record = json.loads((tmp_path / "setup-repair.json").read_text())
    assert (record["recreated"], record["healthy_after"], record["problem_id"]) == (True, True, "p0")
    assert json.loads((tmp_path / "oracle-rehearsals" / "000.json").read_text())["verdict"]["success"] is True


def test_still_failing_after_recreate_rejects_row(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    from benchmarks.sregym.fastloop import cli

    worker = _ProbeWorker(healthy_after_recreate=False)
    monkeypatch.setattr(cli, "recreate_application", lambda _e, w, *_a, **_k: setattr(w, "recreated", True))
    with pytest.raises(ValueError, match="no-fault rehearsal has unhealthy"):
        cli.rehearse_with_repair(
            _repair_env(tmp_path), worker, tmp_path, "p", 0, cli.ApplicationRepair(), revision=None
        )
    assert json.loads((tmp_path / "setup-repair.json").read_text())["healthy_after"] is False


def test_healthy_application_is_not_recreated(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    from benchmarks.sregym.fastloop import cli

    worker = _ProbeWorker(healthy_after_recreate=True)
    worker.recreated = True
    monkeypatch.setattr(cli, "recreate_application", lambda *_a, **_k: pytest.fail("recreated a healthy app"))
    cli.rehearse_with_repair(_repair_env(tmp_path), worker, tmp_path, "p", 0, cli.ApplicationRepair(), revision=None)
    assert not (tmp_path / "setup-repair.json").exists()


def test_rejected_rehearsal_names_its_cause(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    from benchmarks.sregym.fastloop import cli

    class Worker:
        def request(self, *_a, **_k):
            rejection = {"cause": "pod_health_gate_failed", "named": ["pod grafana is not Ready"]}
            return {"success": False, "details": {"rejection": rejection}}

    monkeypatch.setattr(cli, "recreate_application", lambda *_a, **_k: None)
    with pytest.raises(ValueError, match=r"pod_health_gate_failed: pod grafana is not Ready"):
        cli.rehearse_with_repair(
            _repair_env(tmp_path), Worker(), tmp_path, "p", 0, cli.ApplicationRepair(), revision=None
        )


def test_a_warm_lane_row_pays_its_recovery_in_the_row_because_no_wipe_follows_it() -> None:
    """The deferral of a row's recovery assumes the next row's start wipes the lane and recreates the app (Tier-2).
    A row that asked for the warm lane has no such successor, and an unverified recovery in its attempt marker would
    make the next warm transaction refuse the lane (``previous row injected and not verified recovered``): it
    recovers at its end."""
    from benchmarks.sregym.fastloop.cli import row_start_tier2

    parser = build_parser()
    base = ["run", "--run-dir", "d", "--agent", "sdo"]
    assert row_start_tier2(parser.parse_args(base), wiped_at_start=True, incidents=1) is True
    warm = parser.parse_args([*base, "--warm-lane"])
    assert row_start_tier2(warm, wiped_at_start=True, incidents=1) is False
    assert row_start_tier2(warm, wiped_at_start=False, incidents=1) is False


def test_a_rehearsal_that_proves_an_owed_baseline_grades_the_live_app_afresh(tmp_path: Path) -> None:
    """A cached healthy rehearsal proves nothing about the app running now: a start that owes the previous row's
    baseline proof asks the worker for a fresh grade (traffic probe, sustained pod health and the oracle)."""
    from benchmarks.sregym.fastloop import cli

    requests: list[dict[str, object]] = []

    class Worker:
        def request(self, op: str, **kwargs: object) -> dict[str, object]:
            requests.append({"op": op, **kwargs})
            return {"success": True, "details": {"traffic_ok": True}}

    repair = cli.ApplicationRepair()
    cli.rehearse_with_repair(_repair_env(tmp_path), Worker(), tmp_path, "p0", 0, repair, revision=None, fresh=True)
    cli.rehearse_with_repair(_repair_env(tmp_path), Worker(), tmp_path, "p1", 1, repair, revision=None)
    assert [(item["op"], item.get("fresh")) for item in requests] == [
        ("rehearse_oracles", True),
        ("rehearse_oracles", False),
    ]


@pytest.mark.parametrize(
    ("flags", "marked", "deferred_tier2", "expected"),
    [
        ({"warm_lane": True}, True, False, True),
        ({"end_of_row_recovery": True}, True, False, True),
        ({"end_of_row_recovery": True, "cleanup_passes": 2}, True, False, False),
        # No attempt marker is read by the next start (a row that does not wipe or reseed): it proves in the row.
        ({"end_of_row_recovery": True}, False, False, False),
        ({}, True, True, False),
    ],
)
def test_only_a_row_whose_next_start_reads_its_marker_leaves_the_baseline_proof_to_it(
    flags: dict[str, object], marked: bool, deferred_tier2: bool, expected: bool
) -> None:
    from benchmarks.sregym.fastloop import cli

    args = argparse.Namespace(**{"cleanup_passes": 1, **flags})
    assert cli.baseline_proof_at_next_start(args, marked=marked, row_start_tier2=deferred_tier2) is expected


@pytest.mark.parametrize(
    ("reused_warm", "baseline_proof", "expected"),
    [
        (True, True, frozenset({"reverted"})),
        # A next start that is not warm would recreate the app (a Tier-2) to revert it: the row recovers itself.
        (False, True, frozenset()),
        (True, False, frozenset()),
    ],
)
def test_only_a_warm_row_leaves_to_the_next_start_the_faults_its_restore_reverts(
    reused_warm: bool, baseline_proof: bool, expected: frozenset[str]
) -> None:
    from types import SimpleNamespace

    from benchmarks.sregym.fastloop import cli

    descriptions = {
        "reverted": SimpleNamespace(restore_reverts_faults=True),
        "kept": SimpleNamespace(restore_reverts_faults=False),
    }
    assert (
        cli.fault_recovery_at_next_start(descriptions, reused_warm=reused_warm, baseline_proof=baseline_proof)
        == expected
    )
