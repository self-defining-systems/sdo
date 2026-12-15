#!/usr/bin/env python3
"""Fail if a tracked YAML file is not standard YAML, or if the repository's own
YAML reader (internal/apppack, a small subset) reads it differently.

Every tracked .yaml/.yml file must load with PyYAML, except Helm templates (the
templates/ directory of a chart, which are Go templates, not YAML). Every
single-document file outside a Helm chart that the Go reader also accepts must
decode to the same value in both readers, so an unquoted ": " inside a scalar
or a flow item cannot mean one thing to sdobench and another to every other tool.

Usage: scripts/check-yaml.py [--no-go] [FILE...]
Requires PyYAML (pip install pyyaml) and, without --no-go, Go.
"""

from __future__ import annotations

import datetime
import json
import subprocess
import sys
from pathlib import Path

import yaml

# The directory holding scripts/; the repository root today, a subdirectory once vendored elsewhere.
BASE = Path(__file__).resolve().parent.parent


def tracked_yaml() -> list[Path]:
    out = subprocess.run(
        ["git", "ls-files", "-z", "--", "*.yaml", "*.yml"],
        cwd=BASE,
        check=True,
        capture_output=True,
    ).stdout
    return [BASE / p for p in out.decode().split("\0") if p]


def chart_root(path: Path) -> Path | None:
    for d in path.parents:
        if d == BASE.parent:
            return None
        if (d / "Chart.yaml").is_file():
            return d
    return None


def helm_template(path: Path) -> bool:
    root = chart_root(path)
    if root is None:
        return False
    rel = path.relative_to(root).parts
    # templates/ of the chart or of any subchart under charts/<name>/.
    return "templates" in rel[:-1]


def norm(x):
    if isinstance(x, dict):
        return {str(k): norm(v) for k, v in x.items()}
    if isinstance(x, list):
        return [norm(v) for v in x]
    if isinstance(x, (datetime.date, datetime.datetime)):
        # PyYAML reads an unquoted 2026-01-02 as a date; the Go reader keeps the text.
        return x.isoformat()
    if isinstance(x, bool) or x is None:
        return x
    if isinstance(x, (int, float)):
        return float(x)
    return x


def first_diff(a, b, path=""):
    if type(a) is not type(b):
        return path or "/", a, b
    if isinstance(a, dict):
        for k in sorted(set(a) | set(b)):
            if k not in a or k not in b:
                return f"{path}/{k}", a.get(k, "<missing>"), b.get(k, "<missing>")
            d = first_diff(a[k], b[k], f"{path}/{k}")
            if d:
                return d
        return None
    if isinstance(a, list):
        if len(a) != len(b):
            return path or "/", f"{len(a)} items", f"{len(b)} items"
        for i, (x, y) in enumerate(zip(a, b)):
            d = first_diff(x, y, f"{path}[{i}]")
            if d:
                return d
        return None
    return None if a == b else (path or "/", a, b)


def go_values(paths: list[Path]) -> dict[Path, dict]:
    if not paths:
        return {}
    out = subprocess.run(
        ["go", "run", "./scripts/yamljson", *map(str, paths)],
        cwd=BASE,
        check=True,
        capture_output=True,
        text=True,
    ).stdout
    return {Path(r["path"]): r for r in map(json.loads, out.splitlines())}


def main(argv: list[str]) -> int:
    use_go = "--no-go" not in argv
    args = [a for a in argv if a != "--no-go"]
    files = [Path(a).resolve() for a in args] if args else tracked_yaml()
    errors: list[str] = []
    compare: dict[Path, object] = {}
    for f in files:
        if helm_template(f):
            continue
        rel = f.relative_to(BASE)
        try:
            docs = list(yaml.safe_load_all(f.read_text()))
        except yaml.YAMLError as e:
            errors.append(f"{rel}: not standard YAML: {' '.join(str(e).split())}")
            continue
        if use_go and len(docs) == 1 and chart_root(f) is None:
            compare[f] = docs[0]
    for f, r in go_values(list(compare)).items():
        if "error" in r:
            continue  # not a file the Go reader handles (e.g. a Kubernetes manifest)
        d = first_diff(norm(compare[f]), norm(r.get("value")))
        if d:
            where, std, ours = d
            errors.append(
                f"{f.relative_to(BASE)}: {where}: standard YAML reads {std!r:.120}, "
                f"sdobench reads {ours!r:.120}; quote the value"
            )
    for e in errors:
        print(e, file=sys.stderr)
    if errors:
        print(f"error: {len(errors)} YAML problem(s)", file=sys.stderr)
        return 1
    print(f"ok: {len(files)} YAML files ({len(compare)} compared with the Go reader)")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
