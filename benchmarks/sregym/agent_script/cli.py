"""Codex-compatible CLI and worker launcher for hand-authored scripts."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shlex
import subprocess
import sys
import tempfile
from contextlib import contextmanager
from pathlib import Path
from typing import Any

import yaml

from benchmarks.sregym.agent_script.wire import EventStream, ResumeError, Rollout

from .converter import convert_recording
from .invocation import Invocation
from .model import AgentScript
from .runner import ScriptExit, execute
from .template import TemplateContext


def load(path: Path) -> AgentScript:
    return AgentScript.model_validate(yaml.safe_load(path.read_text(encoding="utf-8")))


def _wrapper_branch(schema: dict[str, Any], prompt: str, *, resumed: bool) -> str | None:
    """The branch a session-wrapper turn must answer in, or None for a plain role schema."""
    properties = schema.get("properties", {})
    if not {"incident_result", "reflection"} <= set(properties):
        return None
    # The branch instruction (and its correction) names the answered branch before the one left null.
    named = re.findall(r"(?:Answer in the|Resubmit the same answer in) `(incident_result|reflection)`", prompt)
    if named:
        return named[-1]
    return "reflection" if resumed else "incident_result"


def _role(schema: dict[str, Any], branch: str | None = None) -> str:
    if branch is not None:
        return "responder" if branch == "incident_result" else "reflector"
    properties = schema.get("properties", {})
    for key, role in (
        ("note", "reflector"),
        ("learning_decision", "reflector"),
        ("detector_ids", "health-judge"),
        ("proposed", "source-deployment"),
        ("confirmed_root_causes", "responder"),
        ("agent_changes", "responder"),
    ):
        if key in properties:
            return role
    raise ValueError("unsupported role output schema")


def codex(argv: list[str], *, stdin: str | None = None) -> int:
    if not argv or argv[0] in {"--help", "-h", "--version", "-V"}:
        print("codex-cli 0.0.0-agent-script (no model)")
        return 0
    invocation = Invocation(argv)
    prompt = invocation.prompt_argument
    if prompt is None:
        prompt = sys.stdin.read() if stdin is None else stdin
    schema_path = Path(argv[argv.index("--output-schema") + 1])
    schema = json.loads(schema_path.read_text(encoding="utf-8"))
    branch = _wrapper_branch(schema, prompt, resumed=invocation.resume is not None)
    role = _role(schema, branch)
    incident = os.environ.get("SDO_AGENT_SCRIPT_INCIDENT")
    task_path = Path(os.environ.get("SDO_TASK_PATH", "/sdo/request/agent-task.json"))
    request: dict[str, Any] = {}
    if task_path.is_file():
        request = json.loads(task_path.read_text(encoding="utf-8")).get("request", {})
        incident = request.get("incident_id", request.get("incidentId", incident))
        if role == "reflector":
            outcome = request.get("outcome", {})
            incident = outcome.get("incident_id", outcome.get("incidentId", incident))
    if not request and "Incident request:\n" in prompt:
        request = json.loads(prompt.split("Incident request:\n", 1)[1])
        incident = request.get("incident_id")
    plan_path = Path(os.environ["SDO_AGENT_SCRIPT"])
    plan = load(plan_path)
    state = Path(os.environ.get("SDO_AGENT_SCRIPT_STATE", "/sdo/session/agent-script-state"))
    state.mkdir(parents=True, exist_ok=True)
    key = hashlib.sha256(json.dumps([str(plan_path.resolve()), str(Path.cwd()), role, incident]).encode()).hexdigest()
    counter = state / f"{key}.json"
    # Worker jobs serialize their own turns; state must be private to each worker.
    index = json.loads(counter.read_text()) if counter.exists() else 0
    turn = plan.select(role, incident, index)
    context = TemplateContext(request, Path.cwd(), incident=incident)
    session = invocation.resume or hashlib.sha256(f"{key}:{index}".encode()).hexdigest()[:32]
    home = os.environ.get("CODEX_HOME")
    if home:
        # The production worker checkpoints the persisted transcript the moment the session starts.
        try:
            Rollout.resume(Path(home), session)
        except ResumeError:
            Rollout.create(Path(home), cwd=str(Path.cwd()), session_id=session)
    stream = EventStream()
    stream.thread_started(session)
    stream.turn_started()
    access = "danger-full-access"
    for flag in ("--sandbox", "-s"):
        if flag in argv:
            access = argv[argv.index(flag) + 1]
    counter.write_text(json.dumps(index + 1), encoding="utf-8")
    try:
        result = execute(turn, Path.cwd(), stream, access=access, context=context)
    except ScriptExit as exc:
        return exc.code
    if branch is not None:
        other = "reflection" if branch == "incident_result" else "incident_result"
        result = {branch: result, other: None}
    stream.agent_message(json.dumps(result, sort_keys=True))
    stream.turn_completed({})
    return 0


#: The worker variables a controller always sets; a local run without them resolves them from the config.
LOCAL_WORKER_VARIABLES = ("SDO_AGENT_EFFORT", "SDO_LIFECYCLE_TIMEOUT_SECONDS", "SDO_MEMORY_CHECK_TIMEOUT_SECONDS")


@contextmanager
def script_environment():
    """Prepare the stand-in CLI environment for a production worker."""
    with tempfile.TemporaryDirectory(prefix="sdo-agent-script-") as temporary:
        directory = Path(temporary)
        env = dict(os.environ)
        if "SDO_AGENT_SCRIPT" not in env:
            namespace = env["SDO_NAMESPACE"]
            name = env.get("SDO_AGENT_SCRIPT_CONFIGMAP", "sdo-agent-script")
            result = subprocess.run(
                ["kubectl", "-n", namespace, "get", "configmap", name, "-o", "json"],
                check=True,
                capture_output=True,
                text=True,
            )
            path = directory / "script.json"
            path.write_text(json.loads(result.stdout)["data"]["script.json"], encoding="utf-8")
            env["SDO_AGENT_SCRIPT"] = str(path)
        load(Path(env["SDO_AGENT_SCRIPT"]))
        binary = directory / "codex"
        binary.write_text(
            f'#!/bin/sh\nexec {shlex.quote(sys.executable)} -m benchmarks.sregym.agent_script codex "$@"\n',
            encoding="utf-8",
        )
        binary.chmod(0o755)
        env["PATH"] = str(directory) + os.pathsep + env["PATH"]
        env.setdefault("SDO_AGENT_SCRIPT_STATE", str(directory / "state"))
        # A controller sets the agent effort and limits in every worker Job; a local replay takes them, like
        # every other operator value, from `sdo-operator config print`, never from a default of its own.
        if any(not env.get(name) for name in LOCAL_WORKER_VARIABLES):
            from benchmarks.sdobench.config import local_operator, worker_environment

            env = {**worker_environment(local_operator()), **{k: v for k, v in env.items() if v}}
        # Resolve role providers without requiring a real login or a model API.
        env["SDO_AGENT_PROVIDER"] = "codex"
        # The operator mounts the incident's provider home across worker Jobs.
        # Replacing it with a temporary login would discard accepted transcripts
        # and make a controller continuation impossible to resume.
        login = Path(env.get("CODEX_HOME") or directory / "login")
        login.mkdir(parents=True, exist_ok=True)
        auth = login / "auth.json"
        if not auth.exists():
            auth.write_text('{"tokens":"agent-script-no-model"}')
        env["CODEX_HOME"] = str(login)
        yield env


def launch(command: list[str]) -> int:
    if command[:1] == ["--"]:
        command = command[1:]
    if not command:
        raise ValueError("launch requires a production worker command")
    with script_environment() as env:
        return subprocess.run(command, env=env, check=False).returncode


def registrations(destination: Path, image: str) -> None:
    source = Path(__file__).resolve().parents[3] / "sdo/agents/registrations"
    destination.mkdir(parents=True, exist_ok=True)
    for role in ("source-deployment", "health-judge", "responder", "reflector"):
        value = json.loads((source / f"{role}.json").read_text())
        job = value["kubernetes_job"]
        job["image"] = image
        job["command"] = ["python3", "-m", "benchmarks.sregym.agent_script", "launch", "--", *job["command"]]
        (destination / f"{role}.json").write_text(json.dumps(value, indent=2) + "\n")


def main() -> int:
    try:
        args = sys.argv[1:]
        if args[:1] == ["codex"]:
            return codex(args[1:])
        if args[:1] == ["launch"]:
            return launch(args[1:])
        parser = argparse.ArgumentParser(description=__doc__)
        sub = parser.add_subparsers(dest="operation", required=True)
        convert = sub.add_parser("convert")
        convert.add_argument(
            "--role", required=True, choices=["source-deployment", "health-judge", "responder", "reflector"]
        )
        convert.add_argument("--out", type=Path, required=True)
        convert.add_argument("--file-edits", type=Path)
        convert.add_argument("recordings", nargs="+", type=Path)
        validate = sub.add_parser("validate")
        validate.add_argument("script", type=Path)
        registry = sub.add_parser("registrations")
        registry.add_argument("--out", type=Path, required=True)
        registry.add_argument("--image", required=True)
        parsed = parser.parse_args(args)
        if parsed.operation == "convert":
            plan = convert_recording(parsed.recordings, role=parsed.role, file_edits=parsed.file_edits)
            parsed.out.write_text(plan.model_dump_json(indent=2) + "\n")
        elif parsed.operation == "validate":
            load(parsed.script)
        else:
            registrations(parsed.out, parsed.image)
        return 0
    except (ValueError, OSError, KeyError, subprocess.SubprocessError) as exc:
        print(f"agent script: {exc}", file=sys.stderr)
        return 1
