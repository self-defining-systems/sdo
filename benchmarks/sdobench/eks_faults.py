"""Which sdobench faults an EKS lane can run.

sdobench refuses a fault whose steps include a ``NodeLevel`` action on a lane whose nodes cannot be reached
(``env.Env.HasNodes``): those actions write cgroup files, fill ``/dev/shm`` or read ``/proc`` inside a node, or build a
patched image and load it into a kind node. An EKS lane has no node the host can reach, so the same faults are not for
it. Everything else a fault does goes through the Kubernetes API, ``kubectl exec`` or the app's own protocols.

The verdict is read from an sdobench checkout, never listed by hand: a fault template is a YAML file
(``examples/*/faults`` or ``templates``) whose steps name actions, and an action is a Go ``Spec`` with ``Name`` and
optionally ``NodeLevel``.

``python -m benchmarks.sdobench.eks_faults matrix --sdobench DIR --points points.tsv [--out F]`` writes the matrix;
``... filter --sdobench DIR ID...`` prints the instance ids an EKS lane can run, in order. A composite is
kept only when every member is compatible.
"""

from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import TYPE_CHECKING, Any

if TYPE_CHECKING:
    from collections.abc import Iterable, Sequence

SCHEMA = "sdobench.eks-faults/v1"
_SPEC_NAME = re.compile(r'\bName:\s*"([a-z0-9-]+)"')
_NODE_LEVEL = re.compile(r"\bNodeLevel:\s*true\b")
_IMAGE_MIRROR = re.compile(r"\bImageMirror:\s*true\b")
_ACTION_REF = re.compile(r"^\s*(?:-\s*)?action:\s*([a-z0-9-]+)\s*$", re.MULTILINE)
#: Why a known node-level action rules a fault out (an action not listed gets the generic reason).
REASONS = {
    "cgroup-throttle": "writes a container's cgroup (cpu.max, io.max) from the node",
    "build-and-deploy-patched-image": "builds a patched image on the host and loads it into the kind node",
    "shm-fill": "fills the pod's /dev/shm from the node",
    "connection-hold": "runs a client inside the dependency pod's network namespace from the node",
    "link-shape": "shapes the pod's egress with tc netem from the node",
    "fd-limit": "lowers a process's open-files limit with prlimit from the node",
    "retag-image": "loads the retagged host image into the kind node",
    "http-call": "sends the request from a node",
    "admission-mutator": "runs its webhook backend on the host and reaches it from the node",
}


class FaultSpecError(RuntimeError):
    """A fault template the checkout does not have, or a checkout that is not an sdobench tree."""


@dataclass(frozen=True)
class Verdict:
    template: str
    ok: bool
    actions: tuple[str, ...] = ()
    reason: str = ""


def node_level_actions(sdobench: Path) -> set[str]:
    """The names of the actions whose ``Spec`` says ``NodeLevel: true``, except those that also say
    ``ImageMirror: true`` (their only node access is delivering a built image, which an EKS lane does through its
    registry mirror; an sdobench revision before that field lists them)."""
    found: set[str] = set()
    sources = sorted((sdobench / "internal" / "actions").glob("*/*.go"))
    if not sources:
        raise FaultSpecError(f"{sdobench} has no internal/actions: not an sdobench checkout")
    for source in sources:
        if source.name.endswith("_test.go"):
            continue
        text = source.read_text()
        if _NODE_LEVEL.search(text) and not _IMAGE_MIRROR.search(text):
            found.update(_SPEC_NAME.findall(text)[:1])
    return found


def _template_file(sdobench: Path, template: str) -> Path:
    for pattern in (f"examples/*/faults/{template}.yaml", f"templates/{template}.yaml"):
        for path in sorted(sdobench.glob(pattern)):
            return path
    raise FaultSpecError(f"no fault template {template!r} under {sdobench}")


def template_of(instance_id: str) -> str:
    return instance_id.split("@", 1)[0]


