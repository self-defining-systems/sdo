"""Timing completeness of SDOBench runs: every fault member's arrival, the page, each repaired member's repair write and
the users' recovery, each with its source, from the collected evidence only (no cluster).

Every value is observed, never imputed: a member or run that lacks one is a gap, named with why. A gap is reported,
never graded: grades stay the grader's.

- arrival: the grader's `injected_at` per member (`fault_repairs`, with the effect's earlier time when known);
- page: when the arm was paged (SDO: its own incident page or the harness's fallback page; the other arms: the
  harness page that started their session);
- repair write: the member's attributable repair write (`fault_repairs`), plus the grader's own state sample when the
  record has one;
- recovery: when users recovered by the grader's per-second user series (the second after the last bad second), and
  SDO's own Recovered time where it exists.

`python -m benchmarks.sdobench.timing_check RUN...` prints one JSON line per run; `--summary` prints the coverage per
arm; `--lanes` checks the one run of `$BENCH_RUN_DIR` (or the argument), writes `timing-check.json` into it and prints
`{"complete": ..., "gaps": [...], "summary": ...}` last, for the lanes run check that runs before the lane is released.
"""

from __future__ import annotations

import argparse
import collections
import json
import os
import sys
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import TYPE_CHECKING, Any

from benchmarks.sdobench.fault_repairs import MemberRepair, _members, member_repairs
from benchmarks.sdobench.row_metrics import _object, _objects, _read, _seconds, _time, inject_at, measure

if TYPE_CHECKING:
    from collections.abc import Iterable

#: Fields a gap can name.
FIELDS = ("arrival", "page", "repair_write", "recovery")
RESULT = "timing-check.json"


@dataclass
class RunTiming:
    run: str
    arm: str
    valid: bool | None
    fixed_in_window: bool | None
    #: Users saw harm in the window (so a page is expected).
    harmed: bool | None = None
    #: Seconds after the inject.
    page_s: float | None = None
    #: sdo_own_page, sdo_fallback_page or harness_page.
    page_source: str | None = None
    users_recovered_s: float | None = None
    #: grader_user_series (the second after the last bad second); none_bad when users never saw harm.
    recovery_source: str | None = None
    sdo_recovered_s: float | None = None
    sdo_recovered_source: str | None = None
    members: list[MemberRepair] = field(default_factory=list)
    #: `<member or run>: <field> (<why>)`.
    gaps: list[str] = field(default_factory=list)

    @property
    def complete(self) -> bool:
        return not self.gaps


def _harmed(record: dict[str, Any]) -> bool:
    window = _object(record.get("window"))
    return bool(window.get("BadSeconds") or record.get("last_bad_second") is not None)


def _sdo_recovered(run: Path, inject: Any) -> tuple[float | None, str | None]:
    manifest = _read(run / "operator/evidence-manifest.json")
    for timeline in sorted(_objects(manifest.get("timelines")), key=lambda t: str(t.get("opened_at", ""))):
        for key in ("recovered_at", "health_cleared_at"):
            if (at := _seconds(inject, _time(timeline.get(key)))) is not None:
                return at, f"sdo_timeline_{key}"
    return None, None


def run_timing(run: Path) -> RunTiming:
    record = _read(run / "record.json")
    row = measure(run)
    inject = inject_at(run)
    timing = RunTiming(row.run, row.arm, row.valid, row.fixed_in_window)
    if not record:
        timing.gaps.append("run: record (no record.json)")
        return timing
    if row.arm == "sdo":
        timing.page_s = row.inject_to_page_s
        timing.page_source = f"sdo_{row.page_source}_page" if row.inject_to_page_s is not None else None
    else:
        pages = [_seconds(inject, _time(at)) for at in row.external_page_at]
        first = min((s for s in pages if s is not None), default=row.inject_to_page_s)
        timing.page_s, timing.page_source = first, "harness_page" if first is not None else None
    if row.fixed_in_window:
        if row.inject_to_last_bad_s is not None:
            timing.users_recovered_s, timing.recovery_source = row.inject_to_last_bad_s + 1, "grader_user_series"
        elif not _harmed(record):
            timing.users_recovered_s, timing.recovery_source = 0.0, "none_bad"
    if row.arm == "sdo":
        timing.sdo_recovered_s, timing.sdo_recovered_source = _sdo_recovered(run, inject)
    timing.members = member_repairs(run)
    timing.harmed = _harmed(record)
    if timing.harmed and timing.page_s is None:
        timing.gaps.append("run: page (no page reached the arm)")
    if row.fixed_in_window and timing.users_recovered_s is None:
        timing.gaps.append("run: recovery (fixed in the window, no last bad second)")
    injected = {str(m.get("name", "")) for m in _members(record) if m.get("injected") is not False}
    for member in timing.members:
        if member.member in injected and member.arrived_s is None:
            timing.gaps.append(f"{member.member}: arrival ({member.reason or 'no arrival in the record'})")
        if member.repaired and member.repaired_s is None:
            timing.gaps.append(f"{member.member}: repair_write ({member.reason})")
    return timing


