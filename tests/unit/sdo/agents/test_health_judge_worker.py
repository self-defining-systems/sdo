import json
from pathlib import Path
from types import SimpleNamespace

import pytest

from sdo.agents.code_paths import SKILLS_ROOT
from sdo.agents.health_judge import worker as judge_worker
from sdo.agents.health_judge.worker import _validate_judge_draft, run_judge_task
from sdo.agents.lifecycle.agents import CodexLifecycleBackend, HealthJudgeDraft
from sdo.agents.provider import lifecycle_timeout_seconds
from sdo.contracts.proto import (
    AgentTask,
    HealthJudgeRequest,
    HealthJudgeResult,
    ProposalWorkspace,
    SourceResource,
    parse_json,
    to_canonical_json,
)
from tests.structured_turns import ScriptedAgent, fake_codex_login, reply


class Publisher:
    def __init__(self) -> None:
        self.payload: str | None = None

    def publish_payload(self, name: str, key: str, payload: str) -> None:
        assert name == "result"
        assert key == "agent-result.json"
        self.payload = payload


def judge_task(tmp_path: Path, architecture: str = "# Architecture\nFacts.") -> Path:
    request = HealthJudgeRequest(
        application="demo",
        namespace="demo",
        health_objective="stay healthy",
        accepted_source_commit="accepted-source",
        architecture_summary_markdown=architecture,
        source_resources=[SourceResource(kind="Deployment", name="api", namespace="demo", source="app.yaml")],
        attempt=1,
    )
    task = AgentTask(
        schema_version="sdo.dev/v1alpha1",
        task_id="initial-judge-1",
        agent_id="custom-judge",
        task_type="health-judgment-direct-v1",
        workspace=ProposalWorkspace(
            proposal_id="proposal-judge", checkout_path=str(tmp_path), base_commit="accepted-architecture"
        ),
    )
    task.request.Pack(request)
    path = tmp_path / "task.json"
    path.write_text(to_canonical_json(task), encoding="utf-8")
    return path


def test_judge_worker_preserves_direct_edit_proposal_identity(tmp_path: Path) -> None:
    publisher = Publisher()

    def execute(request: HealthJudgeRequest, checkout: Path) -> HealthJudgeResult:
        assert request.accepted_source_commit == "accepted-source"
        assert checkout == tmp_path
        return HealthJudgeResult(
            authored=True,
            summary="authored",
            agent_session_id="judge-1",
            detector_ids=["health-objective"],
        )

    result = run_judge_task(judge_task(tmp_path), "result", publisher, execute=execute)
    assert result.proposal_id == "proposal-judge"
    assert publisher.payload is not None
    wire = parse_json(publisher.payload, type(result)())
    typed = HealthJudgeResult()
    assert wire.response.Unpack(typed)
    assert typed.detector_ids == ["health-objective"]
    assert not typed.HasField("artifact_proposal")


def test_judge_worker_rejects_retired_proposal_field(tmp_path: Path) -> None:
    def execute(request: HealthJudgeRequest, checkout: Path) -> HealthJudgeResult:
        result = HealthJudgeResult(authored=True, detector_ids=["health-objective"])
        result.artifact_proposal.SetInParent()
        return result

    with pytest.raises(ValueError, match="rejects deprecated"):
        run_judge_task(judge_task(tmp_path), "result", Publisher(), execute=execute)


def test_judge_worker_requires_typed_architecture_before_agent_execution(tmp_path: Path) -> None:
    with pytest.raises(ValueError, match="requires accepted source and architecture context"):
        run_judge_task(judge_task(tmp_path, ""), "result", Publisher())


def test_native_judge_accepts_ordinary_detector_metadata() -> None:
    _validate_judge_draft(SimpleNamespace(failure_patterns=["bad config"], detector_ids=["app-config"]))


