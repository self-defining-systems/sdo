"""SDOBench CI reports one required check on every pull request and merge-queue entry."""

from __future__ import annotations

import os
import subprocess
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[4]


def workflow() -> dict:
    return yaml.safe_load((ROOT / ".github/workflows/sdobench.yml").read_text())


def step(job: str, name: str) -> dict:
    return next(s for s in workflow()["jobs"][job]["steps"] if s.get("name") == name)


def run_bash(script: str, env: dict[str, str], cwd: Path | None = None) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["bash", "-e", "-c", script],
        env={**os.environ, **env},
        cwd=cwd,
        capture_output=True,
        text=True,
        check=False,
    )


def test_every_pull_request_and_queue_entry_runs_the_workflow() -> None:
    triggers = workflow().get("on", workflow().get(True))
    assert set(triggers) == {"push", "pull_request", "merge_group", "workflow_dispatch"}
    for trigger in triggers.values():
        assert "paths" not in (trigger or {})
        assert "paths-ignore" not in (trigger or {})


def test_only_pull_request_runs_are_cancelled() -> None:
    concurrency = workflow()["concurrency"]
    assert concurrency["cancel-in-progress"] == "${{ github.event_name == 'pull_request' }}"
    assert "github.event_name == 'push'" in concurrency["group"]


def test_sdobench_jobs_are_gated_on_changes() -> None:
    jobs = workflow()["jobs"]
    for name in ("go", "viewer"):
        assert jobs[name]["needs"] == "changes"
        assert jobs[name]["if"] == "needs.changes.outputs.sdobench == 'true'"


def test_required_gate_accounts_for_every_job() -> None:
    jobs = workflow()["jobs"]
    gate = jobs["required-sdobench-ci"]
    assert gate["name"] == "Required SDOBench CI"
    assert gate["if"] == "always()"
    assert gate["needs"] == ["changes", "go", "viewer"]
    assert set(gate["needs"]) == jobs.keys() - {"required-sdobench-ci"}


@pytest.mark.parametrize(
    ("changes", "changed", "go", "viewer", "accepted"),
    [
        ("success", "true", "success", "success", True),
        ("success", "false", "skipped", "skipped", True),
        ("success", "true", "skipped", "success", False),
        ("success", "true", "success", "failure", False),
        ("success", "false", "success", "skipped", False),
        ("success", "", "skipped", "skipped", False),
        ("failure", "", "skipped", "skipped", False),
        ("cancelled", "true", "success", "success", False),
    ],
)
def test_required_gate_verdict(changes: str, changed: str, go: str, viewer: str, accepted: bool) -> None:
    verdict = step("required-sdobench-ci", "Require the applicable SDOBench jobs to succeed")
    env = {"CHANGES": changes, "CHANGED": changed, "GO": go, "VIEWER": viewer, "SUPERSEDED": ""}
    assert (run_bash(verdict["run"], env).returncode == 0) is accepted


def test_superseded_run_passes_the_gate() -> None:
    verdict = step("required-sdobench-ci", "Require the applicable SDOBench jobs to succeed")
    env = {"CHANGES": "cancelled", "CHANGED": "", "GO": "cancelled", "VIEWER": "skipped", "SUPERSEDED": "true"}
    assert run_bash(verdict["run"], env).returncode == 0


def git(repo: Path, *args: str) -> str:
    return subprocess.run(["git", "-C", str(repo), *args], capture_output=True, text=True, check=True).stdout.strip()


@pytest.fixture
def repo(tmp_path: Path) -> Path:
    git(tmp_path, "init", "-q", "-b", "main")
    git(tmp_path, "config", "user.email", "ci@example.invalid")
    git(tmp_path, "config", "user.name", "ci")
    (tmp_path / "README").write_text("synthetic\n")
    git(tmp_path, "add", ".")
    git(tmp_path, "commit", "-q", "-m", "base")
    return tmp_path


def detect(repo: Path, event: str, base: str) -> str:
    filter_step = step("changes", "Detect SDOBench changes")
    output = repo.parent / "github_output"
    output.write_text("")
    env = {"EVENT": event, "PR_BASE": base, "QUEUE_BASE": base, "PUSH_BASE": base, "GITHUB_OUTPUT": str(output)}
    completed = run_bash(filter_step["run"], env, cwd=repo)
    assert completed.returncode == 0, completed.stderr
    return output.read_text().strip()


@pytest.mark.parametrize("event", ["pull_request", "merge_group", "push"])
def test_change_detection_follows_the_sdobench_paths(repo: Path, event: str) -> None:
    base = git(repo, "rev-parse", "HEAD")
    (repo / "docs.md").write_text("unrelated\n")
    git(repo, "add", ".")
    git(repo, "commit", "-q", "-m", "unrelated")
    assert detect(repo, event, base) == "sdobench=false"
    (repo / "sdobench").mkdir()
    (repo / "sdobench" / "go.mod").write_text("module synthetic\n")
    git(repo, "add", ".")
    git(repo, "commit", "-q", "-m", "sdobench")
    assert detect(repo, event, base) == "sdobench=true"


@pytest.mark.parametrize(
    ("event", "base"),
    [
        ("workflow_dispatch", ""),
        ("push", ""),
        ("push", "0" * 40),
        ("merge_group", "1" * 40),
        ("pull_request", "not-a-commit"),
    ],
)
def test_change_detection_fails_closed(repo: Path, event: str, base: str) -> None:
    assert detect(repo, event, base) == "sdobench=true"
