"""SDO's operator hooks for sdobench-bench: restore SDO from a baseline on a lane, tell the bench when it is idle,
watch each fault window, collect its artifacts, and remove it again.

``python -m benchmarks.sdobench.hooks <verb>``, run by the bench with the cwd at the pinned SDO checkout. A hook only
ever touches its own lane. Verbs (environment: ``BENCH_*`` and ``SDOBENCH_*``, see the bench's hook contract):

``check``     no cluster access: the baseline manifest is well formed, names ``SDOBENCH_NAMESPACE``, its render file
              matches its digest and its bundle holds the branch at the commit.
``prepare``   on a fresh app copy: build the plain-manifest pack from the live app (the namespace's one Helm release,
              or the pack's own ``manifests/``), refuse a render that differs from the baseline's, write the attached
              pack, build ``sdo-operator``, push the operator images to the host registry (``BENCH_REGISTRY``; load
              them onto the worker nodes when there is none), provision the namespaces,
              clone the baseline memory and run production ``sdo-operator install-existing`` with the benchmark
              profile, the baseline's and the experiment's config overlays, and the lane's evidence sink
              (``BENCH_EVIDENCE_NODE``, ``BENCH_EVIDENCE_RUN``; required). The last stdout line is
              ``{"pack", "operator_version", "memory"}``. It ends with an operator reset between problems
              (``sdo-operator incidents reset``), so the lane starts with no incident.
``idle``      exit 0 when the controller pod is Ready, its state ConfigMap changed within 60 s and SDO owns no incident
              work, request-metrics can watch an operation and every data store has a promoted healthy
              baseline (read from the controller log); otherwise exit 1 with the reason on the first line
              (``alarm: incident open <id>`` for an incident).
``watch``     the fault window's ``exec:`` command: ``benchmarks.sdobench.observe``.
``collect``   best effort: accepted outcomes and playbooks, the controller state, controller logs since the inject, and
              from the host sink the interval's incidents and tasks (``evidence/``) and ``transcripts.json``; then
              the dashboard view (``view.json``, ``view/transcripts/``; ``benchmarks.sdobench.view``); last, after the
              run has settled and its evidence is copied, the operator reset between problems
              (``sdo-operator incidents reset``: any open incident closes as RESET, no learning credit,
              memory untouched), so the next run's gate starts on a clean slate (``incidents-reset.json``).
``teardown``  delete the control namespace (waiting, so the evidence sidecar's final pass runs), then the cluster grant
              install-existing made for it.
``transcripts`` read-only, the host sink only: exit 0 when ``$BENCH_EVIDENCE_HOST/$BENCH_EVIDENCE_RUN`` is an
              ``sdo.evidence/v1`` run directory and every incident with a ledger holds a rollout unless no agent ran;
              otherwise exit 1 with ``no sink: <why>`` or ``transcripts missing: N (<ids>)`` first.

``baseline`` (SDO only) archives a running lane's accepted memory and render into a new baseline directory.

Baseline directory: ``baseline.json`` (``Baseline``) beside the memory bundle and the render it was made on::

    {"format": 2, "namespace": "<app namespace>", "control_namespace": "<ns>-sdo" (optional),
     "application": "<ns>" (optional), "bundle": "memory.bundle", "branch": "<branch>", "commit": "<40 hex>",
     "render": "<path of the plain render>", "render_sha256": "<hex>", "objective": "<health objective>",
     "config": {"response": {"max_loops": 5}, ...}, "sdo_revision": "<SDO commit it was made with>"}

Paths are relative to the baseline directory. ``config`` is an operator config overlay (``docs/config.md``) passed
after the benchmark profile; the keys the hook sets from the operator block and the lane (agent provider, model and
effort, the evidence sink) are refused there. A format-1 manifest's ``controller_flags`` (pre-config
``install-existing`` flags) are translated to ``config`` when it is read; a flag without a config key is refused.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import re
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
from dataclasses import asdict, dataclass, field
from datetime import UTC, datetime
from pathlib import Path
from typing import TYPE_CHECKING, Any, NamedTuple

import yaml

from benchmarks.devswap import devtree
from benchmarks.devswap.binary import build_operator
from benchmarks.devswap.controller import (
    SWAP_STANDBY_WAIT_S,
    controller_stopped,
    is_ancestor,
    repository_state,
    restore_repository,
    retire_standby,
    set_controller_suspended,
    wait_standby,
    wipe_problems,
)
from benchmarks.devswap.kube import (
    APPLICATION_ROOT,
    CONTROLLER_CONTAINER,
    CONTROLLER_JOB,
    KUBECTL_TIMEOUT_S,
    Kubectl,
    SwapError,
    run,
)
from benchmarks.devswap.observability import await_observability, restart_observability
from benchmarks.devswap.seed import MemorySeed, PreparedMemory, SeedSteps, apply_seed, prepare_memory
from benchmarks.devswap.swap import Phases, SwapPlan, SwapState, swap_compiled
from benchmarks.devswap.timeline import Timeline
from benchmarks.devswap.tree import regenerate_tree as regenerate_lane_tree
from benchmarks.sdobench import capture, cellevidence, config, eks, observe, page, sink, view
from benchmarks.sdobench.install import (
    CREDENTIALS_SECRET,
    REPOSITORY_PVC,
    InstallConfig,
    declare_node_images,
    provision_namespaces,
)
from benchmarks.sdobench.pack import SourcePack, images, write_attached_pack

if TYPE_CHECKING:
    from collections.abc import Callable, Mapping

BASELINE_FILE = "baseline.json"
BASELINE_FORMAT = 2
STATE_CONFIGMAP = observe.STATE_CONFIGMAP
STATE_KEY = observe.STATE_KEY
MEMORY_PATHS = (".sdo/outcomes", ".sdo/playbooks", ".sdo/corpus", ".sdo/lib")
#: The controller state must have changed this recently for SDO to count as live.
FRESH_S = 60.0
#: ``install-existing`` flags the hook sets from the lane, the operator block and the baseline.
HOOK_FLAGS = frozenset(
    {
        "--repository",
        "--namespace",
        "--control-namespace",
        "--application",
        "--controller-image",
        "--responder-image",
        "--script-image",
        "--repository-pvc",
        "--credentials-secret",
        "--kubeconfig",
    }
)
#: Config keys the hook sets from the operator block and the lane; a baseline overlay may not.
HOOK_KEYS = frozenset({("agent", "provider"), ("agent", "model"), ("agent", "effort"), ("evidence",)})
#: The overlay a new baseline records unless told otherwise. The values SDO's sdobench lanes ran with are the
#: production defaults plus the benchmark profile (``sdo-bench.yaml``), so nothing more is recorded.
DEFAULT_CONFIG: dict[str, Any] = {}
_DNS_LABEL = re.compile(r"^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$")
_COMMIT = re.compile(r"^[0-9a-f]{40}$")


HookError = SwapError  # a hook cannot do its job on this lane; the message is the one-line reason the bench records


class StoreMismatch(HookError):
    """The lane's data stores are not the golden copy's (sdobench's fingerprint check said so): the one failure a
    full restore of the golden copy can undo, and so the only one a claim retries."""


class SnapshotNotIdle(HookError):
    """The golden copy is whole and the app serves again; only the operator was not idle afterwards."""


def _print(line: str) -> None:
    print(line, flush=True)


# ---- baseline manifest ---------------------------------------------------------------------------------------


def _relative(name: str, value: str) -> None:
    path = Path(value)
    if not value or path.is_absolute() or ".." in path.parts:
        raise ValueError(f"{name} must be a path inside the baseline directory, got {value!r}")


@dataclass(frozen=True)
class Baseline:
    """``baseline.json``: the accepted memory one SDO lane is restored from and the render it was made on."""

    namespace: str
    bundle: str
    branch: str
    commit: str
    render: str
    control_namespace: str = ""
    application: str = ""
    objective: str = ""
    config: dict[str, Any] = field(default_factory=dict)
    render_sha256: str = ""
    sdo_revision: str = ""
    #: Config laid over the lane's own operator configuration when this baseline is imported as a seed (a claim that
    #: runs the lane's operator with other settings, for example another model). Not an install-time overlay, so
    #: it may set what the hook sets for an install (``refuse_hook_keys`` applies to ``config`` only).
    lane_overlay: dict[str, Any] = field(default_factory=dict)
    #: A seed only: after importing it, wait until the controller has promoted a baseline for every store it reads
    #: (``store_baseline_promoted`` log lines), so a fault injected next is judged against a reference.
    wait_baselines: bool = False
    format: int = BASELINE_FORMAT
    #: The baseline directory (not serialized).
    root: Path | None = field(default=None, compare=False)

    def __post_init__(self) -> None:
        if self.format != BASELINE_FORMAT:
            raise ValueError(f"baseline format {self.format} is not {BASELINE_FORMAT}")
        if not _DNS_LABEL.match(self.namespace):
            raise ValueError(f"namespace {self.namespace!r} is not a DNS label")
        if self.control_namespace and not _DNS_LABEL.match(self.control_namespace):
            raise ValueError(f"control_namespace {self.control_namespace!r} is not a DNS label")
        if self.control == self.namespace:
            raise ValueError("the control namespace must differ from the application namespace")
        if not _COMMIT.match(self.commit):
            raise ValueError(f"commit must be 40 hex digits, got {self.commit!r}")
        if not self.branch or self.branch.startswith("-") or " " in self.branch:
            raise ValueError(f"branch {self.branch!r} is not a branch name")
        _relative("bundle", self.bundle)
        _relative("render", self.render)
        refuse_hook_keys(self.config, "baseline config")

    @property
    def control(self) -> str:
        return self.control_namespace or f"{self.namespace}-sdo"

    @property
    def app_name(self) -> str:
        return self.application or self.namespace

    def path(self, relative: str) -> Path:
        if self.root is None:
            raise ValueError("a baseline read from a directory is needed to resolve its files")
        return self.root / relative

    @classmethod
    def load(cls, root: Path) -> Baseline:
        manifest = root / BASELINE_FILE
        try:
            raw = json.loads(manifest.read_text())
        except FileNotFoundError as exc:
            raise ValueError(f"{manifest} is missing") from exc
        except json.JSONDecodeError as exc:
            raise ValueError(f"{manifest} is not JSON: {exc}") from exc
        if not isinstance(raw, dict):
            raise ValueError(f"{manifest} is not a JSON object")
        if raw.get("format") == 1:
            raw = _translate_format_1(raw, manifest)
        known = {f for f in cls.__dataclass_fields__ if f != "root"}
        if unknown := set(raw) - known:
            raise ValueError(f"{manifest} has unknown fields {sorted(unknown)}")
        try:
            return cls(**raw, root=root)
        except TypeError as exc:
            raise ValueError(f"{manifest}: {exc}") from exc

    def to_json(self) -> str:
        data = {k: v for k, v in asdict(self).items() if k != "root"}
        return json.dumps(data, indent=2) + "\n"


def refuse_hook_keys(overlay: Any, what: str) -> None:
    """Refuse an overlay that is not a mapping or sets a key the hook sets from the operator block or the lane."""
    if not isinstance(overlay, dict):
        raise TypeError(f"{what} must be an object of config sections")
    for path in HOOK_KEYS:
        section: Any = overlay
        for key in path[:-1]:
            section = section.get(key) if isinstance(section, dict) else None
        if isinstance(section, dict) and path[-1] in section:
            raise ValueError(f"{what} sets {'.'.join(path)}, which the hook sets from the operator block or the lane")


def _translate_format_1(raw: dict[str, Any], manifest: Path) -> dict[str, Any]:
    """A format-1 manifest as format 2: its ``controller_flags`` become the equivalent ``config`` overlay."""
    flags = raw.get("controller_flags") or []
    if not isinstance(flags, list) or not all(isinstance(flag, str) for flag in flags):
        raise ValueError(f"{manifest}: controller_flags must be a list of strings")
    for flag in flags:
        if flag.split("=", 1)[0] in HOOK_FLAGS:
            raise ValueError(f"{manifest}: controller flag {flag} is set by the hook, not the baseline")
    try:
        overlay = config.translate_flags(flags)
    except ValueError as exc:
        raise ValueError(f"{manifest}: format-1 controller_flags cannot be translated: {exc}") from exc
    translated = {key: value for key, value in raw.items() if key != "controller_flags"}
    return {**translated, "format": BASELINE_FORMAT, "config": overlay}


def sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def write_baseline(root: Path, baseline: Baseline) -> Baseline:
    """Write ``root/baseline.json``, recording the render's sha256."""
    render = root / baseline.render
    if not render.is_file():
        raise ValueError(f"render {render} is missing")
    fields = {k: v for k, v in asdict(baseline).items() if k != "root"}
    fields["render_sha256"] = sha256_file(render)
    written = Baseline(**fields, root=root)
    (root / BASELINE_FILE).write_text(written.to_json())
    return written


#: ``git`` for a repository this process removes. Git 2.47+ detaches the ``maintenance run --auto`` that a fetch or
#: commit starts, and it keeps writing into ``.git/objects`` while the directory is being removed.
SCRATCH_GIT = ("git", "-c", "maintenance.auto=false", "-c", "gc.auto=0")


def bundle_problem(bundle: Path, branch: str, commit: str) -> str:
    """Why the bundle does not hold ``branch`` at ``commit`` ("" when it does)."""
    if not bundle.is_file():
        return f"bundle {bundle} is missing"
    proc = subprocess.run(
        ["git", "bundle", "list-heads", str(bundle)], capture_output=True, text=True, timeout=60, check=False
    )
    if proc.returncode != 0:
        return f"bundle {bundle} is unreadable: {proc.stderr.strip()[:200]}"
    heads: dict[str, str] = {}
    for line in proc.stdout.splitlines():
        sha, _, ref = line.partition(" ")
        heads[ref.strip()] = sha
    at = heads.get(f"refs/heads/{branch}")
    if at is None:
        return f"bundle {bundle.name} has no branch {branch}"
    if at != commit:
        return f"bundle {bundle.name} has {branch} at {at[:12]}, baseline.json says {commit[:12]}"
    return ""


#: The trailers of a validated initial health judgment (``memory.AcceptedHealthRevision`` looks for them).
JUDGE_TRAILERS = ("SDO-Actor: health_judge", "SDO-Phase: initial", "SDO-Validation: passed")


def health_judged(bundle: Path, branch: str) -> bool:
    """Whether the bundle's ``branch`` holds a validated initial health judgment on its first-parent line. Without one
    every install of it runs the health judge, an agent turn of minutes, before the controller finishes starting."""
    grep = [arg for trailer in JUDGE_TRAILERS for arg in ("--grep", f"^{trailer}$")]
    with tempfile.TemporaryDirectory() as tmp:
        _run([*SCRATCH_GIT, "init", "-q", tmp], "git init")
        _run([*SCRATCH_GIT, "-C", tmp, "fetch", "-q", str(bundle), f"refs/heads/{branch}"], "git fetch bundle")
        found = _run(
            ["git", "-C", tmp, "log", "--first-parent", "-1", "--format=%H", "--all-match", *grep, "FETCH_HEAD"],
            "git log",
        )
    return bool(found.stdout.strip())


def baseline_problem(baseline: Baseline, namespace: str) -> str:
    """Why this baseline cannot be restored into ``namespace`` ("" when it can)."""
    if baseline.namespace != namespace:
        return f"baseline namespace {baseline.namespace} differs from SDOBENCH_NAMESPACE {namespace}"
    render = baseline.path(baseline.render)
    if not render.is_file():
        return f"render {render} is missing"
    if baseline.render_sha256 and sha256_file(render) != baseline.render_sha256:
        return f"render {baseline.render} does not match its render_sha256"
    return bundle_problem(baseline.path(baseline.bundle), baseline.branch, baseline.commit)


#: What ``prepare`` leaves in the lane directory for ``swap``: the revision the lane runs and its memory commit.
PREPARED_RECORD = "prepared.json"
#: The first time the idle verb held only on unpromoted store baselines, and the note left when the wait gave up.
BASELINE_WAIT_RECORD = "baseline-wait.json"
BASELINE_MISSING_RECORD = "no-baseline.json"
#: How long the pre-inject gate waits for promoted store baselines before injecting without them.
BASELINE_WAIT_MAX_S = 600.0
BASELINE_BLIND = "blind: no promoted baseline yet for "
#: Set by the bench when it asks ``idle`` before deleting the operator (the release's teardown): store baselines only
#: matter to an inject, and an open incident only through the work in flight for it, so that call waits for neither.
IDLE_FOR_ENV = "BENCH_IDLE_FOR"
IDLE_FOR_TEARDOWN = "teardown"
#: Written by ``watch`` (sdobench starts it right after the inject) with the run it observes; removed at every run or
#: lane boundary (``collect`` and the lane verbs). While it stands, ``idle`` answers for settle or the window end, and
#: store baselines (which only an inject needs) are not waited for.
INJECTED_RECORD = "injected.json"
#: Left in the lane directory by a workload that has already waited, within its own bound, for the incident its cell
#: opened and recorded the outcome (a commit-series position): the run's settle then waits only for work in flight, as a
#: teardown's idle does. The run boundary (``end_run``) removes it.
SETTLE_WORK_ONLY_RECORD = "settle-work-only.json"
#: The projected sources under the lane's evidence directory (``devtree``).
DEV_DIRECTORY = ".dev"

# ---- operator block and lane environment ---------------------------------------------------------------------

SOURCE_BRANCH_RECORD = "source-branch.json"


@dataclass(frozen=True)
class SourceBranch:
    """``settings.source_branch``: SDO deploys from a remote branch that engineers (a benchmark's replayer) push to.

    ``up`` creates the remote before SDO is installed and prints one JSON line with its ``url`` and ``ref``; ``down``
    removes it at teardown. Both are shell commands of the benchmark with ``{kubeconfig}``, ``{namespace}``,
    ``{control}``, ``{ref}``, ``{image}`` (the controller image), ``{script_image}`` (the small script-tools image)
    and ``{repository}`` (the accepted repository) filled in. The hooks know nothing else of the remote: they pass
    its URL and branch to SDO and keep the line as ``$BENCH_LANE_DIR/source-branch.json`` for the workload that pushes.
    ``rewind`` (optional, with ``{head}`` too) puts the branch back at a commit the server already holds: a lane reset
    runs it with the prepared head, since the pushes of a run are history that must not survive into the next. A
    lane whose branch has no ``rewind`` cannot be reset (it is rebuilt).
    """

    ref: str
    up: str
    down: str
    rewind: str = ""

    def __post_init__(self) -> None:
        if not self.ref or not self.up or not self.down:
            raise ValueError("settings.source_branch needs ref, up and down")
        if self.ref in ("main", "master"):
            raise ValueError("settings.source_branch.ref must not be main or master")

    @classmethod
    def from_settings(cls, raw: Any) -> SourceBranch | None:
        if raw is None:
            return None
        if not isinstance(raw, dict):
            raise ValueError("settings.source_branch must be an object")
        return cls(
            str(raw.get("ref") or ""),
            str(raw.get("up") or ""),
            str(raw.get("down") or ""),
            str(raw.get("rewind") or ""),
        )

    def command(self, which: str, values: Mapping[str, str]) -> str:
        quoted = {k: shlex.quote(v) for k, v in {**values, "ref": self.ref}.items()}
        return re.sub(
            r"\{(\w+)\}",
            lambda m: quoted.get(m.group(1), m.group(0)),
            {"up": self.up, "down": self.down, "rewind": self.rewind}[which],
        )


def source_branch_up(branch: SourceBranch, values: Mapping[str, str], lane_dir: Path) -> tuple[str, str]:
    """Run ``up``; keep its line as the lane's source-branch record; return the (url, ref) SDO is given."""
    proc = _run(["sh", "-c", branch.command("up", values)], "source branch up", 600)
    lines = [line for line in proc.stdout.splitlines() if line.strip()]
    try:
        info = json.loads(lines[-1])
        url, ref = str(info["url"]), str(info["ref"])
    except (IndexError, ValueError, KeyError) as exc:
        raise HookError(f"source branch up printed no JSON line with url and ref: {proc.stdout[-200:]!r}") from exc
    (lane_dir / SOURCE_BRANCH_RECORD).write_text(lines[-1] + "\n")
    return url, ref


@dataclass(frozen=True)
class OperatorBlock:
    """``BENCH_OPERATOR``: the experiment's operator block, the baseline resolved to its staged copy."""

    revision: str
    baseline: Path
    model: str = ""
    effort: str = ""
    provider: str = "codex"
    image_tag: str = ""
    auth_file: Path = field(default_factory=lambda: Path.home() / ".codex" / "auth.json")
    #: ``settings.config``: the experiment's operator config overlay, passed after the baseline's.
    config: dict[str, Any] = field(default_factory=dict)
    #: ``settings.harness_page``: the harness-paged arm (``page.PageConfig``): the benchmark opens the one SDO
    #: incident through the external-incident inbox at the inject plus ``after`` seconds; detectors only observe.
    harness_page: page.PageConfig | None = None
    fallback_page: bool = True
    fallback_page_seconds: float = page.DEFAULT_FALLBACK_SECONDS
    #: ``settings.dev_mount``: run the pods from the base images (``image_tag``) with the checkout's sources and
    #: binary projected over them from the lane's evidence mount (``devtree``): no image build for this revision.
    dev_mount: bool = False
    #: ``BENCH_OPERATOR.seed``: a baseline-format directory (a learned memory) that ``swap`` imports into the lane's
    #: accepted repository, on top of the pool's own baseline. Not part of what a pool claim must match.
    seed: Path | None = None
    #: ``settings.source_branch``: the remote branch SDO deploys from and a replayer pushes to (see ``SourceBranch``).
    source_branch: SourceBranch | None = None

    def __post_init__(self) -> None:
        if not self.revision:
            raise ValueError("the operator block needs the SDO revision")
        if not self.baseline.is_absolute():
            raise ValueError("the operator block's baseline must be an absolute path")
        if self.dev_mount and not self.image_tag:
            raise ValueError("settings.dev_mount needs settings.image_tag (the base images)")
        if not self.image_tag:
            object.__setattr__(self, "image_tag", f"fz-{self.revision[:8]}")
        refuse_hook_keys(self.config, "settings.config")
        if not isinstance(self.fallback_page, bool):
            raise TypeError("settings.fallback_page must be a boolean")
        if not math.isfinite(self.fallback_page_seconds) or self.fallback_page_seconds <= 0:
            raise ValueError("settings.fallback_page_seconds must be finite and positive")
        if self.harness_page is not None and "mode" in self.config:
            raise ValueError("settings.harness_page sets the operator mode; settings.config may not")

    def effective_config(self) -> dict[str, Any]:
        """The experiment overlay, with the harness-paged arm's mode: external alerts only, detectors as clues."""
        if self.harness_page is None:
            return self.config
        arm = {"mode": "external", "response": {"external_clues": True}}
        merged = {**self.config, **arm}
        merged["response"] = {**(self.config.get("response") or {}), **arm["response"]}
        return merged

    @classmethod
    def load(cls, path: Path) -> OperatorBlock:
        try:
            raw = json.loads(path.read_text())
        except (OSError, json.JSONDecodeError) as exc:
            raise HookError(f"BENCH_OPERATOR {path} is unreadable: {exc}") from exc
        if not isinstance(raw, dict) or raw.get("hooks") != "sdo":
            raise HookError(f"BENCH_OPERATOR {path} is not an operator block for the sdo hooks")
        settings = raw.get("settings") or {}
        if not isinstance(settings, dict):
            raise HookError("BENCH_OPERATOR settings must be an object")
        try:
            return cls(
                revision=str(raw.get("revision") or ""),
                baseline=Path(str(raw.get("baseline") or "")),
                model=str(settings.get("model") or ""),
                effort=str(settings.get("effort") or ""),
                provider=str(settings.get("provider") or "codex"),
                image_tag=str(settings.get("image_tag") or ""),
                auth_file=Path(str(settings.get("auth_file") or Path.home() / ".codex" / "auth.json")).expanduser(),
                config=settings.get("config") or {},
                harness_page=page.PageConfig.from_settings(settings.get("harness_page")),
                fallback_page=settings.get("fallback_page", True),
                fallback_page_seconds=float(settings.get("fallback_page_seconds", page.DEFAULT_FALLBACK_SECONDS)),
                dev_mount=bool(settings.get("dev_mount")),
                seed=Path(str(raw["seed"])) if raw.get("seed") else None,
                source_branch=SourceBranch.from_settings(settings.get("source_branch")),
            )
        except (TypeError, ValueError) as exc:
            raise HookError(f"BENCH_OPERATOR: {exc}") from exc

    def images(self) -> dict[str, str]:
        return {
            "controller": f"sdo-controller:{self.image_tag}",
            "responder": f"sdo-responder:{self.image_tag}",
            "script": f"sdo-script-tools:{self.image_tag}",
        }


def _need(env: Mapping[str, str], name: str) -> str:
    value = env.get(name, "")
    if not value:
        raise HookError(f"{name} is not set")
    return value


def _operator(env: Mapping[str, str]) -> OperatorBlock:
    return OperatorBlock.load(Path(_need(env, "BENCH_OPERATOR")))


def _baseline(block: OperatorBlock) -> Baseline:
    try:
        return Baseline.load(block.baseline)
    except ValueError as exc:
        raise HookError(f"baseline: {exc}") from exc


def control_namespace(env: Mapping[str, str]) -> str:
    """The lane's control namespace: the baseline's, else ``<SDOBENCH_NAMESPACE>-sdo``."""
    namespace = _need(env, "SDOBENCH_NAMESPACE")
    if env.get("BENCH_OPERATOR"):
        try:
            baseline = _baseline(_operator(env))
        except HookError:
            return f"{namespace}-sdo"
        if baseline.namespace == namespace:
            return baseline.control
    return f"{namespace}-sdo"


def _kube(env: Mapping[str, str]) -> Kube:
    return Kube(env.get("SDOBENCH_KUBE_CONTEXT", ""), env.get("KUBECONFIG", ""))


# ---- SDO state -----------------------------------------------------------------------------------------------


def _startup_holding(state: dict[str, Any]) -> bool:
    """Whether a new install's start-up period still holds its openers: begun, neither established nor past its
    bound. SDO opens no incident then, so an injected fault would only wait."""
    startup = state.get("startup") or {}
    if not (startup.get("began_at") or startup.get("beganAt")):
        return False
    ended = ("established_at", "establishedAt", "bound_reached_at", "boundReachedAt")
    return not any(startup.get(key) for key in ended)


#: ``dispatch_state`` values of a responder that was asked for or is working (``COMPLETED`` belongs to the closure).
RESPONDER_ACTIVE_DISPATCH = frozenset(
    {
        "DISPATCH_STATE_WORKSPACE_PENDING",
        "DISPATCH_STATE_WORKSPACE_RUNNING",
        "DISPATCH_STATE_PENDING",
        "DISPATCH_STATE_RUNNING",
    }
)


def idle_reason(state: dict[str, Any] | None, incident: bool = True) -> str:
    """Why SDO is not idle ("" when it is): an open incident, a closure in progress (not one that failed for good),
    a responder dispatch under way, reflection still queued, or a new install SDO has not yet seen healthy.
    ``incident=False`` leaves out the open incident itself and keeps only the work done for it."""
    if state is None:
        return "no controller state yet"
    if incident and (state.get("incident_open") or state.get("incidentOpen")):
        return "incident open"
    failed = (state.get("closure_state") or state.get("closureState")) == "CLOSURE_STATE_FAILED"
    # A permanently failed closure stays in the state as evidence and does not block the next incident.
    if (state.get("pending_closure") or state.get("pendingClosure")) and not failed:
        return "closure pending"
    dispatch = str(state.get("dispatch_state") or state.get("dispatchState") or "")
    if dispatch in RESPONDER_ACTIVE_DISPATCH:
        return f"responder dispatch {dispatch.removeprefix('DISPATCH_STATE_').lower()}"
    if state.get("queued_reflection_incident_ids") or state.get("queuedReflectionIncidentIds"):
        return "reflection queued"
    if state.get("queued_reflections_unknown") or state.get("queuedReflectionsUnknown"):
        return "reflection queue unknown"
    if _startup_holding(state):
        return "startup baseline pending" + _startup_holders(state.get("startup") or {})
    return ""


def _startup_holders(startup: dict[str, Any]) -> str:
    """The bound and what the controller recorded as holding the period on its last pass (``holders``: the firing
    openers, batched findings, unevaluated openers or warm-up, or since when it has been healthy). The controller owns
    which findings hold it; this only renders them."""
    bound = startup.get("bound_at") or startup.get("boundAt")
    holders = [str(holder) for holder in startup.get("holders") or []]
    return (f" (bound {bound})" if bound else "") + (": " + "; ".join(holders) if holders else "")


def _incident_id(state: dict[str, Any]) -> str:
    request = state.get("incident_request") or state.get("incidentRequest") or {}
    return str(request.get("incident_id") or request.get("incidentId") or "")


#: Set by the bench's settle to the time the operator detected the cell's own fault. Idle never tells one incident
#: from another: collect and the lane's release follow the settle, and an incident still open then has no outcome yet.
OWN_DETECTED_ENV = "BENCH_OWN_DETECTED_AT"


def idle_verdict(
    state: dict[str, Any] | None,
    updated: datetime | None,
    pod_ready: bool,
    now: datetime,
    controller_log: str | None = None,
    baselines: bool = True,
    incident: bool = True,
) -> str:
    """The ``idle`` hook's answer: "" when idle, else the reason (``alarm:`` first for an open incident).
    ``baselines=False`` skips the promoted-store-baseline requirement: only an inject needs it, while the waits
    before the seed import and after resets do not (a fresh install promotes later). ``incident=False`` (a
    teardown's idle) waits for the work an open incident has in flight (a responder dispatch, a closing turn,
    reflection), never for the incident to close: SDO keeps working an open one until its alerts clear or it is
    reset, and the operator is about to be deleted."""
    if incident and state is not None and idle_reason(state) == "incident open":
        return f"alarm: incident open {_incident_id(state)}".rstrip()
    if not pod_ready:
        return "down: controller pod not Ready"
    if state is None:
        return "down: no controller state"
    if updated is None:
        return "stale: state update time unknown"
    age = (now - updated).total_seconds()
    if age > FRESH_S:
        return f"stale: state not updated for {age:.0f}s"
    why = idle_reason(state, incident=incident)
    if why:
        return f"busy: {why}"
    blind = _request_metrics_blind(state, now) or (_store_baseline_pending(state, controller_log) if baselines else "")
    return f"blind: {blind}" if blind else ""


def _store_baseline_pending(state: dict[str, Any], controller_log: str | None) -> str:
    """Why a data store is still unbaselined ("" when none is). A RestoreStoreItem needs the controller's promoted
    healthy baseline of the store (storestate.Baseline), logged as ``store_baseline_promoted`` when promoted and
    again (``restored=true``) when a restarted controller adopts the one it persisted, so a seed import, reset or
    accepted upgrade that restarts the controller waits for no new promotion; the state ConfigMap carries
    no coverage note, so the gate reads the log.
    Every store the controller evaluates (its state history and its log) must have been promoted. Without the log
    the gate holds."""
    stores = {
        str(e.get("detector_id") or e.get("detectorId") or "").removeprefix("store-state-")
        for e in state.get("history") or []
        if str(e.get("detector_id") or e.get("detectorId") or "").startswith("store-state-")
    }
    promoted: set[str] = set()
    if controller_log is not None:
        evaluated, promoted = baseline_state(controller_log)
        stores |= evaluated
    waiting = sorted(stores - promoted)
    return f"no promoted baseline yet for {', '.join(waiting)}" if waiting else ""


def _request_metrics_blind(state: dict[str, Any], now: datetime) -> str:
    """Why the request-metrics detector can watch no operation ("" when it can, or plans none): every current
    request-metrics finding is ``not-instrumented``. A fault injected then is seen only by probes, so the gate holds."""
    current = []
    for entry in state.get("detector_timeline") or state.get("detectorTimeline") or []:
        if entry.get("detector_id") != "request-metrics":
            continue
        seen = _parse_time(entry.get("last_seen_at") or entry.get("lastSeenAt"))
        if seen is not None and (now - seen).total_seconds() <= FRESH_S:
            current.append(entry.get("rule_id") or entry.get("ruleId"))
    if current and all(rule == "request-metrics.not-instrumented" for rule in current):
        return f"request-metrics cannot watch any of {len(current)} operations (not instrumented)"
    return ""


def _parse_time(value: Any) -> datetime | None:
    if not isinstance(value, str) or not value:
        return None
    try:
        return datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None


def _now() -> str:
    return datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


@dataclass
class Kube(Kubectl):
    """kubectl against one lane's cluster, with the controller state ConfigMap and the accepted memory."""

    def state_configmap(self, control: str) -> tuple[dict[str, Any] | None, datetime | None]:
        """The controller state and when the controller last changed it (the newest managedFields time).

        The controller writes the ConfigMap only when its state changed, and every step pass advances the state's
        ``step_count`` heartbeat, so the last write time is the controller's last completed step.
        """
        cm = self.get_json("-n", control, "get", "configmap", STATE_CONFIGMAP, "--show-managed-fields")
        if cm is None:
            return None, None
        meta = cm.get("metadata") or {}
        stamps = [_parse_time(m.get("time")) for m in meta.get("managedFields") or []]
        stamps = [s for s in stamps if s is not None] or [_parse_time(meta.get("creationTimestamp"))]
        updated = max((s for s in stamps if s is not None), default=None)
        raw = (cm.get("data") or {}).get(STATE_KEY)
        return (json.loads(raw) if raw else None), updated

    def operator_gone(self, control: str) -> str:
        """Why the operator is gone ("" when it is there or kubectl could not tell): its control namespace or its
        controller Job answers NotFound. Any other failure (a busy API) is not an absence."""
        probes = (
            ("namespace", self.cmd("get", "namespace", control)),
            ("controller", self.cmd("-n", control, "get", "job", CONTROLLER_JOB)),
        )
        for kind, cmd in probes:
            proc = subprocess.run(cmd, capture_output=True, text=True, timeout=60, check=False)
            if proc.returncode != 0 and "NotFound" in proc.stderr:
                return f"the {kind} of {control} no longer exists"
        return ""

    def state(self, control: str) -> dict[str, Any] | None:
        return self.state_configmap(control)[0]

    def controller_log_tail(self, control: str, lines: int = 3) -> str:
        pod = self.controller_pod(control)
        proc = subprocess.run(
            self.cmd("-n", control, "logs", pod, "-c", CONTROLLER_CONTAINER, f"--tail={lines}"),
            capture_output=True, text=True, timeout=KUBECTL_TIMEOUT_S, check=False,
        )  # fmt: skip
        return proc.stdout

    def copy_memory(self, control: str, dest: Path) -> bool:
        """Copy the accepted outcome records, playbooks, corpus cases and shared helpers into ``dest`` (replacing
        an older copy); a seed built from it keeps what a playbook needs to apply on its own."""
        tar = f"cd {APPLICATION_ROOT} && tar cf - " + " ".join(MEMORY_PATHS) + " 2>/dev/null; true"
        try:
            data = self.exec_controller(control, tar)
        except SwapError:
            return False
        if not data:
            return False
        tmp = dest.with_name(dest.name + ".tmp")
        shutil.rmtree(tmp, ignore_errors=True)
        tmp.mkdir(parents=True)
        subprocess.run(["tar", "xf", "-", "-C", str(tmp)], input=data, check=True)
        shutil.rmtree(dest, ignore_errors=True)
        tmp.rename(dest)
        return True


# ---- render --------------------------------------------------------------------------------------------------


def plain_docs(text: str, *, jobs: bool = False) -> list[dict[str, Any]]:
    """The objects of a rendered manifest stream as a plain pack holds them: no Jobs (hooks and one-shot
    migrations; ``jobs`` keeps them), no empty documents, no ``metadata.namespace``."""
    docs = []
    for doc in yaml.safe_load_all(text):
        if not isinstance(doc, dict) or doc.get("kind") in ((None,) if jobs else (None, "Job")):
            continue
        (doc.get("metadata") or {}).pop("namespace", None)
        docs.append(doc)
    return docs


def _drop_nulls(value: Any) -> Any:
    if isinstance(value, dict):
        return {k: _drop_nulls(v) for k, v in value.items() if v is not None}
    if isinstance(value, list):
        return [_drop_nulls(v) for v in value]
    return value


def _ident(doc: dict[str, Any]) -> str:
    return f"{doc.get('kind')}/{(doc.get('metadata') or {}).get('name')}"


def render_difference(live: list[dict[str, Any]], baseline: list[dict[str, Any]]) -> str:
    """Why two renders differ ("" when they are the same up to document order, key order and null-valued keys;
    ``rollingUpdate: null`` against an absent key is the known benign difference)."""

    def index(docs: list[dict[str, Any]]) -> dict[str, list[str]]:
        out: dict[str, list[str]] = {}
        for d in docs:
            out.setdefault(_ident(d), []).append(yaml.safe_dump(_drop_nulls(d), sort_keys=True))
        return {k: sorted(v) for k, v in out.items()}

    a, b = index(live), index(baseline)
    if only := sorted(set(a) - set(b)):
        return f"render differs from the baseline's: {len(only)} objects only in the live app ({', '.join(only[:3])})"
    if only := sorted(set(b) - set(a)):
        return f"render differs from the baseline's: {len(only)} objects only in the baseline ({', '.join(only[:3])})"
    changed = sorted(k for k in a if a[k] != b[k])
    if changed:
        return f"render differs from the baseline's: {len(changed)} objects changed ({', '.join(changed[:3])})"
    return ""


def plain_pack(pack: Path, out: Path, docs: list[dict[str, Any]] | None) -> SourcePack:
    """The plain-manifest pack for a lane: ``pack`` itself when it has ``manifests/``, else ``out`` with ``docs``
    under ``manifests/`` and every other file of ``pack`` beside it."""
    if (pack / "manifests").is_dir():
        return SourcePack(pack)
    if docs is None:
        raise HookError(f"{pack} has no manifests/ and no render was given")
    shutil.rmtree(out, ignore_errors=True)
    (out / "manifests").mkdir(parents=True)
    (out / "manifests" / "render.yaml").write_text(yaml.safe_dump_all(docs, sort_keys=False))
    for entry in sorted(pack.iterdir()):
        if entry.name == "manifests":
            continue
        if entry.is_dir():
            shutil.copytree(entry, out / entry.name, symlinks=True)
        else:
            shutil.copy2(entry, out / entry.name)
    return SourcePack(out)


def helm_render(env: Mapping[str, str], namespace: str) -> list[dict[str, Any]]:
    """The live manifests of the namespace's one Helm release, as plain documents."""
    base = ["helm"]
    if env.get("KUBECONFIG"):
        base += ["--kubeconfig", env["KUBECONFIG"]]
    if env.get("SDOBENCH_KUBE_CONTEXT"):
        base += ["--kube-context", env["SDOBENCH_KUBE_CONTEXT"]]
    listed = subprocess.run(
        [*base, "list", "-n", namespace, "-o", "json"], capture_output=True, text=True, timeout=120, check=False
    )
    if listed.returncode != 0:
        raise HookError(f"helm list -n {namespace} failed: {listed.stderr.strip()[-200:]}")
    releases = [r.get("name") for r in json.loads(listed.stdout or "[]")]
    if len(releases) != 1:
        raise HookError(f"namespace {namespace} has {len(releases)} Helm releases ({releases}); expected exactly one")
    manifest = subprocess.run(
        [*base, "get", "manifest", str(releases[0]), "-n", namespace],
        capture_output=True,
        text=True,
        timeout=120,
        check=False,
    )
    if manifest.returncode != 0:
        raise HookError(f"helm get manifest {releases[0]} failed: {manifest.stderr.strip()[-200:]}")
    return plain_docs(manifest.stdout)


def live_pack(env: Mapping[str, str], pack: Path, out: Path) -> SourcePack:
    """The plain-manifest pack of the live app (``pack`` when it already has plain manifests)."""
    if (pack / "manifests").is_dir():
        return SourcePack(pack)
    return plain_pack(pack, out, helm_render(env, _need(env, "SDOBENCH_NAMESPACE")))


def pack_docs(pack: SourcePack) -> list[dict[str, Any]]:
    return [d for path in pack.manifests() for d in plain_docs(path.read_text())]


# ---- install -------------------------------------------------------------------------------------------------


def install_existing_launch(
    binary: Path,
    repository: Path,
    baseline: Baseline,
    block: OperatorBlock,
    kubeconfig: Path,
    evidence_env: Mapping[str, str],
    config_dir: Path,
    image: Mapping[str, str] | None = None,
    source_branch: tuple[str, str] | None = None,
) -> tuple[list[str], dict[str, str]]:
    """The production ``sdo-operator install-existing`` command restoring the baseline on the lane and its
    ``SDO_*`` environment: the benchmark profile, then the baseline's and the experiment's overlays (written to
    ``config_dir``), the settings' agent and the lane's evidence sink (``sink.install_env``). ``source_branch`` is the
    (URL, branch) of the remote SDO deploys from, when the experiment has one."""
    if not (
        evidence_env.get("SDO_EVIDENCE_HOST_PATH") or evidence_env.get("SDO_EVIDENCE_VOLUME")
    ) or not evidence_env.get("SDO_EVIDENCE_RUN_ID"):
        raise HookError("install-existing needs the lane's evidence sink and run ID")
    image = image or block.images()
    if not block.model:
        raise HookError("the operator block's settings need a model")
    args = [
        str(binary),
        "install-existing",
        "--repository",
        str(repository),
        "--namespace",
        baseline.namespace,
        "--control-namespace",
        baseline.control,
        "--application",
        baseline.app_name,
        "--controller-image",
        image["controller"],
        "--responder-image",
        image["responder"],
        "--script-image",
        image["script"],
        "--repository-pvc",
        REPOSITORY_PVC,
        "--credentials-secret",
        CREDENTIALS_SECRET,
        "--kubeconfig",
        str(kubeconfig),
    ]
    if source_branch is not None:
        args += ["--source-branch-url", source_branch[0], "--source-branch", source_branch[1]]
    files = [config.BENCH_PROFILE]
    config_dir.mkdir(parents=True, exist_ok=True)
    for name, overlay in (("baseline", baseline.config), ("experiment", block.effective_config())):
        if overlay:
            files.append(config.write_overlay(overlay, config_dir / f"{name}.yaml"))
    environment = config.operator_env(provider=block.provider, model=block.model, effort=block.effort)
    return [*args, *config.config_args(files)], {**environment, **evidence_env}


_run = run


def checkout_revision() -> str:
    return _run(["git", "rev-parse", "HEAD"], "git rev-parse").stdout.strip()


def load_images(cluster: str, wanted: list[str], log: Callable[[str], None], registry: Path | None = None) -> None:
    """Make the operator images available to the lane's nodes. With the host's registry script (``BENCH_REGISTRY``)
    each image is pushed once per host and nodes pull it on demand; without one, or when that fails, the images are
    loaded onto the worker nodes (all nodes when it has none); kind skips nodes that already hold the same image ID."""
    for image in wanted:
        if subprocess.run(["docker", "image", "inspect", image], capture_output=True, check=False).returncode != 0:
            raise HookError(f"image {image} does not exist on this host (build it with scripts/build_sdo_images.sh)")
    if registry is not None:
        try:
            _run(["bash", str(registry), "up"], "registry up", 300)
            _run(["bash", str(registry), "push", *wanted], "registry push", 1800)
            log(f"pushed {', '.join(wanted)} to the host registry")
            return
        except HookError as exc:
            log(f"host registry unavailable, falling back to loading the nodes: {exc}")
    nodes = _run(["kind", "get", "nodes", "--name", cluster], "kind get nodes").stdout.split()
    workers = [n for n in nodes if "worker" in n] or nodes
    if not workers:
        raise HookError(f"kind cluster {cluster} has no nodes")
    for image in wanted:
        _run(
            ["kind", "load", "docker-image", "--name", cluster, "--nodes", ",".join(workers), image],
            f"kind load {image}",
            1200,
        )
        log(f"loaded {image} on {','.join(workers)}")


def kind_cluster(env: Mapping[str, str]) -> str:
    """The lane's kind cluster; only a kind lane has one (an eks or vcluster lane answers an empty name)."""
    if sink.pull_mode(env):
        return env.get("SDOBENCH_KIND_CLUSTER", "")
    return _need(env, "SDOBENCH_KIND_CLUSTER")


def lane_registry_images(registry: Path | None, wanted: list[str], log: Callable[[str], None]) -> dict[str, str]:
    """The operator images of a lane whose nodes cannot be loaded (provider vcluster): each is pushed to the shared
    cluster's registry by the pinned sdobench checkout's ``registry.sh`` and named as every node pulls it
    (``registry.sh ref IMAGE``); returns image -> reference. There is no fallback."""
    if registry is None:
        raise HookError("a lane without nodes to load needs the host registry script (BENCH_REGISTRY)")
    for image in wanted:
        if subprocess.run(["docker", "image", "inspect", image], capture_output=True, check=False).returncode != 0:
            raise HookError(f"image {image} does not exist on this host (build it with scripts/build_sdo_images.sh)")
    _run(["bash", str(registry), "up"], "registry up", 300)
    _run(["bash", str(registry), "push", *wanted], "registry push", 1800)
    refs = {i: _run(["bash", str(registry), "ref", i], f"registry ref {i}", 60).stdout.strip() for i in wanted}
    log(f"pushed {', '.join(wanted)} to the shared registry: {', '.join(refs.values())}")
    return refs


def dev_mount_env(
    env: Mapping[str, str], block: OperatorBlock, binary: Path, log: Callable[[str], None]
) -> dict[str, str]:
    """For a ``dev_mount`` operator: project the checkout over the base images on the lane and return the ``SDO_*``
    variables that make the install mount it. Empty for an image-built operator."""
    if not block.dev_mount:
        return {}
    if sink.pull_mode(env):
        # no node directory: the tree is pushed into the evidence claim (push_dev_tree) and mounted from there
        return {"SDO_DEV_MOUNT": "1", "SDO_DEV_MOUNT_PATH": DEV_DIRECTORY, "SDO_DEV_MOUNT_CLAIM": sink.EVIDENCE_CLAIM}
    host, node = _need(env, "BENCH_EVIDENCE_HOST"), _need(env, "BENCH_EVIDENCE_NODE")
    started = time.monotonic()
    devtree.sync(Path.cwd(), Path(host) / DEV_DIRECTORY, binary)
    log(f"projected the checkout over the base images in {time.monotonic() - started:.1f}s")
    return {"SDO_DEV_MOUNT": "1", "SDO_DEV_MOUNT_PATH": f"{node}/{DEV_DIRECTORY}"}


def push_dev_tree(
    env: Mapping[str, str], kube: Kube, control: str, lane_dir: Path, binary: Path | None, log: Callable[[str], None]
) -> None:
    """Pull mode: project the checkout (and the operator binary, when given) into the lane's evidence claim, where the
    dev-mounted pods read it. The source directories are emptied in place first so running pods see the new files."""
    started = time.monotonic()
    stage = lane_dir / "dev-stage"
    shutil.rmtree(stage, ignore_errors=True)
    devtree.sync(Path.cwd(), stage / DEV_DIRECTORY, binary)
    wipe = [f"{DEV_DIRECTORY}/{rel}" for rel in devtree.PROJECTED if (stage / DEV_DIRECTORY / rel).is_dir()]
    try:
        sink.push_paths(kube.cmd, control, stage, [DEV_DIRECTORY], wipe=wipe)
    except sink.SinkError as exc:
        raise HookError(str(exc)) from exc
    log(f"pushed the checkout into the evidence claim in {time.monotonic() - started:.1f}s")


def clone_baseline(baseline: Baseline, repo: Path) -> str:
    """Clone the baseline bundle's branch into ``repo`` as ``main`` with no remote; returns HEAD."""
    shutil.rmtree(repo, ignore_errors=True)
    repo.parent.mkdir(parents=True, exist_ok=True)
    bundle = baseline.path(baseline.bundle)
    _run(["git", "clone", "-q", "-b", baseline.branch, str(bundle), str(repo)], "git clone baseline")
    _run(["git", "-C", str(repo), "checkout", "-q", "-B", "main"], "git checkout main")
    _run(["git", "-C", str(repo), "remote", "remove", "origin"], "git remote remove")
    head = _run(["git", "-C", str(repo), "rev-parse", "HEAD"], "git rev-parse").stdout.strip()
    if head != baseline.commit:
        raise HookError(f"baseline clone is at {head[:12]}, baseline.json says {baseline.commit[:12]}")
    return head


def pull_evidence(env: Mapping[str, str], kube: Kube, control: str) -> None:
    """Copy the lane's evidence claim into the host sink directory (pull mode only)."""
    sink.pull_run_dir(env, kube.cmd, control)


def remove_operator(kube: Kube, control: str, log: Callable[[str], None], env: Mapping[str, str] | None = None) -> None:
    """Delete the control namespace first, waiting until it is gone (its Pods get SIGTERM, so the evidence sidecar
    runs its final pass), then the cluster grant install-existing made for it. A pull-mode lane (``env``) stops the
    operator's workloads first, copies the evidence claim out and only then deletes the namespace that holds it."""
    if env is not None and sink.pull_mode(env):
        has_ns = subprocess.run(kube.cmd("get", "namespace", control), capture_output=True, timeout=60, check=False)
        if has_ns.returncode == 0:
            _run(
                kube.cmd(
                    "-n", control, "delete", "deployments,jobs,statefulsets", "--all", "--wait=true", "--timeout=600s"
                ),
                f"stop the operator in {control}",
                660,
            )
            try:
                pull_evidence(env, kube, control)
                log(f"pulled the evidence of {control} into the host sink")
            except sink.SinkError as exc:
                log(f"evidence pull failed (the namespace is deleted anyway): {exc}")
    _run(
        kube.cmd("delete", "namespace", control, "--ignore-not-found", "--wait=true", "--timeout=600s"),
        f"delete namespace {control}",
        660,
    )
    grant = f"sdo-admin-{control}"
    for kind in ("clusterrolebinding", "clusterrole"):
        _run(kube.cmd("delete", kind, grant, "--ignore-not-found"), f"delete {kind} {grant}", 120)
    log(f"removed {control} and {grant}")


# ---- verbs ---------------------------------------------------------------------------------------------------


def check(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    try:
        baseline = _baseline(_operator(env))
        if why := baseline_problem(baseline, _need(env, "SDOBENCH_NAMESPACE")):
            raise HookError(why)
    except HookError as exc:
        out(" ".join(str(exc).split()))
        return 1
    out(f"ok: baseline {baseline.commit[:12]} for {baseline.namespace}")
    return 0


class PhaseTimer:
    """Prints how long each phase of a hook took (``prepare phase: <name> <s>s (total <s>s)``), so the hook log of a
    slow prepare shows which phase it was in without file timestamps."""

    def __init__(self, out: Callable[[str], None], clock: Callable[[], float] = time.monotonic) -> None:
        self._out, self._clock = out, clock
        self._began = self._last = clock()

    def mark(self, name: str) -> None:
        now = self._clock()
        self._out(f"prepare phase: {name} {now - self._last:.0f}s (total {now - self._began:.0f}s)")
        self._last = now


def prepare(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    timer = PhaseTimer(out)
    try:
        evidence_env = sink.install_env(env)
    except sink.SinkError as exc:
        raise HookError(str(exc)) from exc
    block = _operator(env)
    baseline = _baseline(block)
    namespace = _need(env, "SDOBENCH_NAMESPACE")
    if why := baseline_problem(baseline, namespace):
        raise HookError(why)
    if not block.model:
        raise HookError("the operator block's settings need a model")
    lane_dir = Path(_need(env, "BENCH_LANE_DIR")).resolve()
    kubeconfig = Path(_need(env, "KUBECONFIG")).resolve()
    cluster = kind_cluster(env)
    revision = checkout_revision()
    if not (revision.startswith(block.revision) or block.revision.startswith(revision)):
        raise HookError(f"the hooks checkout is at {revision[:12]}, the operator block pins {block.revision}")
    lane_dir.mkdir(parents=True, exist_ok=True)
    # (a, b) the live app's plain pack, identical to the render the baseline's memory was made on
    source = live_pack(env, Path(_need(env, "BENCH_PACK")), lane_dir / "plain-pack")
    reference = plain_docs(baseline.path(baseline.render).read_text())
    if why := render_difference(pack_docs(source), reference):
        raise HookError(why)
    out("render identical to the baseline's")
    timer.mark("live render checked")
    # (c) the attached pack the runs use
    shutil.rmtree(lane_dir / "pack", ignore_errors=True)
    attached = write_attached_pack(source, lane_dir / "pack").resolve()
    # (d) the operator binary of the pinned checkout
    binary = build_operator(Path.cwd(), lane_dir / "bin" / "sdo-operator")
    dev_env = dev_mount_env(env, block, binary, out)
    timer.mark("operator binary built")
    # (e) the operator images on the workers
    image = block.images()
    registry = Path(env["BENCH_REGISTRY"]) if env.get("BENCH_REGISTRY") else None
    registry = registry if registry is not None and registry.is_file() else None
    pulled = sink.pull_mode(env)
    volume_env: dict[str, str] = {}
    kube = _kube(env)
    if eks.is_eks(env):
        if why := eks.storage_problem(
            json.loads(_run(kube.cmd("get", "storageclass", "-o", "json"), "storageclasses").stdout)
        ):
            raise HookError(why)
        lane = eks.lane_from_env(env, kube.cmd)
        refs = eks.pin_operator_images(lane, image, out)
        # the evidence pods pull this from docker.io otherwise (anonymous pulls are limited per address)
        eks.publish_images(lane, [sink.PULL_IMAGE], out)
        image = {name: refs[tag] for name, tag in image.items()}
    elif pulled:
        refs = lane_registry_images(registry, list(image.values()), out)
        image = {name: refs[tag] for name, tag in image.items()}
    else:
        load_images(cluster, [image["controller"], image["responder"], image["script"]], out, registry=registry)
    if (
        subprocess.run(
            kube.cmd("get", "namespace", baseline.control), capture_output=True, timeout=60, check=False
        ).returncode
        == 0
    ):
        # A previous attempt left an operator: start over from the baseline.
        remove_operator(kube, baseline.control, out, env)
    # (f) namespaces, credentials by file reference, node image digest names
    cfg = InstallConfig(
        pack=source.root,
        work=lane_dir,
        namespace=namespace,
        control_namespace=baseline.control,
        objective=baseline.objective or "restored from baseline",
        controller_image=image["controller"],
        responder_image=image["responder"],
        operator_binary=binary.resolve(),
        kubeconfig=kubeconfig,
        auth_file=block.auth_file.resolve(),
        provider=block.provider,
        model=block.model,
        effort=block.effort,
        kind_cluster=cluster,
        operation_id="bench-restore",
    )
    if not cfg.auth_file.is_file():
        raise HookError(f"agent credentials file {cfg.auth_file} is missing")
    provision_namespaces(cfg)
    timer.mark("operator images placed, namespaces made")
    if pulled:
        # no node holds the app's images by tag: they are pulled from their registries, nothing to declare
        nodes = json.loads(_run(kube.cmd("get", "nodes", "-o", "json"), "nodes", 120).stdout)
        try:
            volume_node = sink.volume_node(nodes, _need(env, "BENCH_LANE"))
        except sink.SinkError as exc:
            raise HookError(str(exc)) from exc
        volume_env["SDO_VOLUME_NODE"] = volume_node
        out(f"the lane's volumes live on {volume_node}")
        _run(
            kube.cmd("apply", "-f", "-"),
            "evidence claim",
            120,
            input=json.dumps(sink.claim_manifest(baseline.control, volume_node)),
        )
        if block.dev_mount:
            push_dev_tree(env, kube, baseline.control, lane_dir, binary, out)
    else:
        for line in declare_node_images(cfg, images(source.manifests())):
            out(f"declared {line}")
    # (g) the baseline memory as the accepted repository
    memory = clone_baseline(baseline, lane_dir / "app")
    # the memory's own render (instrumentation) is what must be running when the operator adopts the app
    if apply_memory_render(_kube(env), namespace, lane_dir / "app", reference, out):
        out("memory render applied")
    timer.mark("evidence claim, dev tree, baseline memory")
    # (g2) the remote branch SDO deploys from, when the experiment pushes engineers' commits to one
    branch_url: tuple[str, str] | None = None
    if block.source_branch is not None:
        values = source_branch_values(kubeconfig, namespace, baseline.control, image, lane_dir / "app")
        _run(["sh", "-c", block.source_branch.command("down", values)], "source branch down", 300)
        branch_url = source_branch_up(block.source_branch, values, lane_dir)
        out(f"source branch {branch_url[1]} at {branch_url[0]}")
    # (h) production restore: install-existing, history kept, no install-time agents
    args, launch_env = install_existing_launch(
        binary.resolve(),
        lane_dir / "app",
        baseline,
        block,
        kubeconfig,
        {**evidence_env, **dev_env, **volume_env},
        lane_dir / "sdo-config",
        image,
        branch_url,
    )
    (lane_dir / "install-existing-args.json").write_text(json.dumps(args, indent=1) + "\n")
    (lane_dir / "install-existing-env.json").write_text(json.dumps(launch_env, indent=1, sort_keys=True) + "\n")
    with (
        (lane_dir / "install-existing.json").open("w") as receipt,
        (lane_dir / "install-existing.log").open("w") as log,
    ):
        rc = subprocess.run(
            args, stdout=receipt, stderr=log, timeout=1500, check=False, env={**os.environ, **launch_env}
        ).returncode
    if env.get("BENCH_OUT"):
        bench_out = Path(env["BENCH_OUT"])
        bench_out.mkdir(parents=True, exist_ok=True)
        for name in (
            "install-existing-args.json",
            "install-existing-env.json",
            "install-existing.json",
            "install-existing.log",
        ):
            shutil.copy2(lane_dir / name, bench_out / name)
    timer.mark("install-existing")
    if rc != 0:
        tail = (lane_dir / "install-existing.log").read_text()[-300:].strip().replace("\n", " ")
        raise HookError(f"install-existing exited {rc}: {tail}")
    # the adoption restarted the app: wait for it, then bring back the pack's seeded data (when it has a seed script)
    if source.app().get("seed"):
        wait_rollouts(kube, namespace)
        run_seed(source, env)
        out("app reseeded")
    # install-existing returns before the controller runs: the reset waits for its start-up to end, then for the ack.
    timer.mark("app rollouts and seed")
    reset = reset_when_started(
        kube,
        binary.resolve(),
        baseline.control,
        kubeconfig,
        on_started=lambda: timer.mark("controller started"),
    )
    out(f"incidents reset: generation {reset.get('generation')}")
    timer.mark("incidents reset")
    (lane_dir / PREPARED_RECORD).write_text(
        json.dumps(
            {
                "revision": revision,
                "memory": memory,
                "compiled": devtree.fingerprint(Path.cwd()),
                "contracts": devtree.contracts_snapshot(Path.cwd()),
            }
        )
        + "\n"
    )
    if block.seed is not None:
        # A claim that fell back to a full build still runs on the seed's memory and settings. The controller has not
        # finished its start-up period yet (it is recorded once it has seen the app healthy): wait for it first.
        if why := wait_idle(_kube(env), control_namespace(env), PREPARE_IDLE_WAIT_S):
            raise HookError(f"the operator is not idle before the seed: {why}")
        memory = seed_lane(env, block, out)
    out(json.dumps({"pack": str(attached), "operator_version": revision, "memory": memory}))
    return 0


SEED_TIMEOUT_S = 900


def run_seed(pack: SourcePack, env: Mapping[str, str]) -> bool:
    """The pack's own seed script (``seed:`` in its app.yaml), run against the lane's app: an operator that adopts
    the app re-deploys it, and stores that keep their data in memory come back empty. True when one ran."""
    seed = pack.app().get("seed")
    if not seed:
        return False
    script = (pack.root / str(seed)).resolve()
    if not script.is_file():
        raise HookError(f"the pack's seed script {seed} is missing")
    seed_env = {
        **os.environ,
        "NAMESPACE": _need(env, "SDOBENCH_NAMESPACE"),
        "KUBE_CONTEXT": env.get("SDOBENCH_KUBE_CONTEXT", ""),
        "KIND_CLUSTER": env.get("SDOBENCH_KIND_CLUSTER", ""),
        "KUBECONFIG": env.get("KUBECONFIG", ""),
    }
    if env.get("SDOBENCH_ENTRY_HOST"):
        seed_env["SDOBENCH_ENTRY_HOST"] = env["SDOBENCH_ENTRY_HOST"]
    proc = subprocess.run(
        [str(script)],
        cwd=pack.root,
        env=seed_env,
        capture_output=True,
        text=True,
        timeout=SEED_TIMEOUT_S,
        check=False,
    )
    if proc.returncode != 0:
        raise HookError(f"seed script {seed} exited {proc.returncode}: {(proc.stderr or proc.stdout).strip()[-300:]}")
    return True


def apply_memory_render(
    kube: Kube, namespace: str, memory: Path, reference: list[dict[str, Any]], log: Callable[[str], None]
) -> bool:
    """An onboarding memory may carry an instrumented render (``k8s/render.yaml``: a metrics ConfigMap, annotations)
    that differs from the install render the lane was deployed from. SDO adopts what is running, so the lane must run
    the memory's own render before the operator is installed; apply it and wait for the rollouts. True when applied."""
    path = memory / "k8s" / "render.yaml"
    if not path.is_file():
        return False
    docs = plain_docs(path.read_text())
    if not render_difference(docs, reference):
        return False
    log(f"applying the memory's render ({render_difference(docs, reference)})")
    # The Jobs of the render are the deployer's to run (a memory made for a series of releases carries the release's
    # migration Job): adoption applies what runs, and a Job already in the namespace is immutable.
    _run(
        kube.cmd("-n", namespace, "apply", "--server-side", "--force-conflicts", "-f", "-"),
        "apply the memory's render",
        600,
        input=yaml.safe_dump_all(docs, sort_keys=False),
    )
    wait_rollouts(kube, namespace)
    return True


def wait_rollouts(kube: Kube, namespace: str, timeout_s: int = 600) -> None:
    """Every Deployment and StatefulSet of the app namespace finished rolling out (the adoption re-deploys them)."""
    for kind in ("deployment", "statefulset"):
        listed = _run(kube.cmd("-n", namespace, "get", kind, "-o", "name"), f"list {kind}", 120).stdout
        for name in listed.split():
            _run(
                kube.cmd("-n", namespace, "rollout", "status", name, f"--timeout={timeout_s}s"),
                "rollout",
                timeout_s + 60,
            )


RESET_TIMEOUT = "2m"


def _binary(env: Mapping[str, str]) -> Path:
    """The ``sdo-operator`` prepare built into the lane directory."""
    binary = Path(_need(env, "BENCH_LANE_DIR")) / "bin" / "sdo-operator"
    if not binary.is_file():
        raise HookError(f"{binary} missing: the lane was not prepared")
    return binary.resolve()


def reset_incidents(binary: Path, control: str, kubeconfig: Path | None) -> dict[str, Any]:
    """``sdo-operator incidents reset``: the operator closes any open incident as RESET (no learning
    credit, memory untouched). Returns its JSON receipt; raises unless the controller acknowledged it."""
    args = [str(binary), "incidents", "reset", "--control-namespace", control, "--timeout", RESET_TIMEOUT]
    if kubeconfig is not None:
        args += ["--kubeconfig", str(kubeconfig)]
    proc = subprocess.run(args, capture_output=True, text=True, timeout=300, check=False)
    lines = [line for line in proc.stdout.splitlines() if line.strip()]
    try:
        receipt = json.loads(lines[-1]) if lines else {}
    except json.JSONDecodeError:
        receipt = {}
    if proc.returncode != 0 or not receipt.get("acknowledged"):
        why = (proc.stderr or proc.stdout).strip()[-300:]
        raise HookError(f"incidents reset not acknowledged (exit {proc.returncode}): {why}")
    return receipt


RESET_PATIENCE_S = 5 * 60.0
# The controller reads reset requests from its main loop, which it enters only after a synchronous start-up
# (informer sync, state baseline, the prober's warm-up of every health probe, the first evaluation). That took
# 15-18 minutes on a loaded host, so the wait is for that start-up to end, bounded well above it.
CONTROLLER_START_PATIENCE_S = 30 * 60.0
CONTROLLER_START_POLL_S = 10.0
#: How long a reset of a used lane waits for a controller it just resumed (left stopped by a failed swap or reset) to
#: finish starting. A controller that was running gets RESET_PATIENCE_S: a dead one must fail the reset sooner than
#: the 19 min a rebuild takes. (Worst case of a failed reset pass: about 7 min dead, about 22 min resumed and dead.)
RESET_START_PATIENCE_S = 15 * 60.0


def wait_controller_started(
    kube: Kube,
    control: str,
    patience: float = CONTROLLER_START_PATIENCE_S,
    sleep: Callable[[float], None] = time.sleep,
    clock: Callable[[], float] = time.monotonic,
) -> float:
    """Wait until the controller has finished starting, seconds waited. The controller writes its state ConfigMap
    after its start-up evaluation and before it serves resets, so the ConfigMap is the ready signal; the pod's Ready
    condition holds from the container's first second and says nothing. Raises with where the controller is when
    ``patience`` runs out."""
    start = clock()
    while True:
        try:
            if kube.state(control) is not None:
                return clock() - start
        except (subprocess.SubprocessError, json.JSONDecodeError, OSError):
            pass  # a transient kubectl failure is the same as not yet
        if clock() - start > patience:
            break
        sleep(CONTROLLER_START_POLL_S)
    try:
        ready = "Ready" if kube.controller_ready(control) else "not Ready"
        tail = kube.controller_log_tail(control).strip().replace("\n", " | ") or "no log lines"
    except (subprocess.SubprocessError, OSError, HookError) as exc:
        ready, tail = "unknown", f"controller read failed: {exc}"
    raise HookError(
        f"controller in {control} did not finish starting within {patience / 60:.0f}m: no state ConfigMap "
        f"{STATE_CONFIGMAP}; pod {ready}; last log: {tail[-400:]}"
    )


def reset_when_started(
    kube: Kube,
    binary: Path,
    control: str,
    kubeconfig: Path | None,
    start_patience: float = CONTROLLER_START_PATIENCE_S,
    patience: float = RESET_PATIENCE_S,
    sleep: Callable[[float], None] = time.sleep,
    clock: Callable[[], float] = time.monotonic,
    on_started: Callable[[], None] = lambda: None,
) -> dict[str, Any]:
    """``reset_when_running`` once the controller has finished starting: asking earlier only burns a 2-minute
    acknowledgement wait per request, and a controller that needs longer than the retries last fails the lane.
    ``on_started`` is called when the start-up has ended, before the reset is asked for."""
    wait_controller_started(kube, control, start_patience, sleep, clock)
    on_started()
    return reset_when_running(binary, control, kubeconfig, patience, sleep, clock)


def reset_when_running(
    binary: Path,
    control: str,
    kubeconfig: Path | None,
    patience: float = RESET_PATIENCE_S,
    sleep: Callable[[float], None] = time.sleep,
    clock: Callable[[], float] = time.monotonic,
) -> dict[str, Any]:
    """``reset_incidents`` tried again until the controller acknowledges (at most ``patience``)."""
    start = clock()
    while True:
        try:
            return reset_incidents(binary, control, kubeconfig)
        except HookError:
            if clock() - start > patience:
                raise
        sleep(15.0)


def after_inject(env: Mapping[str, str]) -> bool:
    """Whether this ``idle`` call comes after the run's inject (settle, the window end) rather than before it (the
    inject gate). The bench names the cell's own incident only in settle; ``watch`` starts only after the inject and
    records its run, which the gate's own call (``BENCH_RUN`` set to the next run) never matches."""
    if env.get(OWN_DETECTED_ENV) or settle_work_only(env):
        return True
    lane = env.get("BENCH_LANE_DIR")
    if not lane:
        return False
    try:
        record = json.loads((Path(lane) / INJECTED_RECORD).read_text())
    except (OSError, ValueError):
        return False
    run = env.get("BENCH_RUN", "")
    return isinstance(record, dict) and (not run or record.get("run") == run)


def settle_work_only(env: Mapping[str, str]) -> bool:
    """Whether the workload ended its own incident wait for this run (``SETTLE_WORK_ONLY_RECORD``)."""
    lane = env.get("BENCH_LANE_DIR")
    return bool(lane) and (Path(lane) / SETTLE_WORK_ONLY_RECORD).is_file()


def mark_injected(env: Mapping[str, str]) -> None:
    lane = env.get("BENCH_LANE_DIR")
    if lane:
        record = {"run": env.get("BENCH_RUN", ""), "since": _now()}
        (Path(lane) / INJECTED_RECORD).write_text(json.dumps(record) + "\n")


def end_run(env: Mapping[str, str]) -> None:
    """A run or lane boundary: the next ``idle`` is an inject gate again, with its own store-baseline wait."""
    lane = env.get("BENCH_LANE_DIR")
    if lane:
        (Path(lane) / INJECTED_RECORD).unlink(missing_ok=True)
        (Path(lane) / SETTLE_WORK_ONLY_RECORD).unlink(missing_ok=True)
    clear_baseline_wait(env)


def idle(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    control = control_namespace(env)
    kube = _kube(env)
    # Nothing to wait for: the bench's teardown stops waiting on "gone:" (it exits 1 so an older bench never reads it
    # as idle).
    if gone := kube.operator_gone(control):
        out(f"gone: operator already gone ({gone})")
        return 1
    try:
        ready = kube.controller_ready(control)
        state, updated = kube.state_configmap(control)
    except (subprocess.SubprocessError, json.JSONDecodeError, OSError) as exc:
        out(f"error: controller read failed: {exc}")
        return 1
    teardown = env.get(IDLE_FOR_ENV) == IDLE_FOR_TEARDOWN
    # A teardown's idle, and a settle after a workload that waited for its own incident (and recorded it), ask only
    # whether work has stopped: an open incident nobody works on stays open until its alerts clear or a human resets it.
    work_only = teardown or settle_work_only(env)
    # No log yet: baselines are judged by the second verdict, after the log read an otherwise idle controller earns.
    why = idle_verdict(state, updated, ready, datetime.now(UTC), baselines=False, incident=not work_only)
    # Store baselines gate only the inject: after it, settle and the window end need idle twice in a row, which a
    # store whose baseline the fault reset (it re-promotes only later) would never give. A teardown's idle needs them
    # no more: the operator is about to be deleted.
    if not why and not after_inject(env) and not teardown:
        # Only an otherwise idle controller is worth the full log read the baselines need.
        try:
            log = controller_log(kube, control)
        except (subprocess.SubprocessError, OSError) as exc:
            out(f"error: controller log read failed: {exc}")
            return 1
        why = idle_verdict(state, updated, ready, datetime.now(UTC), controller_log=log)
        if why.startswith(BASELINE_BLIND) and baseline_wait_expired(env, why):
            why = ""
        elif not why:
            clear_baseline_wait(env)
    if why:
        out(why)
        return 1
    record_prepared_state(env, kube, control)
    out("idle")
    return 0


def _workload_images(docs: list[dict[str, Any]]) -> dict[str, list[str]]:
    """``Kind/name`` -> the sorted image references (init containers too) of each controller of ``docs``."""
    out: dict[str, list[str]] = {}
    for doc in docs:
        if doc.get("kind") not in ("Deployment", "StatefulSet", "DaemonSet"):
            continue
        spec = ((doc.get("spec") or {}).get("template") or {}).get("spec") or {}
        out[f"{doc['kind']}/{doc['metadata']['name']}"] = sorted(
            str(c.get("image", "")) for c in [*spec.get("initContainers", []), *spec.get("containers", [])]
        )
    return out


def start_problems(
    prepared: Mapping[str, str] | None,
    current: Mapping[str, str],
    not_quiet: str,
    wanted_images: Mapping[str, list[str]],
    live_images: Mapping[str, list[str]],
) -> list[str]:
    """Why a lane is not what a fresh install is when a run starts ("" list: it is). The memory's accepted repository
    is the prepared one (``wipe_problems``), no incident is open and no closure or reflection is pending
    (``not_quiet`` is the idle verdict's reason), and every workload runs the images of the release the memory was made
    for."""
    problems = [] if prepared is None else wipe_problems(prepared, current)
    if prepared is None:
        problems.append("the lane has no recorded prepared state")
    if not_quiet:
        problems.append(f"the operator is not quiet: {not_quiet}")
    for name, images_wanted in sorted(wanted_images.items()):
        if name not in live_images:
            problems.append(f"{name} is not running")
        elif live_images[name] != images_wanted:
            problems.append(
                f"{name} runs {', '.join(live_images[name])}, the base release has {', '.join(images_wanted)}"
            )
    return problems


def verify_start(env: Mapping[str, str]) -> list[str]:
    """The checks of ``start_problems`` against the live lane: the proof that a lane reset in place (or just built)
    starts a run from the state a fresh install has. The base release is the memory's own render in the lane directory
    (``app/k8s/render.yaml``), which is what ``prepare`` applied to the app."""
    lane_dir = Path(_need(env, "BENCH_LANE_DIR")).resolve()
    kube, control = _kube(env), control_namespace(env)
    record = json.loads((lane_dir / PREPARED_RECORD).read_text())
    state, updated = kube.state_configmap(control)
    quiet = idle_verdict(state, updated, kube.controller_ready(control), datetime.now(UTC), baselines=False)
    live = json.loads(
        _run(
            kube.cmd(
                "-n", _need(env, "SDOBENCH_NAMESPACE"), "get", "deployments,statefulsets,daemonsets", "-o", "json"
            ),
            "workloads",
            120,
        ).stdout
    )["items"]
    render = lane_dir / "app" / "k8s" / "render.yaml"
    wanted = _workload_images(plain_docs(render.read_text())) if render.is_file() else {}
    return start_problems(record.get("state"), repository_state(kube, control), quiet, wanted, _workload_images(live))


def verify_start_verb(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    problems = verify_start(env)
    out(json.dumps({"ok": not problems, "problems": problems}))
    return 1 if problems else 0


def baseline_wait_expired(env: Mapping[str, str], why: str, now: datetime | None = None) -> bool:
    """Whether the pre-inject gate has waited ``BASELINE_WAIT_MAX_S`` for store baselines. The first hold is
    recorded in the lane directory; once the bound passes, the missing stores are noted (``no-baseline.json``, also in
    ``BENCH_OUT``) and the gate lets the inject go, so a memory whose baselines never promote does not stall forever.
    An expired wait stays expired (every later poll is idle, as a gate that needs idle for a span requires) until
    the stores are promoted or the run ends (``end_run``)."""
    lane = env.get("BENCH_LANE_DIR")
    if not lane:
        return False
    now = now or datetime.now(UTC)
    path = Path(lane) / BASELINE_WAIT_RECORD
    try:
        since = _parse_time(json.loads(path.read_text()).get("since"))
    except (OSError, ValueError, AttributeError):
        since = None
    if since is None:
        path.write_text(json.dumps({"since": now.strftime("%Y-%m-%dT%H:%M:%SZ")}) + "\n")
        return False
    if (now - since).total_seconds() < BASELINE_WAIT_MAX_S:
        return False
    note = (
        json.dumps(
            {
                "since": since.strftime("%Y-%m-%dT%H:%M:%SZ"),
                "gave_up": now.strftime("%Y-%m-%dT%H:%M:%SZ"),
                "reason": why,
            }
        )
        + "\n"
    )
    (Path(lane) / BASELINE_MISSING_RECORD).write_text(note)
    if env.get("BENCH_OUT"):
        try:
            Path(env["BENCH_OUT"]).mkdir(parents=True, exist_ok=True)
            (Path(env["BENCH_OUT"]) / BASELINE_MISSING_RECORD).write_text(note)
        except OSError:
            pass
    return True


def clear_baseline_wait(env: Mapping[str, str]) -> None:
    lane = env.get("BENCH_LANE_DIR")
    if lane:
        (Path(lane) / BASELINE_WAIT_RECORD).unlink(missing_ok=True)


def record_prepared_state(env: Mapping[str, str], kube: Kube, control: str) -> None:
    """The first idle after ``prepare`` is the operator finished starting: note the accepted repository as it is
    then, what ``swap`` later asserts. Best effort: without it ``swap`` refuses."""
    lane = env.get("BENCH_LANE_DIR")
    if not lane or not (Path(lane) / PREPARED_RECORD).is_file():
        return
    path = Path(lane) / PREPARED_RECORD
    try:
        record = json.loads(path.read_text())
        if "state" not in record:
            record["state"] = repository_state(kube, control)
            path.write_text(json.dumps(record) + "\n")
    except (OSError, ValueError, subprocess.SubprocessError, HookError):
        return


def watch(env: Mapping[str, str]) -> int:
    """The observer only: the evidence sink carries the transcripts, so no snapshot is sealed on the PVC."""
    mark_injected(env)
    argv = ["--control-namespace", control_namespace(env)]
    fault = env.get("BENCH_FAULT", "none")
    if fault and fault != "none":
        argv += ["--fault", fault]
    block = _operator(env) if env.get("BENCH_OPERATOR") else None
    if block is not None and block.harness_page is not None:
        argv += [
            "--page",
            json.dumps(asdict(block.harness_page)),
            "--page-pack",
            _need(env, "BENCH_PACK"),
            "--page-namespace",
            _need(env, "SDOBENCH_NAMESPACE"),
        ]
    elif fault and fault != "none" and (block is None or block.fallback_page):
        argv += [
            "--fallback-page-after",
            str(block.fallback_page_seconds if block is not None else page.DEFAULT_FALLBACK_SECONDS),
            "--page-namespace",
            _need(env, "SDOBENCH_NAMESPACE"),
        ]
    return observe.main(argv)


def collect_page(run: Path, state: dict[str, Any]) -> observe.PageEvidence:
    # Collect runs after SDOBench writes record.json, including on pins without
    # the live traffic stream. The run directory holds this attempt only.
    record = cellevidence.read_json_object(run / "record.json")
    inject_at = (record.get("lifecycle") or {}).get("inject_at")
    for path in sorted((run / "exec").glob(f"*/{observe.PAGE_EVIDENCE}")):
        watched = cellevidence.read_json_object(path)
        if watched and (inject_at is None or watched.get("inject_at") == inject_at):
            paging = observe.PageEvidence(**watched)
            break
    else:
        paging = observe.PageEvidence(inject_at=inject_at)
    paging.observe(state)
    return paging


#: How long ``collect`` has when the platform does not say (``BENCH_VERB_LIMIT_SECONDS``: it kills the hook then).
COLLECT_LIMIT_S = 600.0
#: By what share of the limit each part of ``collect`` has ended at the latest: what a part leaves unused is
#: the later ones'. What is left after the last capture writes the manifest, then resets the operator (``reset``).
COLLECT_BY = {
    "memory": 0.10,
    "state": 0.125,
    "fallback-inbox": 0.16,
    "logs": 0.23,
    "evidence": 0.45,
    "view": 0.48,
    "build": 0.50,
    "host-load": 0.51,
    "observability": 0.76,
    "reset": 0.97,
}
#: The time a part that comes after an overrun still gets.
COLLECT_PART_MIN_S = 5.0


class PartDeadlineError(BaseException):
    """A part of collect is out of time. Not an ``Exception``: a part that survives its own failures must end too."""


def bounded_part(seconds: float, step: Callable[[], str]) -> str:
    """``step()``, ended with ``PartDeadlineError`` after ``seconds`` wherever it is (its command is killed)."""
    if threading.current_thread() is not threading.main_thread():
        return step()

    def fire(*_: object) -> None:
        raise PartDeadlineError(f"not done within its {seconds:.0f} s")

    handler = signal.signal(signal.SIGALRM, fire)
    earlier, _ = signal.setitimer(signal.ITIMER_REAL, seconds)
    try:
        return step()
    finally:
        signal.setitimer(signal.ITIMER_REAL, earlier)
        signal.signal(signal.SIGALRM, handler)


def collect(
    env: Mapping[str, str],
    out: Callable[[str], None] = _print,
    clock: Callable[[], float] = time.monotonic,
) -> int:
    """Everything the run's evidence needs, best effort, then the manifest that says what is missing. Every part ends by
    its share of the platform's limit (``COLLECT_BY``), so the manifest is always written; until it is, the one on disk
    says ``collect did not finish``."""
    dest = Path(_need(env, "BENCH_OUT")).resolve()
    dest.mkdir(parents=True, exist_ok=True)
    cellevidence.write_unfinished(dest.parent)
    (dest / "collect.json").unlink(
        missing_ok=True
    )  # an earlier collect's: this one is not done until it writes its own
    control = control_namespace(env)
    kube = _kube(env)
    parts: dict[str, str] = {}
    began = clock()
    limit = float(env.get("BENCH_VERB_LIMIT_SECONDS") or COLLECT_LIMIT_S)

    def remaining(name: str) -> float:
        return max(began + COLLECT_BY[name] * limit - clock(), COLLECT_PART_MIN_S)

    def part(name: str, step: Callable[[], str]) -> None:
        try:
            parts[name] = bounded_part(remaining(name), step) or "ok"
        except (Exception, PartDeadlineError) as exc:  # best effort: every part runs and records its own failure
            parts[name] = f"error: {exc}"[:400]

    def memory() -> str:
        if not kube.copy_memory(control, dest / "memory"):
            raise HookError("no accepted memory copied")
        return "ok"

    def state() -> str:
        value, updated = kube.state_configmap(control)
        if value is None:
            raise HookError("no controller state")
        (dest / "controller-state.json").write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")
        return f"ok (updated {updated.isoformat() if updated else 'unknown'})"

    def logs() -> str:
        pod = kube.controller_pod(control)
        args = ["-n", control, "logs", pod, "-c", CONTROLLER_CONTAINER]
        if env.get("BENCH_INTERVAL_START"):
            args.append(f"--since-time={env['BENCH_INTERVAL_START']}")
        with (dest / "controller.log").open("w") as f:
            proc = subprocess.run(
                kube.cmd(*args), stdout=f, stderr=subprocess.PIPE, text=True, timeout=300, check=False
            )
        if proc.returncode != 0:
            raise HookError(proc.stderr.strip()[-300:])
        return "ok"

    def evidence() -> str:
        if sink.pull_mode(env):
            pull_evidence(env, kube, control)
        copied = sink.copy_interval(
            sink.host_run_dir(env),
            dest / "evidence",
            sink.parse_time(env.get("BENCH_INTERVAL_START")),
            sink.parse_time(env.get("BENCH_INTERVAL_END")),
        )
        summary = copied.summary()
        (dest / "transcripts.json").write_text(json.dumps(summary, indent=2) + "\n")
        counts = f"{len(copied.incidents)} incidents, {copied.tasks} tasks, {summary['rollouts']} rollouts"
        if summary["missing"]:
            raise HookError(f"transcripts missing: {len(summary['missing'])} ({counts})")
        return f"ok ({counts})"

    part("memory", memory)
    part("state", state)
    paging = collect_page(dest.parent, cellevidence.read_json_object(dest / "controller-state.json"))
    if paging.fallback_id or any(episode.fallback_id for episode in paging.episodes):
        # Remove a pending page too, so a delayed admission cannot cross into
        # the next row after its incident reset.
        def remove_fallback() -> str:
            _run(
                kube.cmd("-n", control, "delete", "configmap", page.INBOX, "--ignore-not-found"),
                "delete fallback inbox",
                60,
            )
            return "ok"

        part("fallback-inbox", remove_fallback)
    part("logs", logs)
    part("evidence", evidence)

    def dashboard() -> str:
        value = view.write(dest)
        return f"ok ({len(value['events'])} events, {len(value['panels'])} panels)"

    part("view", dashboard)

    def build_identity() -> str:
        block = _operator(env)
        baseline = _baseline(block)
        capture.write_build(
            dest,
            {
                "sdo_revision": checkout_revision(),
                "operator_image_tag": block.image_tag,
                "baseline_commit": baseline.commit,
                "memory_seed_commit": baseline.commit,
            },
        )
        return "ok"

    part("build", build_identity)
    part("host-load", lambda: capture.write_host_load(dest, _now))

    def observability() -> str:
        lane_dir = Path(_need(env, "BENCH_LANE_DIR"))
        receipt = capture.capture_all(
            kube.cmd,
            control,
            _need(env, "SDOBENCH_NAMESPACE"),
            dest,
            env.get("BENCH_INTERVAL_START", ""),
            env.get("BENCH_INTERVAL_END", ""),
            since=capture.capture_plan(lane_dir).since,
            seconds=remaining("observability") * 0.95,
        )
        bad = sorted(k for k in cellevidence.CAPTURES if receipt.get(k, {}).get("status") == "error")
        if bad:
            raise HookError("observability capture failed: " + ", ".join(f"{k}: {receipt[k]['detail']}" for k in bad))
        capture.mark_captured(lane_dir, receipt["window"][1])
        return "ok " + ", ".join(f"{k}={receipt[k]['status']}" for k in cellevidence.CAPTURES)

    part("observability", observability)

    def write_collect_json() -> None:
        summary = {
            "control_namespace": control,
            "run": env.get("BENCH_RUN", ""),
            "fault": env.get("BENCH_FAULT", ""),
            "interval": [env.get("BENCH_INTERVAL_START", ""), env.get("BENCH_INTERVAL_END", "")],
            "collected_at": _now(),
            "parts": parts,
            **asdict(paging),
        }
        cellevidence.atomic_write_json(dest / "collect.json", summary)

    # Every capture is on disk. Validate before the operator reset: an incomplete cell keeps its lane's incidents
    # open (the reset waits) until the evidence is complete, `hooks validate` passes, or a waiver is written.
    # run.json does not exist yet: the bench manager writes it after this step ends.
    write_collect_json()
    manifest = cellevidence.write_manifest(dest.parent, run_pending=True)
    why = cellevidence.verdict(manifest)
    if why:
        parts["evidence-manifest"] = f"error: {why}"[:1000]
        parts["reset"] = "error: blocked, " + INCOMPLETE_HINT
        out(why)
    else:
        parts["evidence-manifest"] = f"ok ({len(manifest.items)} items, {len(manifest.waived)} waived)"
        part("reset", lambda: _reset_receipt(env, control, dest))
    write_collect_json()
    failed = sorted(k for k, v in parts.items() if v.startswith("error"))
    out(f"collect: {'failed ' + ','.join(failed) if failed else 'ok'}")
    return 1 if failed else 0


INCOMPLETE_HINT = (
    "fix the missing evidence, then run `hooks validate` (it resets), or write operator/evidence-waiver.json"
)


def _reset_receipt(env: Mapping[str, str], control: str, dest: Path) -> str:
    kubeconfig = Path(env["KUBECONFIG"]).resolve() if env.get("KUBECONFIG") else None
    receipt = reset_incidents(_binary(env), control, kubeconfig)
    cellevidence.atomic_write_json(dest / "incidents-reset.json", receipt)
    return f"ok (generation {receipt.get('generation')})"


def reset_incidents_verb(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    """The bench's ``reset-incidents``: the operator reset collect skipped while the lane was held for its evidence."""
    dest = Path(_need(env, "BENCH_OUT")).resolve()
    out(_reset_receipt(env, control_namespace(env), dest))
    return 0


def verify_evidence(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    """The platform's question whether the evidence of the run in ``BENCH_RUN_DIR`` is complete or waived: the manifest
    validator's answer, as ``{"verified": bool, "reasons": [...]}``. A later check of a held lane
    (``BENCH_EVIDENCE_RECHECK``) collects again when it is not; the directory is then a copy, kept only if verified."""
    run = Path(_need(env, "BENCH_RUN_DIR")).resolve()
    problems = cellevidence.write_manifest(run, run_pending=True).problems
    if problems and env.get("BENCH_EVIDENCE_RECHECK"):
        collect({**env, "BENCH_OUT": str(run / "operator")}, out)
        problems = cellevidence.write_manifest(run, run_pending=True).problems
    out(json.dumps({"verified": not problems, "reasons": problems}))
    return 0


def validate(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    """Re-check a cell's evidence (``BENCH_OUT``); when complete (or waived) and the reset is still owed, do it."""
    dest = Path(_need(env, "BENCH_OUT")).resolve()
    manifest = cellevidence.write_manifest(dest.parent)
    why = cellevidence.verdict(manifest)
    if why:
        out(why)
        return 1
    if not (dest / "incidents-reset.json").is_file() and env.get("BENCH_OPERATOR"):
        _reset_receipt(env, control_namespace(env), dest)
    out("evidence complete" + (f" ({len(manifest.waived)} waived)" if manifest.waived else ""))
    return 0


def source_branch_values(
    kubeconfig: Path, namespace: str, control: str, image: Mapping[str, str], repository: Path
) -> dict[str, str]:
    """The placeholders of ``settings.source_branch`` commands. ``image`` is the controller image (3 GB) and
    ``script_image`` the small script-tools image, which also carries bash and git."""
    return {
        "kubeconfig": str(kubeconfig),
        "namespace": namespace,
        "control": control,
        "image": image.get("controller", ""),
        "script_image": image.get("script", ""),
        "repository": str(repository),
    }


def teardown(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    kube = _kube(env)
    if gone := kube.operator_gone(control_namespace(env)):
        out(f"operator already gone ({gone}); removing what is left")
    remove_operator(kube, control_namespace(env), out, env)
    # The platform also tears down a previous operator with no experiment block (BENCH_OPERATOR unset): no remote.
    block = _operator(env) if env.get("BENCH_OPERATOR") else None
    if block is not None and block.source_branch is not None:
        values = source_branch_values(
            Path(env["KUBECONFIG"]), _need(env, "SDOBENCH_NAMESPACE"), control_namespace(env), {}, Path(".")
        )
        _run(["sh", "-c", block.source_branch.command("down", values)], "source branch down", 300)
        out("source branch removed")
    return 0


def tree_preparer(env: Mapping[str, str], lane_dir: Path, block: OperatorBlock) -> Callable[[Path, Path | None], str]:
    """``sdo-operator prepare-tree`` of the lane's install on a clone of its accepted repository: its head after."""
    kubeconfig = Path(env["KUBECONFIG"]).resolve() if env.get("KUBECONFIG") else None

    def prepare(clone: Path, _placed: Path | None) -> str:
        # the lane's own copy (``_binary``) is the placed binary: ``keep_lane_binary`` keeps it in step
        stored = json.loads((lane_dir / "install-existing-env.json").read_text())
        args, launch_env = install_existing_launch(
            _binary(env), clone, _baseline(block), block, kubeconfig or Path("/dev/null"), stored,
            lane_dir / "sdo-config", block.images(),
        )  # fmt: skip
        args[1] = "prepare-tree"
        proc = _run(args, "sdo-operator prepare-tree", 300, env={**os.environ, **launch_env})
        return str(json.loads(proc.stdout.strip().splitlines()[-1])["head"])

    return prepare


def swap(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    """Run the hooks checkout's sources on a prepared ``dev_mount`` lane: ``devswap.swap_compiled`` with this bench's
    steps (the lane's golden copy, a seed's memory and configuration, the prepared record). A changed ``sdo/operator``
    or additive ``sdo/contracts`` is carried by a binary built once per source tree; the controller restarts once for
    it, and not at all for it when a later step (reset, seed, tree preparation) restarts it anyway. Refused when the
    lane was prepared on a revision whose image or dependency files differ, or that a new contract breaks."""
    block = _operator(env)
    if not block.dev_mount:
        raise HookError("swap needs settings.dev_mount")
    lane_dir = Path(_need(env, "BENCH_LANE_DIR")).resolve()
    record = json.loads((lane_dir / PREPARED_RECORD).read_text())
    if "state" not in record:
        raise HookError("the lane has no recorded prepared state (no idle verdict since prepare)")
    revision = checkout_revision()
    started = time.monotonic()
    kube, control = _kube(env), control_namespace(env)
    seeded: dict[str, str] = {}

    def place(binary: Path | None) -> None:
        if sink.pull_mode(env):
            push_dev_tree(env, kube, control, lane_dir, binary, lambda _m: None)
        else:
            devtree.sync(Path.cwd(), Path(_need(env, "BENCH_EVIDENCE_HOST")) / DEV_DIRECTORY, binary)

    def restore_moved(_problems: list[str]) -> None:
        # the lane's own reset, the same one a used lane gets, instead of refusing the claim
        reset_lane(env, reset_steps(env, lambda: sdobench_app(env, "reset")), out)

    def verify() -> None:
        prove_golden(
            lambda: sdobench_app(env, "verify"),
            lambda: reset_lane(env, reset_steps(env, lambda: sdobench_app(env, "reset")), out),
            out,
        )

    def finish() -> None:
        if block.seed is None and apply_lane_config(kube, control, lane_dir, {}, dry_run=True):
            # an earlier claim's config overlay (the seed's) is still on the lane: back to the lane's own
            with controller_stopped(kube, control):
                retire_standby(kube, control)
                apply_lane_config(kube, control, lane_dir, {})
            wait_standby(kube, control, SWAP_STANDBY_WAIT_S)
            wait_idle(kube, control, RESET_IDLE_WAIT_S)

    def seed_with_memory(timeline: Timeline) -> str:
        seeded["memory"] = seed_lane(env, block, out, timeline)
        return seeded["memory"]

    def persist(state: SwapState) -> None:
        """The record says what the lane runs and where its memory is, at each change (not only when the swap ends)."""
        record["compiled"], record["contracts"] = dict(state.compiled), state.contracts
        if state.head != record["state"]["head"]:
            record["state"] = {**record["state"], "head": state.head}
            record["memory"] = state.head
        (lane_dir / PREPARED_RECORD).write_text(json.dumps(record) + "\n")

    def keep_lane_binary(binary: Path) -> None:
        """The hooks' own CLI calls run the lane's copy of the operator: replace it whole, never in place."""
        staged = lane_dir / "bin" / "sdo-operator.new"
        shutil.copy2(binary, staged)
        staged.replace(lane_dir / "bin" / "sdo-operator")

    result = swap_compiled(
        SwapPlan(
            kube=kube,
            control=control,
            checkout=Path.cwd(),
            lane_compiled=record.get("compiled") or {},
            lane_contracts=record.get("contracts", ""),
            prepared=record["state"],
            place=place,
            idle=lambda: idle_reason(kube.state(control)),
            wait_idle=lambda: wait_idle(kube, control, RESET_IDLE_WAIT_S),
            work_root=lane_dir,
            # The pool's own memory, prepared as an install of this build would; a reset returns to that head.
            prepare_tree=None if block.seed else tree_preparer(env, lane_dir, block),
            current_binary=lane_dir / "bin" / "sdo-operator",
            on_binary=keep_lane_binary,
            persist=persist,
            restore_moved=restore_moved,
            verify=verify,
            finish=finish,
            # The prepared record keeps the pool's own state: a reset returns the lane to it, never to a seed.
            seed=None if block.seed is None else seed_with_memory,
            legacy_checkouts="bench-sdo-hooks-*",
        ),
        out,
    )
    record["revision"] = revision
    (lane_dir / PREPARED_RECORD).write_text(json.dumps(record) + "\n")
    out(
        json.dumps(
            swap_receipt(
                lane_dir,
                revision,
                seeded.get("memory") or str(record["memory"]),
                time.monotonic() - started,
                result.phases,
            )
        )
    )
    return 0


def seed_problem(seed: Baseline, prepared: Baseline) -> str:
    """Why ``seed`` cannot be imported into a lane prepared from ``prepared``: its memory was made on another render
    (the lane's app would not be what the memory describes) or in another namespace."""
    if seed.namespace != prepared.namespace or seed.control != prepared.control:
        return (
            f"the seed is for namespace {seed.namespace}/{seed.control}, "
            f"the lane's is {prepared.namespace}/{prepared.control}"
        )
    if seed.path(seed.render).read_text() != prepared.path(prepared.render).read_text():
        return "the seed's render differs from the lane's baseline render"
    return ""


LANE_CONFIG_ORIGINAL = "original-config.yaml"


def apply_lane_config(
    kube: Kube, control: str, lane_dir: Path, overlay: Mapping[str, Any], dry_run: bool = False
) -> bool:
    """Make the lane's operator configuration (the ``sdo-config`` ConfigMap, read when the controller starts) the
    lane's own as installed plus ``overlay``. The installed document is kept beside the lane the first time, so a
    later claim without an overlay gets it back. Returns whether the ConfigMap differs from the wanted document
    (and, unless ``dry_run``, replaces it). The controller must be restarted for a change to take effect."""
    proc = subprocess.run(
        kube.cmd("-n", control, "get", "configmap", "sdo-config", "-o", "json"),
        capture_output=True,
        text=True,
        timeout=60,
        check=False,
    )
    if proc.returncode != 0:
        raise HookError(f"read sdo-config: {proc.stderr[-300:]}")
    live = json.loads(proc.stdout)["data"]["config.yaml"]
    original = lane_dir / "sdo-config" / LANE_CONFIG_ORIGINAL
    if not original.exists() and not dry_run:
        original.parent.mkdir(parents=True, exist_ok=True)
        original.write_text(live)
    installed = original.read_text() if original.exists() else live
    wanted = yaml.safe_dump(config.merge(yaml.safe_load(installed) or {}, overlay), sort_keys=True)
    if yaml.safe_load(wanted) == yaml.safe_load(live):
        return False
    if not dry_run:
        _run(
            kube.cmd(
                "-n",
                control,
                "patch",
                "configmap",
                "sdo-config",
                "--type",
                "merge",
                "-p",
                json.dumps({"data": {"config.yaml": wanted}}),
            ),
            "replace sdo-config",
            60,
        )
    return True


BASELINE_WAIT_S = 600.0
_STORE_DETECTOR = re.compile(r'"store-state-([a-z0-9-]+)"')
_PROMOTED = re.compile(r"store_baseline_promoted component=([A-Za-z0-9._-]+)")


def controller_log(kube: Kube, control: str) -> str:
    """The controller container's whole log."""
    proc = subprocess.run(
        kube.cmd("-n", control, "logs", "-l", f"job-name={CONTROLLER_JOB}", "-c", "controller", "--tail=-1"),
        capture_output=True,
        text=True,
        timeout=120,
        check=False,
    )
    return proc.stdout


def baseline_state(log_text: str) -> tuple[set[str], set[str]]:
    """(stores the controller evaluates, stores with a promoted baseline) from the controller's log."""
    return set(_STORE_DETECTOR.findall(log_text)), set(_PROMOTED.findall(log_text))


def wait_baselines_promoted(
    kube: Kube, control: str, timeout: float = BASELINE_WAIT_S, out: Callable[[str], None] = _print
) -> float:
    """Block until the controller's log shows a promoted baseline for every store it evaluates; fail loudly after
    ``timeout``. Returns the seconds waited."""
    started = time.monotonic()
    missing: set[str] = set()
    while time.monotonic() - started < timeout:
        expected, promoted = baseline_state(controller_log(kube, control))
        missing = expected - promoted
        if expected and not missing:
            waited = time.monotonic() - started
            out(f"baselines promoted for {sorted(expected)} after {waited:.0f}s")
            return waited
        time.sleep(5)
    raise HookError(f"no promoted baseline for {sorted(missing) or 'any store'} after {timeout:.0f}s")


def seed_steps(
    env: Mapping[str, str],
    prepared: Callable[[], PreparedMemory],
    preparer: Callable[[Path, Path | None], str],
    out: Callable[[str], None] = _print,
) -> SeedSteps:
    """``SeedSteps`` on this bench's lane: its cluster, its operator binary and the configuration it keeps."""
    lane_dir = Path(_need(env, "BENCH_LANE_DIR")).resolve()
    kube, control = _kube(env), control_namespace(env)
    binary, kubeconfig = _binary(env), Path(env["KUBECONFIG"]).resolve() if env.get("KUBECONFIG") else None
    return SeedSteps(
        prepare=prepared,
        wait_app=lambda: wait_app_ready(kube, _need(env, "SDOBENCH_NAMESPACE")),
        reset_incidents=lambda: reset_incidents(binary, control, kubeconfig),
        retire_standby=lambda: retire_standby(kube, control),
        stop_controller=lambda: set_controller_suspended(kube, control, True),
        apply_config=lambda overlay: apply_lane_config(kube, control, lane_dir, overlay),
        import_memory=lambda memory: restore_repository(kube, control, memory.head, memory.bundle),
        start_controller=lambda: set_controller_suspended(kube, control, False),
        wait_standby=lambda: wait_standby(kube, control, SWAP_STANDBY_WAIT_S),
        repository_state=lambda: repository_state(kube, control),
        controller_idle=lambda: wait_idle(kube, control, RESET_IDLE_WAIT_S),
        is_ancestor=lambda ancestor, descendant: is_ancestor(kube, control, ancestor, descendant),
        settle=lambda head: regenerate_lane_tree(
            kube, control, lane_dir, head, preparer, lambda: wait_idle(kube, control, RESET_IDLE_WAIT_S), out
        ),
    )


def seed_lane(
    env: Mapping[str, str],
    block: OperatorBlock,
    out: Callable[[str], None] = _print,
    timeline: Timeline | None = None,
) -> str:
    """Import ``block.seed`` into the prepared, idle lane (its memory, prepared by the build the lane runs, and its
    config overlay; the controller restarted once, on them) and return the accepted tree's head. ``swap`` does it for
    a claim; ``prepare`` does it when the claim fell back to a full build, so a seeded cell never runs on the pool's
    own memory or settings."""
    assert block.seed is not None
    lane_dir = Path(_need(env, "BENCH_LANE_DIR")).resolve()
    kube, control = _kube(env), control_namespace(env)
    seed = Baseline.load(block.seed)
    if why := seed_problem(seed, _baseline(block)):
        raise HookError(why)
    memory = MemorySeed(seed.commit, seed.path(seed.bundle), seed.lane_overlay)
    t = timeline or Timeline(out, "seed.")
    preparer = tree_preparer(env, lane_dir, block)
    prepared: list[PreparedMemory] = []

    def prepare() -> PreparedMemory:
        prepared.append(prepare_memory(memory, preparer, None, lane_dir, out))
        return prepared[-1]

    try:
        seeded = apply_seed(seed_steps(env, prepare, preparer, out), memory, out, t)
    finally:
        for kept in prepared:
            if kept.bundle != memory.bundle:  # the prepared bundle was made for this import
                kept.bundle.unlink(missing_ok=True)
    if seed.wait_baselines:
        waited = wait_baselines_promoted(kube, control, BASELINE_WAIT_S, out)
        (lane_dir / "baseline-wait.json").write_text(json.dumps({"waited_s": round(waited, 1)}) + "\n")
    return str(seeded["head"])


def swap_receipt(
    lane_dir: Path, revision: str, memory: str, seconds: float, phases: Phases | None = None
) -> dict[str, Any]:
    """The last stdout line of ``swap``: ``prepare``'s fields (the bench reads both alike) plus its duration and the
    seconds of each phase."""
    receipt: dict[str, Any] = {
        "pack": str((lane_dir / "pack").resolve()),
        "operator_version": revision,
        "memory": memory,
        "swap_s": round(seconds, 1),
    }
    if phases is not None:
        receipt["phases"] = dict(phases.seconds)
    return receipt


# ---- reset: the lane goes back to its prepared state in place ------------------------------------------------


GOLDEN_DIRECTORY = "app-golden"
RESET_IDLE_WAIT_S = 300.0
PREPARE_IDLE_WAIT_S = 900.0
MAINTENANCE_ACK_WAIT_S = 120.0


@dataclass(frozen=True)
class ResetSteps:
    """What ``reset_lane`` does to the lane, one callable per step (tests substitute them)."""

    resume_controller: Callable[[], object]
    reset_incidents: Callable[[], object]
    retire_standby: Callable[[], object]
    stop_controller: Callable[[], object]
    restore_repository: Callable[[str], object]
    app_reset: Callable[[], dict[str, Any]]
    start_controller: Callable[[], object]
    wait_standby: Callable[[], object]
    repository_state: Callable[[], Mapping[str, str]]
    controller_idle: Callable[[], str]
    #: Puts the branch SDO deploys from back at the prepared head (a no-op for a lane with no source branch).
    rewind_source: Callable[[str], object] = lambda head: None
    #: Replaces the control namespace's Prometheus and Jaeger (their emptyDir data goes with the pods): the first
    #: starts the replacement (before the app reset, whose readiness wait it overlaps), the second waits for it.
    fresh_observability: Callable[[], object] = lambda: None
    await_observability: Callable[[], object] = lambda: None

    @classmethod
    def unused(cls) -> ResetSteps:
        def refuse(*_: object) -> Any:
            raise AssertionError("step must not run")

        return cls(*([refuse] * 11))


def reset_lane(env: Mapping[str, str], steps: ResetSteps, out: Callable[[str], None] = _print) -> dict[str, Any]:
    """Return a used, prepared lane to the state ``prepare`` left, with the controller, its images and its startup
    facts kept: resume the controller if an earlier swap or reset left it stopped, close any incident and end the
    responder session, stop the controller (its Job is suspended; the
    process caches the accepted commit, so a repository moved behind a live controller is unsafe), put the accepted
    repository back to the prepared head, return the app to its golden copy, start the controller again (a new
    process on the same repository, state and images), and assert the repository equals the prepared state and the
    operator is idle. A step that fails after the stop starts the controller again before the error propagates (the
    controller never stays stopped, so the lane can be reset again); the app may then be half restored, and an
    incident the controller opens on it is closed as RESET by the next pass. Raises ``HookError`` unless the lane is
    the prepared one (the caller then rebuilds it)."""
    lane_dir = Path(_need(env, "BENCH_LANE_DIR")).resolve()
    record = json.loads((lane_dir / PREPARED_RECORD).read_text())
    if "state" not in record:
        raise HookError("the lane has no recorded prepared state (no idle verdict since prepare)")
    prepared = record["state"]
    started = time.monotonic()
    # An earlier swap or reset that failed after stopping the controller leaves its Job suspended: nothing would
    # acknowledge the incident reset below, and the lane would be torn down for it.
    steps.resume_controller()
    settle_before_reset(steps, out)
    steps.retire_standby()
    started_again = False
    try:
        steps.stop_controller()
        out("controller stopped")
        steps.restore_repository(prepared["head"])
        steps.rewind_source(prepared["head"])
        steps.fresh_observability()
        app = steps.app_reset()
        out(f"app reset: {json.dumps(app)}")
        steps.await_observability()
        steps.start_controller()
        started_again = True
    finally:
        if not started_again:
            # A failed reset must not leave the controller stopped: every other verb (idle, collect, the next
            # reset) needs it running, and a stopped controller cannot be asked to reset.
            try:
                steps.start_controller()
                out("controller started again after the failed reset")
            except Exception as exc:  # the reset's own error is the one to report
                out(f"controller could not be started again: {exc}")
    steps.wait_standby()
    if problems := wipe_problems(prepared, steps.repository_state()):
        raise HookError("the lane is not the prepared one after the reset: " + "; ".join(problems))
    if why := steps.controller_idle():
        raise HookError(f"the operator is not idle after the reset: {why}")
    receipt = swap_receipt(lane_dir, record["revision"], record["memory"], time.monotonic() - started)
    receipt["reset_s"] = receipt.pop("swap_s")
    receipt["app"] = app
    return receipt


#: How often the reset ends the open incident and waits for the controller's closing work before it gives up.
SETTLE_BEFORE_RESET_ATTEMPTS = 3


def settle_before_reset(steps: ResetSteps, out: Callable[[str], None] = _print) -> None:
    """End an open incident and let work already begun finish (a closure, its outcome commit, the reflection), with
    the controller still running. A closure that completes normally is not ended by the incident reset; stopping the
    controller under it and moving the accepted repository back strands it (``closure pending`` after the restart,
    for good). The outcome such a closure commits is the run's expected move of the repository; the reset restores
    the prepared head after it. An incident another cause opens meanwhile is ended by the next attempt. Raises
    ``HookError`` before anything was stopped or restored when the controller never gets quiet."""
    why = ""
    for attempt in range(1, SETTLE_BEFORE_RESET_ATTEMPTS + 1):
        steps.reset_incidents()
        why = steps.controller_idle()
        if not why:
            return
        out(f"the operator is not idle before the reset ({attempt} of {SETTLE_BEFORE_RESET_ATTEMPTS}): {why}")
    raise HookError(f"the operator is not idle before the reset: {why}")


RESET_ATTEMPTS = 2


def reset_lane_again(
    env: Mapping[str, str],
    steps: ResetSteps,
    out: Callable[[str], None] = _print,
    attempts: int = RESET_ATTEMPTS,
) -> dict[str, Any]:
    """``reset_lane``, tried again when it fails: the lane stays in the pool when a second pass (which starts from a
    running controller, whatever the first left) returns it, and only a lane that fails every pass is reported, so
    that the caller rebuilds it."""
    if attempts < 1:
        raise ValueError(f"attempts must be at least 1, not {attempts}")
    for attempt in range(1, attempts + 1):
        try:
            return reset_lane(env, steps, out)
        except HookError as exc:
            if attempt == attempts:
                raise
            out(f"reset failed ({exc}); trying again ({attempt + 1} of {attempts})")
    raise AssertionError("unreachable")


def resume_stopped_controller(kube: Kube, control: str) -> bool:
    """Resume the controller Job, whatever its state (a swap or reset that failed may have left it suspended; the
    patch changes nothing on a running one, so a failed read of the Job must not skip it). True when the controller
    may be starting up now (it was suspended, or its state was unknown): the caller then waits for its start-up."""
    was = kube.controller_suspended(control)
    set_controller_suspended(kube, control, False)
    return was is not False


def set_maintenance(env: Mapping[str, str], paused: bool, generation: str) -> None:
    """``sdo-operator maintenance``; a pause waits for the controller's acknowledgement of the generation (a resume is
    not acknowledged)."""
    control = control_namespace(env)
    kube = _kube(env)
    args = [str(_binary(env)), "maintenance", "--control-namespace", control, "--generation", generation]
    if paused:
        args.append("--paused")
    if env.get("KUBECONFIG"):
        args += ["--kubeconfig", str(Path(env["KUBECONFIG"]).resolve())]
    proc = subprocess.run(args, capture_output=True, text=True, timeout=120, check=False)
    if proc.returncode != 0:
        raise HookError(f"maintenance failed ({proc.returncode}): {(proc.stderr or proc.stdout).strip()[-300:]}")
    if not paused:  # only a pause is acknowledged: the controller resumes by itself
        return
    deadline = time.monotonic() + MAINTENANCE_ACK_WAIT_S
    while time.monotonic() < deadline:
        done = subprocess.run(
            kube.cmd("-n", control, "get", "configmap", "sdo-controller-maintenance-ack", "-o", "jsonpath={.data}"),
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
        )
        if generation in done.stdout:
            return
        time.sleep(1)
    raise HookError(f"the controller did not acknowledge maintenance {generation} within {MAINTENANCE_ACK_WAIT_S:.0f}s")


FRESH_FINGERPRINT_ENV = "BENCH_FRESH_FINGERPRINT"
STORE_MISMATCH_MARK = "the data stores are not the golden copy's"


def golden_directory(env: Mapping[str, str]) -> Path:
    return Path(_need(env, "BENCH_LANE_DIR")).resolve() / GOLDEN_DIRECTORY


GOLDEN_RESTORE_ATTEMPTS = 2


def prove_golden(
    verify: Callable[[], object],
    restore: Callable[[], object],
    out: Callable[[str], None] = _print,
    attempts: int = GOLDEN_RESTORE_ATTEMPTS,
) -> None:
    """A claimed lane's data stores must be the golden copy's before an operator is handed over: a fingerprint of
    their structure, seeded content and row counts, recorded when the copy was taken. A mismatch (``StoreMismatch``)
    forces a full restore of the golden copy (which verifies itself) and a new proof, at most ``attempts`` times: a
    restore whose own check raced an app that was still settling (a cache key rewritten, a schema change landing) is
    tried again on the settled app instead of costing the lane. Any other failure (no golden copy, a controller that
    does not start, a repository that cannot be restored) is not a store difference and is not retried: a second full
    reset would hold the claim as long again before the pool rebuilds the lane. A lane that still differs fails the
    claim, naming the last difference."""
    if attempts < 1:
        raise ValueError(f"attempts must be at least 1, not {attempts}")
    try:
        verify()
        return
    except StoreMismatch as exc:
        out(f"the lane's data stores differ from the golden copy, restoring them: {exc}")
    last: HookError | None = None
    for attempt in range(1, attempts + 1):
        try:
            restore()
            verify()
            return
        except StoreMismatch as exc:
            last = exc
            if attempt < attempts:
                out(f"restore {attempt} of {attempts} did not give the golden copy, restoring again: {exc}")
    plural = "restore" if attempts == 1 else "restores"
    raise StoreMismatch(f"the lane's data stores differ from the golden copy after {attempts} full {plural}: {last}")


def sdobench_app(env: Mapping[str, str], verb: str) -> dict[str, Any]:
    """``sdobench app snapshot|reset`` for the lane's app against its golden directory; the receipt is its last
    stdout line. A nonzero exit (the app is not the golden copy) is a ``HookError``."""
    binary = env.get("SDOBENCH_BIN") or shutil.which("sdobench")
    if not binary:
        raise HookError("sdobench binary not found (SDOBENCH_BIN)")
    golden = golden_directory(env)
    if verb in ("reset", "verify") and not (golden / "meta.json").is_file():
        raise HookError(f"no golden copy of the app in {golden}: run the snapshot verb on a prepared lane first")
    extra: list[str] = []
    if verb == "snapshot" and env.get(FRESH_FINGERPRINT_ENV):
        # the copy is refused unless the stores equal the lane's fresh deploy's: a golden copy carries whatever it
        # was taken of into every later claim
        extra = ["--fresh", env[FRESH_FINGERPRINT_ENV]]
    proc = subprocess.run(
        [
            binary,
            "app",
            verb,
            "--pack",
            _need(env, "BENCH_PACK"),
            "--namespace",
            _need(env, "SDOBENCH_NAMESPACE"),
            "--dir",
            str(golden),
            *extra,
        ],
        capture_output=True,
        text=True,
        timeout=1800,
        check=False,
    )
    lines = [line for line in proc.stdout.splitlines() if line.strip()]
    if proc.returncode != 0:
        why = (proc.stderr.strip().splitlines() or ["no output"])[-1][-400:]
        # sdobench's verdict on the fingerprint ends its stderr: only this one is something a restore can undo
        raise (StoreMismatch if STORE_MISMATCH_MARK in why else HookError)(f"app {verb} failed: {why}")
    try:
        return dict(json.loads(lines[-1]))
    except (IndexError, json.JSONDecodeError) as exc:
        raise HookError(f"app {verb}: no receipt on stdout") from exc


def wait_idle(kube: Kube, control: str, timeout: float) -> str:
    """Poll until the controller is idle as the ``idle`` verb judges it (fresh state, no incident, closure or
    XX A state the controller has not written since a pause is
        stale, never idle."""
    deadline = time.monotonic() + timeout
    why = "no controller state yet"
    while time.monotonic() < deadline:
        try:
            state, updated = kube.state_configmap(control)
            why = idle_verdict(state, updated, kube.controller_ready(control), datetime.now(UTC), baselines=False)
        except (subprocess.SubprocessError, json.JSONDecodeError, OSError) as exc:
            why = f"controller read failed: {exc}"
        if not why:
            return ""
        time.sleep(3)
    return why


def reset(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    steps = reset_steps(env, lambda: sdobench_app(env, "reset"))
    out(json.dumps(reset_lane_again(env, steps, out)))
    return 0


def reset_steps(
    env: Mapping[str, str],
    app_reset: Callable[[], dict[str, Any]],
    sleep: Callable[[float], None] = time.sleep,
    clock: Callable[[], float] = time.monotonic,
) -> ResetSteps:
    kube, control = _kube(env), control_namespace(env)
    binary, kubeconfig = _binary(env), Path(env["KUBECONFIG"]).resolve() if env.get("KUBECONFIG") else None
    resumed = [False]

    def resume() -> None:
        resumed[0] = resume_stopped_controller(kube, control)

    def reset_incidents_once_serving() -> None:
        # a controller that was just resumed serves resets only after its start-up: wait for that; a running one
        # that does not answer is dead, which is a failed reset to report soon, not after the start-up bound
        patience = RESET_START_PATIENCE_S if resumed[0] else RESET_PATIENCE_S
        reset_when_running(binary, control, kubeconfig, patience, sleep, clock)

    return ResetSteps(
        resume_controller=resume,
        reset_incidents=reset_incidents_once_serving,
        retire_standby=lambda: retire_standby(kube, control),
        stop_controller=lambda: set_controller_suspended(kube, control, True),
        restore_repository=lambda head: restore_repository(kube, control, head),
        app_reset=app_reset,
        start_controller=lambda: set_controller_suspended(kube, control, False),
        wait_standby=lambda: wait_standby(kube, control, SWAP_STANDBY_WAIT_S),
        repository_state=lambda: repository_state(kube, control),
        controller_idle=lambda: wait_idle(kube, control, RESET_IDLE_WAIT_S),
        rewind_source=lambda head: rewind_source_branch(env, kube, control, head),
        fresh_observability=lambda: restart_observability(kube, control),
        await_observability=lambda: await_observability(kube, control),
    )


#: The control-namespace ConfigMap SDO keeps its one refused branch head in (``sdo/operator/runtime/head_poll.go``).
HEAD_HOLD_CONFIGMAP = "sdo-head-hold"


def rewind_source_branch(env: Mapping[str, str], kube: Kube, control: str, head: str) -> None:
    """A reset of a lane with a source branch: the branch goes back to ``head`` (what the accepted repository was
    restored to, which the server holds: SDO published it before the lane was prepared) and SDO's record of a refused
    head goes, so the next run starts from the history a fresh install has."""
    block = _operator(env) if env.get("BENCH_OPERATOR") else None
    if block is None or block.source_branch is None:
        return
    if not block.source_branch.rewind:
        raise HookError("settings.source_branch has no rewind command: the branch cannot be reset, rebuild the lane")
    lane_dir = Path(_need(env, "BENCH_LANE_DIR")).resolve()
    values = source_branch_values(
        Path(_need(env, "KUBECONFIG")), _need(env, "SDOBENCH_NAMESPACE"), control, block.images(), lane_dir / "app"
    )
    _run(["sh", "-c", block.source_branch.command("rewind", {**values, "head": head})], "source branch rewind", 300)
    _run(
        kube.cmd("-n", control, "delete", "configmap", HEAD_HOLD_CONFIGMAP, "--ignore-not-found"),
        "delete the head hold",
        60,
    )


def restore_moved_repository(
    env: Mapping[str, str], steps: ResetSteps, current: Mapping[str, str], out: Callable[[str], None] = _print
) -> bool:
    """A lane's accepted repository must equal its prepared state while it is held. If ``current`` differs (the
    snapshot's own app restart tripped an incident that the idle controller handled and committed), put the prepared
    head back with ``reset_lane`` and report True. The app is not touched."""
    lane_dir = Path(_need(env, "BENCH_LANE_DIR")).resolve()
    record = json.loads((lane_dir / PREPARED_RECORD).read_text())
    if "state" not in record or not (problems := wipe_problems(record["state"], current)):
        return False
    out("the lane's repository moved: " + "; ".join(problems))
    reset_lane(env, steps, out)
    return True


SNAPSHOT_QUIET_S = 90.0


def wait_app_ready(kube: Kube, namespace: str, timeout: float = 600.0) -> None:
    """Block until every Deployment and StatefulSet of the app is rolled out."""
    for kind in ("deployments", "statefulsets"):
        proc = subprocess.run(
            kube.cmd("-n", namespace, "get", kind, "-o", "name"),
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
        )
        for name in proc.stdout.split():
            _run(
                kube.cmd("-n", namespace, "rollout", "status", name, f"--timeout={int(timeout)}s"),
                f"{name} ready",
                timeout + 30,
            )


SNAPSHOT_QUIET_REASON = "idle for less than the quiet period"


def incident_reason(why: str) -> bool:
    """Whether a not-idle reason of ``wait_idle_stable`` is an incident's doing: one open (``alarm:``), one being
    closed (``busy:``) or an operator idle again for less than the quiet period, which it was not before. A dead or
    unreadable controller (``down:``, ``stale:``, a failed read) is not an incident to close."""
    return why.startswith(("alarm:", "busy:")) or why == SNAPSHOT_QUIET_REASON


def wait_idle_stable(kube: Kube, control: str, timeout: float, quiet: float) -> str:
    """Poll until the controller was idle ``quiet`` seconds in a row; the last reason when ``timeout`` passes."""
    deadline = time.monotonic() + timeout
    since: float | None = None
    why = "not idle yet"
    while time.monotonic() < deadline:
        why = wait_idle(kube, control, 1.0)
        if why:
            since = None
        elif since is None:
            since = time.monotonic()
        elif time.monotonic() - since >= quiet:
            return ""
        time.sleep(3)
    return why or SNAPSHOT_QUIET_REASON


def snapshot(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    """Take the lane's app golden copy while the controller is paused (the copy scales the data stores down).
    Run once on a prepared, idle lane; ``reset`` returns the lane to this state."""
    try:
        return _snapshot(env, out)
    except SnapshotNotIdle:
        # the copy is whole and was verified when it was taken; only the operator had not settled afterwards. The
        # copy stays, and the manager decides (it waits for the operator and never claims the lane before)
        raise
    except BaseException:
        # a snapshot that did not finish leaves no golden copy: the lane is released by teardown and rebuilt, and
        # a claim never restores a copy whose snapshot was reported failed
        shutil.rmtree(golden_directory(env), ignore_errors=True)
        raise


def _snapshot(env: Mapping[str, str], out: Callable[[str], None]) -> int:
    started = time.monotonic()
    generation = f"snapshot-{int(time.time())}"
    set_maintenance(env, True, generation + "-pause")
    kube, control = _kube(env), control_namespace(env)
    try:
        app = sdobench_app(env, "snapshot")
        # the copy scales the app down and up; SDO resumes only once the app serves again, or its probes open an
        # incident on the idle lane
        wait_app_ready(kube, _need(env, "SDOBENCH_NAMESPACE"))
    finally:
        set_maintenance(env, False, generation + "-resume")
    why = wait_idle_stable(kube, control, RESET_IDLE_WAIT_S, SNAPSHOT_QUIET_S)
    if why and incident_reason(why):
        # The app restarting after the copy opened an incident on the idle lane and it is still running (or closing)
        # when the wait ends. Its outcome would be accepted after this point and move the accepted head that every
        # claim asserts: the claim then restores the lane (about 100 s plus an idle wait). Close it and put the
        # lane back now, while nobody waits for it. The responder may have edited app objects meanwhile, so the app
        # goes through the real ``sdobench app reset`` (it hash-checks every object against the golden copy, which
        # exists and is not retaken: it must stay the fresh deploy's state).
        out(f"the operator is not idle after the snapshot ({why}): putting the lane back")
        try:
            reset_lane(env, reset_steps(env, lambda: sdobench_app(env, "reset")), out)
            why = wait_idle_stable(kube, control, RESET_IDLE_WAIT_S, SNAPSHOT_QUIET_S)
        except Exception as exc:  # the copy is whole whatever went wrong here: the claim restores a moved lane
            why = f"{why}; the lane could not be put back: {exc}"
    if why:
        # the last stdout line tells the manager the copy is whole and was kept
        out(json.dumps({"golden": "kept", "not_idle": why}))
        raise SnapshotNotIdle(f"the operator is not idle after the snapshot: {why}")
    # the app restarting after the copy can open an incident on the idle lane; its outcome must not stay in the pool
    restore_moved_repository(
        env, reset_steps(env, lambda: {"match": True, "skipped": "app untouched"}), repository_state(kube, control), out
    )
    out(json.dumps({"snapshot_s": round(time.monotonic() - started, 1), "app": app}))
    return 0


#: SDO's own default for ``response.startup_bound``: how long a new install may report busy.
DEFAULT_STARTUP_BOUND = "30m"


def describe(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    """What the platform needs to know about SDO as a subject (``benchmarks/lanes/docs/contract.md``, ``describe``).

    ``max_startup`` is the settings' ``startup_bound`` (else ``config.response.startup_bound``, else SDO's default), so
    the platform waits as long as the install may report busy. ``needs_credentials`` is false for the no-model stub
    agent. A seed is a learned memory in the baseline's format, so it needs the baseline. ``verify_evidence``: a
    lane is freed only once that verb answered that its run's evidence is complete.
    """
    path = Path(_need(env, "BENCH_OPERATOR"))
    try:
        raw = json.loads(path.read_text())
    except (OSError, json.JSONDecodeError) as exc:
        raise HookError(f"BENCH_OPERATOR {path} is unreadable: {exc}") from exc
    settings = raw.get("settings") if isinstance(raw, dict) else None
    settings = settings if isinstance(settings, dict) else {}
    response = (settings.get("config") or {}).get("response") or {}
    bound = settings.get("startup_bound") or response.get("startup_bound") or DEFAULT_STARTUP_BOUND
    out(
        json.dumps(
            {
                "max_startup": str(bound),
                "needs_credentials": settings.get("model") != "stub",
                "inputs": {"seed": {"requires": ["baseline"]}},
                "verify_evidence": True,
            }
        )
    )
    return 0


class InputBaseline(NamedTuple):
    """What ``check-input`` needs of a baseline-format directory's ``baseline.json``."""

    namespace: str
    commit: str
    branch: str
    bundle: str = "memory.bundle"


#: Diagnostics of ``memory migrate`` that are no failure at add time: no cluster is known yet, and the controller binds
#: the telemetry sources when it installs.
ADD_TIME_ALLOWED = ("telemetry.unbound",)

#: INFO and DEBUG log lines of ``memory migrate`` ("2006/01/02 15:04:05 INFO msg k=v"): the validator's stage progress,
#: never diagnostics. WARN and ERROR lines stay diagnostics; the verdict is the exit status plus the diagnostics.
LOG_PROGRESS = re.compile(r"^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(\.\d+)? (INFO|DEBUG) ")


def memory_diagnostics(output: str) -> list[str]:
    """The diagnostics in ``memory migrate`` output: every non-blank line that is not INFO/DEBUG log progress."""
    return [line for line in output.splitlines() if line.strip() and not LOG_PROGRESS.match(line)]


def _unjudged(bundle: Path, branch: str) -> bool:
    """Whether the bundle provably holds no health judgment (an unreadable one says nothing: no note)."""
    try:
        return not health_judged(bundle, branch)
    except HookError:
        return False


def _load_input_baseline(path: Path) -> InputBaseline:
    baseline = Baseline.load(path)
    return InputBaseline(baseline.namespace, baseline.commit, baseline.branch, baseline.bundle)


def _input_problem(kind: str, path: Path, namespace: str) -> str:
    """Why this input cannot be used on a lane of ``namespace`` ("" when it can)."""
    baseline = Baseline.load(path)
    if kind == "baseline":
        return baseline_problem(baseline, namespace)
    return bundle_problem(baseline.path(baseline.bundle), baseline.branch, baseline.commit)


def _memory_migrate(path: Path, baseline: InputBaseline) -> tuple[str, int, list[str]]:
    """Clone the input's bundle, build ``sdo-operator`` from this checkout and run ``memory migrate`` (the startup
    upkeep and the accepted-memory audit the controller runs on its first read) over the clone, under the limits the
    controller image sets. Returns the clone's head, the exit status and the diagnostics."""
    manifest = Baseline.load(path)
    root = Path(__file__).resolve().parents[2]
    with tempfile.TemporaryDirectory(prefix="check-input-") as tmp:
        work = Path(tmp)
        _run(
            ["git", "clone", "-q", "-b", baseline.branch, str(manifest.path(manifest.bundle)), str(work / "m")],
            "git clone",
            300,
        )
        head = _run(["git", "-C", str(work / "m"), "rev-parse", "HEAD"], "git rev-parse").stdout.strip()
        build_operator(root, work / "sdo-operator")
        (work / "w").mkdir()
        env = {**os.environ, "SDO_OPERATOR_ROOT": str(root / "sdo" / "operator"), "GOMAXPROCS": "2"}
        proc = subprocess.run(
            [
                str(work / "sdo-operator"),
                "memory",
                "migrate",
                str(work / "m"),
                "--worktree-root",
                str(work / "w"),
                "--replay",
                "off",
            ],
            capture_output=True,
            text=True,
            timeout=900,
            check=False,
            env=env,
        )
        return head, proc.returncode, memory_diagnostics(proc.stdout + proc.stderr)


def check_input(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    """``check-input``: can SDO use this input? ``BENCH_INPUT_KIND`` is ``baseline`` or ``seed``, ``BENCH_INPUT_PATH``
    the baseline-format directory. Answers ``{"ok", "detail", "note"}``. A directory with no ``baseline.json`` is a seed
    an earlier arm will produce: a note. Otherwise the bundle's head must be the commit ``baseline.json`` names, and
    ``memory migrate`` must print no diagnostic except the allowed ones (``BENCH_INPUT_ALLOW`` and, at add time, the
    unbound telemetry sources)."""
    kind, path = _need(env, "BENCH_INPUT_KIND"), Path(_need(env, "BENCH_INPUT_PATH"))
    allow = [a for a in env.get("BENCH_INPUT_ALLOW", "").split(",") if a]
    if env.get("BENCH_INPUT_PHASE", "add") == "add":
        allow += ADD_TIME_ALLOWED
    if not (path / BASELINE_FILE).is_file():
        out(json.dumps({"ok": True, "note": f"{path} is not a memory bundle yet (no {BASELINE_FILE}): not checked"}))
        return 0
    try:
        baseline = _load_input_baseline(path)
        if problem := _input_problem(kind, path, env.get("SDOBENCH_NAMESPACE", baseline.namespace)):
            out(json.dumps({"ok": False, "detail": problem}))
            return 0
        head, status, diagnostics = _memory_migrate(path, baseline)
    except (HookError, OSError, subprocess.SubprocessError) as exc:
        out(json.dumps({"ok": False, "detail": " ".join(str(exc).split())[:300]}))
        return 0
    if head != baseline.commit:
        out(json.dumps({"ok": False, "detail": f"bundle head {head[:12]}, baseline.json says {baseline.commit[:12]}"}))
        return 0
    left = [d for d in diagnostics if not any(a in d for a in allow)] if status else []
    if status and (left or not diagnostics):
        detail = f"memory migrate+check exit {status}: {' | '.join(left)[:200]}"
        out(json.dumps({"ok": False, "detail": detail}))
        return 0
    suffix = f" ({len(diagnostics)} allowed diagnostics)" if diagnostics and status else ""
    if kind == "baseline" and _unjudged(path / baseline.bundle, baseline.branch):
        suffix += (
            "; no health judgment: every install runs the health judge (minutes), "
            "write a judged baseline after one install (python -m benchmarks.sdobench.judged)"
        )
    out(json.dumps({"ok": True, "detail": f"bundle head matches baseline.json; memory check clean{suffix}"}))
    return 0


def transcripts(env: Mapping[str, str], out: Callable[[str], None] = _print) -> int:
    try:
        if sink.pull_mode(env):
            control = control_namespace(env)
            kube = _kube(env)
            # after the teardown the claim is gone and the host copy it left is what counts
            if (
                subprocess.run(
                    kube.cmd("get", "namespace", control), capture_output=True, timeout=60, check=False
                ).returncode
                == 0
            ):
                pull_evidence(env, kube, control)
        why = sink.transcripts_verdict(sink.host_run_dir(env))
    except sink.SinkError as exc:
        why = f"no sink: {exc}"
    except OSError as exc:
        why = f"no sink: unreadable: {exc}"
    if why:
        out(why)
        return 1
    out("transcripts: ok")
    return 0


# ---- baseline subcommand -------------------------------------------------------------------------------------


def rebranch_bundle(raw: Path, out: Path, branch: str, work: Path, expected: str = "") -> str:
    """Rewrite a one-head bundle (a branch, or ``HEAD`` of a detached checkout) so its one branch is ``branch``;
    returns the commit. With ``expected``, refuse a bundle whose head is not that commit."""
    shutil.rmtree(work, ignore_errors=True)
    listed = _run(["git", "bundle", "list-heads", str(raw)], "git bundle list-heads").stdout.splitlines()
    refs = [line.partition(" ")[2].strip() for line in listed if line.strip()]
    if len(refs) != 1:
        raise HookError(f"the archived bundle has {len(refs)} heads ({', '.join(refs)}), expected one")
    _run([*SCRATCH_GIT, "init", "-q", str(work)], "git init")
    _run([*SCRATCH_GIT, "-C", str(work), "fetch", "-q", str(raw), f"{refs[0]}:refs/heads/{branch}"], "git fetch bundle")
    commit = _run(["git", "-C", str(work), "rev-parse", f"refs/heads/{branch}"], "git rev-parse").stdout.strip()
    if expected and commit != expected:
        raise HookError(f"the bundled head {commit[:12]} is not the controller's HEAD {expected[:12]}")
    _run(["git", "-C", str(work), "bundle", "create", str(out.resolve()), branch], "git bundle create")
    if why := bundle_problem(out, branch, commit):
        raise HookError(why)
    return commit


def archive_baseline(a: argparse.Namespace) -> Baseline:
    """Archive a running lane's accepted memory and its live render as a new baseline directory."""
    out: Path = a.out.resolve()
    if out.exists() and any(out.iterdir()):
        raise HookError(f"{out} is not empty")
    out.mkdir(parents=True, exist_ok=True)
    control = a.control_namespace or f"{a.namespace}-sdo"
    kube = Kube(a.context, str(a.kubeconfig.resolve()))
    # the controller holds its accepted memory at a detached HEAD: bundle HEAD itself (never a branch it may not
    # have), then check the bundled commit against the HEAD read on its own
    git = "git -c safe.directory='*'"
    head = kube.exec_controller(control, f"cd {APPLICATION_ROOT} && {git} rev-parse HEAD").decode().strip()
    script = (
        f'cd {APPLICATION_ROOT} && f=$(mktemp) && {git} bundle create "$f" HEAD >/dev/null 2>&1 && '
        'cat "$f"; rc=$?; rm -f "$f"; exit $rc'
    )
    data = kube.exec_controller(control, script, timeout=600)
    with tempfile.TemporaryDirectory() as tmp:
        raw = Path(tmp) / "raw.bundle"
        raw.write_bytes(data)
        commit = rebranch_bundle(raw, out / "memory.bundle", a.branch, Path(tmp) / "repo", expected=head)
    env = {
        "KUBECONFIG": str(a.kubeconfig.resolve()),
        "SDOBENCH_KUBE_CONTEXT": a.context,
        "SDOBENCH_NAMESPACE": a.namespace,
    }
    docs = pack_docs(SourcePack(a.pack.resolve())) if a.pack else helm_render(env, a.namespace)
    (out / "render.yaml").write_text(yaml.safe_dump_all(docs, sort_keys=False))
    overlay = json.loads(a.config) if a.config else DEFAULT_CONFIG
    return write_baseline(
        out,
        Baseline(
            namespace=a.namespace,
            control_namespace=a.control_namespace if a.control_namespace != f"{a.namespace}-sdo" else "",
            bundle="memory.bundle",
            branch=a.branch,
            commit=commit,
            render="render.yaml",
            objective=a.objective,
            config=overlay,
            sdo_revision=a.sdo_revision or checkout_revision(),
        ),
    )


def baseline_main(argv: list[str]) -> int:
    p = argparse.ArgumentParser(prog="hooks baseline", description=archive_baseline.__doc__)
    p.add_argument("--kubeconfig", type=Path, required=True)
    p.add_argument("--context", required=True)
    p.add_argument("--namespace", required=True, help="the app namespace the memory operates")
    p.add_argument("--control-namespace", default="", help="default: <namespace>-sdo")
    p.add_argument("--out", type=Path, required=True, help="new baseline directory (outside the repository)")
    p.add_argument("--objective", default="", help="the health objective the memory was made for (documentation)")
    p.add_argument("--branch", default="baseline", help="branch name in the bundle")
    p.add_argument("--pack", type=Path, help="a plain-manifest pack to take the render from (default: helm)")
    p.add_argument(
        "--config",
        default="",
        help="JSON operator config overlay the lanes ran with beyond sdo-bench.yaml (default: none)",
    )
    p.add_argument("--sdo-revision", default="", help="the SDO commit the lane ran (default: this checkout)")
    baseline = archive_baseline(p.parse_args(argv))
    print(json.dumps({"baseline": str(baseline.root), "commit": baseline.commit}))
    return 0


VERBS = (
    "describe",
    "check-input",
    "check",
    "prepare",
    "swap",
    "reset",
    "snapshot",
    "idle",
    "watch",
    "collect",
    "validate",
    "verify-evidence",
    "reset-incidents",
    "verify-start",
    "teardown",
    "transcripts",
)


#: Verbs of the lanes subject contract (benchmarks/lanes/docs/contract.md) this hook set does not implement: it answers
#: "unsupported" (exit 64, last stdout line {"unsupported": true}); `lanes` then runs its own checks or skips the verb.
UNSUPPORTED_VERBS = ("preflight", "export-artifact", "verify-artifact", "reseed")


#: Verbs that end a run or start a lane over: the next ``idle`` is an inject gate (``end_run``).
RUN_BOUNDARY_VERBS = frozenset({"prepare", "swap", "reset", "snapshot", "collect", "reset-incidents", "teardown"})


def main(argv: list[str] | None = None) -> int:
    args = sys.argv[1:] if argv is None else argv
    if args and args[0] in UNSUPPORTED_VERBS:
        print(json.dumps({"unsupported": True}), flush=True)
        return 64
    if not args or args[0] not in (*VERBS, "baseline"):
        print(f"usage: python -m benchmarks.sdobench.hooks {{{','.join(VERBS)},baseline}}", file=sys.stderr)
        return 2
    eks.export_entry_host(os.environ)
    verb, env = args[0], os.environ
    try:
        if verb in RUN_BOUNDARY_VERBS:
            end_run(env)
        if verb == "baseline":
            return baseline_main(args[1:])
        if verb == "watch":
            return watch(env)
        verbs: dict[str, Callable[[Mapping[str, str]], int]] = {
            "describe": describe,
            "check-input": check_input,
            "check": check,
            "prepare": prepare,
            "swap": swap,
            "reset": reset,
            "snapshot": snapshot,
            "idle": idle,
            "collect": collect,
            "validate": validate,
            "verify-evidence": verify_evidence,
            "reset-incidents": reset_incidents_verb,
            "verify-start": verify_start_verb,
            "teardown": teardown,
            "transcripts": transcripts,
        }
        return verbs[verb](env)
    except (HookError, ValueError, OSError, subprocess.SubprocessError) as exc:
        reason = " ".join(str(exc).split()) or type(exc).__name__
        if isinstance(exc, SnapshotNotIdle):
            # the manager reads the last STDOUT line ({"golden": "kept", ...}); the reason goes to stderr, which it logs
            print(f"error: {reason}", file=sys.stderr, flush=True)
            return 1
        print(reason if verb == "check" else f"error: {reason}", flush=True)
        return 1


if __name__ == "__main__":
    sys.exit(main())