def check_line(timing: RunTiming) -> dict[str, Any]:
    """The lanes answer: complete, the gaps and a one-line summary."""
    repaired = [m for m in timing.members if m.repaired]
    timed = [m for m in repaired if m.repaired_s is not None]
    summary = (
        f"{timing.arm}: {len(timing.members)} members, {len(timed)}/{len(repaired)} repairs timed, "
        f"page {'yes' if timing.page_s is not None else 'no'}, "
        f"recovery {'yes' if timing.users_recovered_s is not None else 'n.a.' if not timing.fixed_in_window else 'no'}"
    )
    return {"complete": timing.complete, "gaps": timing.gaps, "summary": summary}


def coverage(timings: Iterable[RunTiming], key: str = "arm") -> dict[str, dict[str, Any]]:
    """Per arm (or another RunTiming attribute): members, repaired, repair writes timed by source and confidence,
    state samples, pages and recoveries, and the gaps by field."""
    out: dict[str, dict[str, Any]] = {}
    for timing in timings:
        cell = out.setdefault(
            str(getattr(timing, key)),
            {
                "runs": 0,
                "members": 0,
                "arrival_timed": 0,
                "repaired": 0,
                "repair_write_timed": 0,
                "repair_write_by_confidence": collections.Counter(),
                "repair_write_by_actor": collections.Counter(),
                "state_timed": 0,
                "harmed_runs": 0,
                "page_timed": 0,
                "recovered_runs": 0,
                "recovery_timed": 0,
                "sdo_recovered_timed": 0,
                "missing": collections.Counter(),
                "missing_why": collections.Counter(),
            },
        )
        cell["runs"] += 1
        cell["members"] += len(timing.members)
        cell["arrival_timed"] += sum(1 for m in timing.members if m.arrived_s is not None)
        for member in timing.members:
            if not member.repaired:
                continue
            cell["repaired"] += 1
            cell["state_timed"] += member.state_repaired_s is not None
            if member.repaired_s is not None:
                cell["repair_write_timed"] += 1
                cell["repair_write_by_confidence"][member.confidence] += 1
                cell["repair_write_by_actor"][member.repair_source or "?"] += 1
        cell["harmed_runs"] += bool(timing.harmed)
        cell["page_timed"] += bool(timing.harmed) and timing.page_s is not None
        cell["recovered_runs"] += bool(timing.fixed_in_window)
        cell["recovery_timed"] += bool(timing.fixed_in_window) and timing.users_recovered_s is not None
        cell["sdo_recovered_timed"] += timing.sdo_recovered_s is not None
        for gap in timing.gaps:
            name, _, rest = gap.partition(": ")
            what, _, why = rest.partition(" (")
            cell["missing"][what] += 1
            cell["missing_why"][f"{what}: {why.rstrip(')')}"] += 1
    return out


def _ratio(n: int, d: int) -> str:
    return f"{n}/{d} ({100 * n / d:.0f}%)" if d else "n.a."


def summary_table(cov: dict[str, dict[str, Any]]) -> str:
    lines = [
        "| arm | runs | members | arrival | repair write (timed/repaired) | grader state | page | recovery | missing |",
        "|---|---|---|---|---|---|---|---|---|",
    ]
    for arm, c in sorted(cov.items()):
        missing = ", ".join(f"{k} {v}" for k, v in sorted(c["missing"].items())) or "none"
        lines.append(
            f"| {arm} | {c['runs']} | {c['members']} | {_ratio(c['arrival_timed'], c['members'])} | "
            f"{_ratio(c['repair_write_timed'], c['repaired'])} | {_ratio(c['state_timed'], c['repaired'])} | "
            f"{_ratio(c['page_timed'], c['harmed_runs'])} | {_ratio(c['recovery_timed'], c['recovered_runs'])} | "
            f"{missing} |"
        )
    return "\n".join(lines)


def _jsonable(timing: RunTiming) -> dict[str, Any]:
    return asdict(timing) | {"complete": timing.complete}


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("runs", type=Path, nargs="*", help="SDOBench run directories")
    parser.add_argument("--summary", action="store_true", help="print the coverage per arm as a Markdown table")
    parser.add_argument("--lanes", action="store_true", help="check one run for lanes: write timing-check.json")
    args = parser.parse_args(argv)
    runs = args.runs or ([Path(os.environ["BENCH_RUN_DIR"])] if os.environ.get("BENCH_RUN_DIR") else [])
    if not runs:
        parser.error("no run directory (argument or BENCH_RUN_DIR)")
    for run in runs:
        if not run.is_dir():
            parser.error(f"run directory does not exist: {run}")
    if args.lanes:
        if len(runs) != 1:
            parser.error("--lanes checks one run")
        timing = run_timing(runs[0])
        line = check_line(timing)
        (runs[0] / RESULT).write_text(json.dumps(_jsonable(timing), indent=1) + "\n", encoding="utf-8")
        if not timing.complete:
            print(f"TIMING GAPS {timing.run}: " + "; ".join(timing.gaps), file=sys.stderr)
        print(json.dumps(line))
        return 0
    timings = [run_timing(run) for run in runs]
    if args.summary:
        print(summary_table(coverage(timings)))
        return 0
    for timing in timings:
        print(json.dumps(_jsonable(timing), allow_nan=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
