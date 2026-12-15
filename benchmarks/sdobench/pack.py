"""Build the two inputs of an attached sdobench run from an sdobench app pack.

* The SDO application repository: the pack's manifests as plain source, plus the deployment override
  (``.sdo/deployment/plan.yaml``, committed as a human) that names exactly those manifests, so ``sdo-operator host``
  deploys them as they are (the deployer agent runs only if that deploy fails). SDO then owns the app's desired state.
* The attached pack: the same journeys, entry and app-specific faults, but ``up`` only waits for the app and
  ``down`` refuses, so sdobench never deploys over or removes what SDO operates (``sdobench run --skip-reset``).
"""

from __future__ import annotations

import json
import shutil
import subprocess
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import yaml

_CONFIG_TYPE = "type.googleapis.com/sdodev.contracts.v1alpha1."
WORKLOAD_KINDS = frozenset({"Deployment", "StatefulSet", "DaemonSet", "Job"})
MANIFEST_DIR = "k8s"

_UP = """#!/usr/bin/env bash
# Attached pack: the app belongs to the operator. Wait until it serves; never apply anything.
set -euo pipefail
CTX="${KUBE_CONTEXT:-kind-${KIND_CLUSTER:-sdobench}}"
kubectl --context "$CTX" -n "$NAMESPACE" wait --for=condition=Available deploy --all --timeout="${WAIT_TIMEOUT:-300s}"
"""

_DOWN = """#!/usr/bin/env bash
echo "attached pack: the app in $NAMESPACE belongs to its operator; sdobench must not remove it" >&2
echo "(use sdobench run --skip-reset)" >&2
exit 1
"""


class PackError(ValueError):
    """An sdobench pack cannot be turned into an SDO application or an attached pack."""


@dataclass(frozen=True)
class SourcePack:
    """An sdobench app pack directory (``app.yaml``, journeys, ``manifests/``, optional ``faults/``)."""

    root: Path

    def __post_init__(self) -> None:
        if not isinstance(self.root, Path):
            raise TypeError("root must be a Path")
        if not (self.root / "app.yaml").is_file():
            raise PackError(f"{self.root} has no app.yaml")
        if not (self.root / "manifests").is_dir():
            raise PackError(f"{self.root} has no manifests/ directory (only plain-manifest packs are supported)")

    def app(self) -> dict[str, Any]:
        data = yaml.safe_load((self.root / "app.yaml").read_text())
        if not isinstance(data, dict) or not isinstance(data.get("entry"), dict):
            raise PackError(f"{self.root}/app.yaml has no entry")
        return data

    def manifests(self) -> list[Path]:
        files = sorted(p for p in (self.root / "manifests").iterdir() if p.suffix in {".yaml", ".yml"})
        if not files:
            raise PackError(f"{self.root}/manifests holds no YAML files")
        return files


def workloads(manifests: list[Path]) -> list[tuple[str, str]]:
    """(kind, name) of every workload object in the manifests, in file order."""
    found: list[tuple[str, str]] = []
    for path in manifests:
        for doc in yaml.safe_load_all(path.read_text()):
            if not isinstance(doc, dict) or doc.get("kind") not in WORKLOAD_KINDS:
                continue
            name = (doc.get("metadata") or {}).get("name")
            if not isinstance(name, str) or not name:
                raise PackError(f"{path}: a {doc['kind']} has no name")
            if (doc.get("metadata") or {}).get("namespace"):
                raise PackError(f"{path}: {doc['kind']}/{name} sets a namespace; pack manifests must not")
            found.append((doc["kind"], name))
    if not found:
        raise PackError("the manifests declare no workload")
    return found


def images(manifests: list[Path]) -> list[str]:
    """Every container image reference the manifests name, sorted and unique."""
    found: set[str] = set()
    for path in manifests:
        for doc in yaml.safe_load_all(path.read_text()):
            if not isinstance(doc, dict) or doc.get("kind") not in WORKLOAD_KINDS:
                continue
            spec = ((doc.get("spec") or {}).get("template") or {}).get("spec") or {}
            for container in [*(spec.get("initContainers") or []), *(spec.get("containers") or [])]:
                if isinstance(container, dict) and isinstance(container.get("image"), str):
                    found.add(container["image"])
    return sorted(found)


