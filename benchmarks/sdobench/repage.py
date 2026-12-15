"""The harm-episode rule by which the harness pages SDO's responder again (``observe.py --fallback-page-after``).

SDO keeps watching after a recovery and opens a new incident for later harm; when its detectors miss an episode, the
harness pages it through the external-incident inbox. The rule reads only SDOBench's live traffic stream
(``SDOBENCH_TRAFFIC``: the run's own workload and the grader's bad-second rule), never the fault: a harm episode ends
once users had no bad second for :data:`QUIET_SECONDS`, and a bad second after that starts a new one. The plain Claude
Code baseline (``vanilla.py``) is not re-paged: it is paged once, at the first harmed second.
"""

from __future__ import annotations

import json
import re
from dataclasses import dataclass
from datetime import datetime, timedelta
from typing import TYPE_CHECKING, Any

if TYPE_CHECKING:
    from collections.abc import Mapping
    from pathlib import Path

#: SDO's default ``detection.stability_window``: how long its alerts must stay clear before an incident is Recovered.
QUIET_SECONDS = 15.0
#: SDOBench publishes a sample every second until the window ends; this long without one means it ended.
STALL_SECONDS = 15.0


def page_limit(fault: str) -> int:
    """The faults of an SDOBench problem ID plus one. A composite lists its members as ``name[a&b&...]``."""
    members = fault.partition("[")[2].rpartition("]")[0]
    faults = [m for m in members.split("&") if m and not m.startswith("decoy")]
    return max(len(faults), 1) + 1


def parse_time(value: str) -> datetime:
    """A Go RFC 3339 timestamp (``Z``, up to nanoseconds)."""
    text = re.sub(r"\.(\d+)", lambda m: "." + m[1][:6].ljust(6, "0"), value.replace("Z", "+00:00"))
    return datetime.fromisoformat(text)


def first_bad_start(sample: Mapping[str, Any]) -> datetime | None:
    """The first harmed user second in a traffic sample (SDOBench's first bad bucket, ``Start``), None before any."""
    bad = sample.get("first_bad")
    value = bad.get("Start") if isinstance(bad, dict) else bad
    try:
        return parse_time(value) if isinstance(value, str) and value else None
    except ValueError:
        return None


def traffic_first_bad(path: Path) -> datetime | None:
    """The first harmed user second the traffic stream has published so far; None while users are unharmed."""
    with path.open("rb") as traffic:
        for line in traffic:
            if not line.endswith(b"\n"):
                break
            found = first_bad_start(json.loads(line))
            if found is not None:
                return found
    return None


@dataclass
class Harm:
    """The harm episodes seen in the traffic samples, fed in order."""

    quiet: float = QUIET_SECONDS
    #: The first bad second of the newest episode, and the newest bad second.
    episode: datetime | None = None
    last_bad: datetime | None = None
    #: Whether the newest episode is still going: its quiet period has not passed.
    harmed: bool = False
    #: An SDOBench pin without ``last_bad`` stops publishing at the first bad second: no later onset can be seen.
    unsupported: bool = False

    def observe(self, sample: Mapping[str, Any]) -> None:
        if "last_bad" not in sample:
            self.unsupported = True
            return
        quiet = timedelta(seconds=self.quiet)
        bad = sample["last_bad"]
        if bad:
            at = parse_time(bad["Start"])
            if self.last_bad is None:
                self.episode = parse_time(sample["first_bad"]["Start"])
            elif at - self.last_bad - timedelta(seconds=1) >= quiet:
                # The quiet period passed between two bad seconds, perhaps between two samples read at once.
                self.episode = at
            if self.last_bad is None or at > self.last_bad:
                self.last_bad = at
        if self.last_bad is None:
            return
        # A bucket covers one second; ``through`` is the exclusive end of what has settled.
        self.harmed = parse_time(sample["through"]) - self.last_bad - timedelta(seconds=1) < quiet


class Traffic:
    """The complete lines of the traffic stream, each returned once."""

    def __init__(self, path: Path):
        self.path = path
        self.offset = 0

    def drain(self) -> list[dict[str, Any]]:
        samples = []
        with self.path.open("rb") as source:
            source.seek(self.offset)
            for line in source:
                if not line.endswith(b"\n"):
                    break
                self.offset += len(line)
                samples.append(json.loads(line))
        return samples