def classify(sdobench: Path, instance_ids: Iterable[str]) -> dict[str, Verdict]:
    """Verdict per template of the given instance ids (a template is judged once)."""
    node = node_level_actions(sdobench)
    out: dict[str, Verdict] = {}
    for instance_id in instance_ids:
        template = template_of(instance_id)
        if template in out:
            continue
        used = tuple(dict.fromkeys(_ACTION_REF.findall(_template_file(sdobench, template).read_text())))
        blocked = tuple(a for a in used if a in node)
        reason = "; ".join(f"{a} {REASONS.get(a, 'needs access to the cluster nodes')}" for a in blocked)
        out[template] = Verdict(template, not blocked, blocked, f"node-level step: {reason}" if blocked else "")
    return out


def keep_eks_ok(sdobench: Path, instance_ids: Sequence[str]) -> list[str]:
    members = [_member_ids(instance_id) for instance_id in instance_ids]
    verdicts = classify(sdobench, (member for group in members for member in group))
    return [
        instance_id
        for instance_id, group in zip(instance_ids, members, strict=True)
        if all(verdicts[template_of(member)].ok for member in group)
    ]


def _member_ids(instance_id: str) -> list[str]:
    name, bracket, payload = instance_id.partition("[")
    if not name or not bracket or "@" in name:
        return [instance_id]
    members = payload.removesuffix("]").split("&")
    if not payload.endswith("]") or len(members) < 2 or any("@" not in member for member in members):
        raise FaultSpecError(f"invalid composite instance id: {instance_id!r}")
    return members


def read_points(path: Path) -> list[tuple[str, str, str]]:
    """``(app, family template, short)`` rows of a points file (tab separated; ``#`` lines are comments)."""
    rows = []
    for line in path.read_text().splitlines():
        if line.strip() and not line.startswith("#"):
            app, family, short, *_ = line.split("\t")
            rows.append((app, family, short))
    return rows


def matrix(sdobench: Path, points: Sequence[tuple[str, str, str]], *, revision: str) -> dict[str, Any]:
    verdicts = classify(sdobench, [family for _, family, _ in points])
    families: dict[str, dict[str, Any]] = {}
    for app, family, short in points:
        v = verdicts[family]
        entry: dict[str, Any] = {"app": app, "template": family, "eks": v.ok, "reason": v.reason}
        if not v.ok:
            entry["actions"] = list(v.actions)
        families[short] = entry
    return {
        "schema": SCHEMA,
        "sdobench_rev": revision,
        "node_level_actions": sorted(node_level_actions(sdobench)),
        "families": families,
    }


def _revision(sdobench: Path) -> str:
    done = subprocess.run(
        ["git", "-C", str(sdobench), "rev-parse", "--short=7", "HEAD"], capture_output=True, text=True, check=False
    )
    return done.stdout.strip() or "unknown"


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=(__doc__ or "").split("\n\n")[0])
    sub = parser.add_subparsers(dest="command", required=True)
    m = sub.add_parser("matrix", help="the EKS verdict of each family of a points file")
    m.add_argument("--sdobench", type=Path, required=True)
    m.add_argument("--points", type=Path, required=True)
    m.add_argument("--out", type=Path)
    f = sub.add_parser("filter", help="print the instance ids an EKS lane can run")
    f.add_argument("--sdobench", type=Path, required=True)
    f.add_argument("ids", nargs="+")
    args = parser.parse_args(argv)
    try:
        if args.command == "matrix":
            text = json.dumps(
                matrix(args.sdobench, read_points(args.points), revision=_revision(args.sdobench)),
                indent=1,
                sort_keys=True,
            )
            if args.out:
                args.out.write_text(text + "\n")
            else:
                print(text)
        else:
            print("\n".join(keep_eks_ok(args.sdobench, args.ids)))
    except FaultSpecError as exc:
        print(exc, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