@pytest.mark.parametrize("retry", [False, True])
def test_judge_authors_final_files_in_writable_session(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    retry: bool,
) -> None:
    task = parse_json(judge_task(tmp_path).read_text(), AgentTask())
    request = HealthJudgeRequest()
    assert task.request.Unpack(request)
    request.telemetry.mode = "open"
    source = request.telemetry.sources.add(
        id="prom", kinds=["metrics"], adapter="prometheus", dialect="PromQL", default=True, endpoint="http://metrics"
    )
    source.publish.scrape_annotations = True
    source.publish.otlp_metrics_url = "http://metrics/api/v1/otlp/v1/metrics"
    if retry:
        request.validation_attempt = 2
        request.previous_diagnostics.add(rule="detector.manifest", path="m.yaml", line=2, message="bad", hint="fix")
    output = {
        "failure_patterns": ["unavailable"],
        "detector_ids": ["health-objective"],
    }

    def respond(command):
        # The model writes final files. Python forwards metadata without creating
        # or translating an artifact in its response.
        target = tmp_path / ".sdo/diagnostics/detectors/health/health-objective"
        target.mkdir(parents=True)
        (target / "detector.go").write_text("package objective\n// authored bytes\n")
        return reply(
            "codex",
            output,
            session_id="judge-1",
            commands=[f"cat {SKILLS_ROOT}/sdo-shell-authoring/SKILL.md", "sdo-operator memory check"],
        )

    agent = ScriptedAgent(respond)
    monkeypatch.setenv("SDO_AGENT_PROVIDER", "codex")
    monkeypatch.setattr(
        judge_worker,
        "CodexLifecycleBackend",
        lambda **kwargs: CodexLifecycleBackend(reasoning_effort="medium", timeout_seconds=900, executor=agent.executor),
    )
    with fake_codex_login(monkeypatch):
        result = judge_worker.author_health_diagnostics(request, tmp_path)
    assert result.detector_ids == ["health-objective"]
    assert not result.HasField("artifact_proposal")
    assert any("danger-full-access" in arg for arg in agent.argvs[0])
    prompt = agent.prompts[0]
    assert "Accepted source and developer changes express intent." in prompt
    assert "Operational memory is fallible advice." in prompt
    assert "Recovery requires evidence from the intended application behavior." in prompt
    assert "sdo-operator memory check" in prompt
    assert "prometheus.io/scrape" in prompt
    assert "http://metrics/api/v1/otlp/v1/metrics" in prompt
    assert "SDO_ACTOR=health_judge" in prompt
    assert "SDO_PHASE=initial" in prompt
    assert "app.yaml" in prompt
    if retry:
        assert "[detector.manifest] m.yaml:2: bad (hint: fix)" in prompt
    assert (
        (tmp_path / ".sdo/diagnostics/detectors/health/health-objective/detector.go")
        .read_text()
        .endswith("// authored bytes\n")
    )
    assert set(HealthJudgeDraft.model_fields) == {
        "failure_patterns",
        "detector_ids",
    }


@pytest.mark.parametrize("provider", ["codex", "claude"])
def test_design_task_runs_through_the_worker_with_its_production_environment(
    provider: str, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """The designer runs unstubbed from task file to result, under the accounting environment Go sets for a task."""
    session = tmp_path / "session"
    output = {"failure_patterns": ["unavailable"], "detector_ids": ["health-objective"]}
    agent = ScriptedAgent(lambda _: reply(provider, output, session_id="judge-1"))
    monkeypatch.setenv("SDO_AGENT_PROVIDER", provider)
    monkeypatch.setenv("SDO_SETUP_USAGE_PHASE", "design")
    monkeypatch.setenv("SDO_SESSION_DIR", str(session))
    monkeypatch.setenv("SDO_USAGE_TASK_ID", "initial-judge-1")
    monkeypatch.setenv("SDO_TURN_USAGE_LOG", str(session / "setup-usage.jsonl"))
    monkeypatch.setattr("libs.agent_cli.structured.HostCommandExecutor", lambda: agent.executor)
    publisher = Publisher()
    task = judge_task(tmp_path)
    with fake_codex_login(monkeypatch):
        result = run_judge_task(task, "result", publisher)
    assert result.status == "completed"
    assert publisher.payload is not None
    [checkpoint] = (session / "usage" / "design").glob("*.json")
    document = json.loads(checkpoint.read_text())
    assert (document["incident_id"], document["task_id"], document["phase"]) == ("", "initial-judge-1", "design")
    assert (session / "setup-usage.jsonl").is_file()
    if provider == "claude":
        environment = agent.executor.spawns[-1].env
        bound = str(lifecycle_timeout_seconds() * 1000)
        assert environment["BASH_DEFAULT_TIMEOUT_MS"] == environment["BASH_MAX_TIMEOUT_MS"] == bound


def _judge_prompt_text(name: str) -> str:
    root = Path(__file__).resolve().parents[4] / "sdo/agents/health_judge/prompts"
    return " ".join((root / name).read_text().split())


def test_judge_prompt_allows_omitting_an_empty_probe_kind() -> None:
    text = _judge_prompt_text("traffic_authoring.md")
    assert "only for a kind that has at least one scenario" in text
    assert "omit that kind's file" in text


def test_judge_prompt_points_traffic_coverage_at_the_generated_test() -> None:
    text = _judge_prompt_text("health_judge.md")
    assert "TestTrafficGeneratorsDetectTheirFaultClasses" in text
    assert "do not call traffic.CheckDetects" in text
    assert "Write the three files together" in text


def test_designer_session_runs_for_the_configured_lifecycle_timeout(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    task = parse_json(judge_task(tmp_path).read_text(), AgentTask())
    request = HealthJudgeRequest()
    assert task.request.Unpack(request)
    seen: dict[str, object] = {}

    class StopAfterConstruction(Exception):
        pass

    def backend(**kwargs: object) -> CodexLifecycleBackend:
        seen.update(kwargs)
        raise StopAfterConstruction

    monkeypatch.setenv("SDO_AGENT_EFFORT", "xhigh")
    monkeypatch.setenv("SDO_LIFECYCLE_TIMEOUT_SECONDS", "2700")
    monkeypatch.setattr(judge_worker, "CodexLifecycleBackend", backend)
    with pytest.raises(StopAfterConstruction):
        judge_worker.author_health_diagnostics(request, tmp_path)
    assert (seen["reasoning_effort"], seen["timeout_seconds"]) == ("xhigh", 2700)
