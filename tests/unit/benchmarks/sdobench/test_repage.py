"""The harm-episode rule SDO's fallback paging uses (:mod:`benchmarks.sdobench.repage`)."""

import re
from datetime import datetime, timedelta, timezone
from pathlib import Path

import pytest

from benchmarks.sdobench import repage

T0 = datetime(2026, 1, 1, tzinfo=timezone.utc)


@pytest.mark.parametrize(
    ("fault", "limit"),
    [
        ("synthetic@deploy/a", 2),
        ("random-faults/app-p1/s1/k3[synthetic@deploy/a&synthetic@deploy/b&synthetic@deploy/c]", 4),
        ("name[a@x&decoy-note@y&b@z]", 3),
        ("", 2),
    ],
)
def test_page_limit(fault, limit):
    assert repage.page_limit(fault) == limit


@pytest.mark.parametrize(
    "text", ["2026-01-01T00:00:05Z", "2026-01-01T00:00:05.1234567Z", "2026-01-01T00:00:05.5+00:00"]
)
def test_go_timestamps_parse(text):
    assert repage.parse_time(text).replace(microsecond=0) == T0 + timedelta(seconds=5)


def test_the_quiet_period_is_sdos_stability_window():
    root = Path(__file__).resolve().parents[4]
    config = (root / "sdo/operator/contracts/settings/config.go").read_text()
    found = re.search(r"StabilityWindow: Duration\((\d+) \* time\.Second\)", config)
    assert found
    assert float(found[1]) == repage.QUIET_SECONDS
    assert "stability_window" not in (root / "benchmarks/sdobench/sdo-bench.yaml").read_text()


def episodes(bad: list[range], end: int = 300, lag: int = 4) -> list[datetime]:
    """The episode starts :class:`repage.Harm` sees in one SDOBench sample a second, users hurt in ``bad``."""
    seconds = sorted(s for span in bad for s in span)
    harm, starts = repage.Harm(), []
    for published in range(1, end):
        through = published - lag
        seen = [s for s in seconds if s < through]
        at = lambda s: (T0 + timedelta(seconds=s)).isoformat()  # noqa: E731
        harm.observe(
            {
                "through": at(through),
                "first_bad": {"Start": at(seen[0])} if seen else None,
                "last_bad": {"Start": at(seen[-1])} if seen else None,
            }
        )
        if harm.episode is not None and (not starts or starts[-1] != harm.episode):
            starts.append(harm.episode)
    return starts


@pytest.mark.parametrize(
    ("bad", "starts"),
    [
        # Bad again within the quiet period: the same episode, as SDO's incident that was never Recovered.
        ([range(5, 60), range(60 + int(repage.QUIET_SECONDS) - 1, 90)], [5]),
        # Exactly the quiet period is enough.
        ([range(5, 60), range(60 + int(repage.QUIET_SECONDS), 90)], [5, 60 + int(repage.QUIET_SECONDS)]),
        ([range(5, 30), range(100, 130), range(200, 220)], [5, 100, 200]),
    ],
)
def test_a_bad_second_after_the_quiet_period_starts_a_new_episode(bad, starts):
    assert episodes(bad) == [T0 + timedelta(seconds=s) for s in starts]


def test_harmed_holds_until_the_quiet_period_passes():
    harm = repage.Harm()
    at = lambda s: (T0 + timedelta(seconds=s)).isoformat()  # noqa: E731
    bad = {"Start": at(5)}
    harm.observe({"through": at(6), "first_bad": bad, "last_bad": bad})
    assert harm.harmed
    harm.observe({"through": at(6 + repage.QUIET_SECONDS - 1), "first_bad": bad, "last_bad": bad})
    assert harm.harmed
    harm.observe({"through": at(6 + repage.QUIET_SECONDS), "first_bad": bad, "last_bad": bad})
    assert not harm.harmed


def test_a_pin_without_last_bad_is_unsupported():
    harm = repage.Harm()
    harm.observe({"through": T0.isoformat(), "first_bad": None})
    assert harm.unsupported
