"""The harm-episode rule SDO's fallback paging uses (:mod:`benchmarks.fuzzops.repage`)."""

import re
from datetime import datetime, timedelta, timezone
from pathlib import Path

import pytest

from benchmarks.fuzzops import repage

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
    assert "stability_window" not in (root / "benchmarks/fuzzops/sdo-bench.yaml").read_text()