def deployment_plan(manifests: list[Path], namespace: str) -> dict[str, Any]:
    """ProtoJSON ``DeploymentPlan`` override: the raw renderer over ``k8s/`` (the app's ``src/`` is never deployed)."""
    if not namespace:
        raise ValueError("namespace is required")
    if not workloads(manifests):
        raise ValueError("the pack's manifests declare no workload")
    return {
        "source": {"renderer_id": "raw", "config": {"@type": _CONFIG_TYPE + "RawRenderConfig", "paths": [MANIFEST_DIR]}}
    }


OVERRIDE_PATH = ".sdo/deployment/plan.yaml"


def commit_override(repository: Path, plan: dict[str, Any]) -> None:
    """Commit the override into the app repository as a human, like an engineer; a repeat commits nothing."""
    path = repository / OVERRIDE_PATH
    text = json.dumps(plan, separators=(",", ":"), sort_keys=True) + "\n"
    if path.is_file() and path.read_text() == text:
        return
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    git = [
        "git",
        "-C",
        str(repository),
        "-c",
        "user.name=sdobench adapter",
        "-c",
        "user.email=sdobench-adapter@invalid",
    ]
    subprocess.run([*git, "add", "--force", "--", OVERRIDE_PATH], check=True, timeout=60)
    subprocess.run(
        [*git, "commit", "-q", "-m", "sdo: record the deployment override\n\nSDO-Actor: human\nSDO-Phase: initial"],
        check=True,
        timeout=60,
    )


SOURCE_DIR = "src"
# Upstream deployment files would contradict the pack's manifests, and vendored modules only add bulk.
_SOURCE_SKIP = shutil.ignore_patterns(".git", "vendor", "kubernetes", "helm-chart", "openshift", "knative")


def write_app_repository(pack: SourcePack, out: Path, *, description: str, source: Path | None = None) -> Path:
    """A fresh Git repository at ``out``: the pack's manifests under ``k8s/``, the app's source code (when given)
    under ``src/`` so SDO's agents can ground their work in it, and one commit."""
    if out.exists() and any(out.iterdir()):
        raise PackError(f"{out} is not empty")
    (out / MANIFEST_DIR).mkdir(parents=True)
    for path in pack.manifests():
        shutil.copy2(path, out / MANIFEST_DIR / path.name)
    if source is not None:
        if not source.is_dir():
            raise PackError(f"source {source} is not a directory")
        shutil.copytree(source, out / SOURCE_DIR, ignore=_SOURCE_SKIP, symlinks=True)
    (out / "README.md").write_text(description.rstrip() + "\n")
    git = ["git", "-C", str(out), "-c", "user.name=sdobench adapter", "-c", "user.email=sdobench-adapter@invalid"]
    subprocess.run([*git[:3], "init", "-q", "-b", "main"], check=True)
    subprocess.run([*git, "add", "-A"], check=True)
    subprocess.run([*git, "commit", "-q", "-m", "application source: plain manifests"], check=True)
    return out


def write_attached_pack(pack: SourcePack, out: Path) -> Path:
    """The pack sdobench runs against an app its operator deployed: same entry, journeys and faults."""
    app = pack.app()
    journeys = app.get("journeys", "journeys.yaml")
    if not (pack.root / journeys).is_file():
        raise PackError(f"{pack.root} has no {journeys}")
    out.mkdir(parents=True, exist_ok=True)
    attached = {"name": app["name"], "up": "./up.sh", "down": "./down.sh", "entry": app["entry"], "journeys": journeys}
    seed = app.get("seed")
    if seed:
        if not (pack.root / seed).is_file():
            raise PackError(f"{pack.root} has no {seed}")
        attached["seed"] = seed
        shutil.copy2(pack.root / seed, out / seed)
    (out / "app.yaml").write_text(json.dumps(attached, indent=2) + "\n")
    shutil.copy2(pack.root / journeys, out / journeys)
    if (pack.root / "faults").is_dir():
        shutil.copytree(pack.root / "faults", out / "faults", dirs_exist_ok=True)
    for name, text in (("up.sh", _UP), ("down.sh", _DOWN)):
        (out / name).write_text(text)
        (out / name).chmod(0o755)
    return out
