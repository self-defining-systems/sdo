"""The plain-agent arm's one page, on a fake clock and a fake SDOBench traffic stream."""

import json
from datetime import datetime, timedelta, timezone
from pathlib import Path

from benchmarks.sdobench import row_metrics, vanilla

T0 = datetime(2026, 1, 1, tzinfo=timezone.utc)
#: SDOBench settles a second's requests this long after it.
LAG = 4
COMPOSITE = "random-faults/app-p1/s1/k3[synthetic@deploy/a&synthetic@deploy/b&synthetic@deploy/c]"


def stamp(second: float) -> str:
    return (T0 + timedelta(seconds=second)).isoformat().replace("+00:00", "Z")


class Window:
    """SDOBench's window: one traffic sample a second until ``end``; users are hurt in the seconds of ``bad``."""

    def __init__(self, tmp_path: Path, bad: list[range], end: int = 400, old_pin: bool = False):
        self.bad = sorted(second for span in bad for second in span)
        self.end, self.old_pin = end, old_pin
        self.now, self.published = 0.0, 0
        self.traffic = tmp_path / "traffic.jsonl"
        self.traffic.touch()
        self.sessions: list[tuple[float, float]] = []

    def clock(self) -> float:
        return T0.timestamp() + self.now

    def sleep(self, seconds: float) -> None:
        self.now += seconds
        with self.traffic.open("a") as stream:
            while self.published + 1 <= min(self.now, self.end):
                self.published += 1
                through = self.published - LAG
                seen = [second for second in self.bad if second < through]
                sample = {
                    "inject_at": stamp(0),
                    "observed_at": stamp(self.published),
                    "through": stamp(through),
                    "requests": self.published,
                    "first_bad": {"Start": stamp(seen[0])} if seen else None,
                }
                if not self.old_pin:
                    sample["last_bad"] = {"Start": stamp(seen[-1])} if seen else None
                # A pin without last_bad stops at the first bad bucket.
                if not (self.old_pin and len(seen) > 1):
                    stream.write(json.dumps(sample) + "\n")

    def session(self, env, target: Path, cutoff: float) -> dict:
        started = self.now
        self.sessions.append((started, cutoff - T0.timestamp()))
        self.sleep(40)
        number = len(self.sessions)
        return {
            "started_at": stamp(started),
            "ended_at": stamp(self.now),
            "seconds": self.now - started,
            "session_id": f"s{number}",
            "capped": False,
            "exit": 0,
            "result_event": True,
            "is_error": False,
            "usage": {"input_tokens": 10 * number, "output_tokens": number, "cache_creation": {"ephemeral": 1}},
            "total_cost_usd": 0.5,
            "summary": f"cause {number}",
        }


def run(
    tmp_path: Path, window: Window, fault: str = COMPOSITE, extra: dict[str, str] | None = None
) -> tuple[list[dict], dict, dict]:
    target = tmp_path / "vanilla" / "run"  # where lanes' collect looks for this run
    target.mkdir(parents=True)
    env = {
        "BENCH_LANE_DIR": str(tmp_path),
        "BENCH_FAULT": fault,
        "SDOBENCH_TRAFFIC": str(window.traffic),
        "SDOBENCH_DEADLINE": stamp(1000),
        "SDOBENCH_REPORT": str(tmp_path / "report.json"),
        **(extra or {}),
    }
    window.sleep(10)  # the first onset has settled: the watch hook launched the supervisor
    vanilla.respond(env, target, T0.timestamp(), session=window.session, clock=window.clock)
    pages = [json.loads(line) for line in (target / vanilla.PAGES).read_text().splitlines()]
    done, usage = (json.loads((target / name).read_text()) for name in ("done.json", "usage.json"))
    return pages, done, usage


def test_harm_that_recurs_after_a_quiet_period_pages_no_one_again(tmp_path):
    """The plain baseline is stock Claude Code: paged once, at the first harmed user second, and never again."""
    window = Window(tmp_path, [range(5, 30), range(100, 130), range(200, 220)])
    pages, done, usage = run(tmp_path, window)
    assert [(p["page"], p["session_id"], p["onset"][:19]) for p in pages] == [(1, "s1", "2026-01-01T00:00:05")]
    # The one session gets the inject's 25 minutes.
    [(started, cutoff)] = window.sessions
    assert (started, cutoff) == (10, vanilla.AGENT_SECONDS)
    assert usage == {"input_tokens": 10, "output_tokens": 1, "cache_creation": {"ephemeral": 1}, "total_cost_usd": 0.5}
    assert (done["pages"], done["agent_seconds"], done["result_event"], done["exit"]) == (1, 40, True, 0)
    assert (done["started_at"], done["ended_at"]) == (stamp(10), stamp(50))
    assert "repage" not in done
    assert json.loads((tmp_path / "report.json").read_text()) == {"summary": "cause 1"}


def test_an_unreadable_traffic_stream_still_pages(tmp_path):
    window = Window(tmp_path, [range(5, 30)])
    window.traffic.write_text("not json\n")
    pages, done, _ = run(tmp_path, window)
    assert ([p["onset"] for p in pages], done["pages"]) == ([None], 1)


def test_an_older_pin_without_last_bad_is_a_complete_row(tmp_path, monkeypatch):
    pages, done, _ = run(tmp_path, Window(tmp_path, [range(5, 30), range(100, 130)], old_pin=True), COMPOSITE)
    assert [p["onset"][:19] for p in pages] == ["2026-01-01T00:00:05"]
    monkeypatch.setattr(vanilla, "cell_problems", lambda dest, arm: [])
    assert vanilla.problems_of(tmp_path, done) == []


def test_a_session_without_a_result_leaves_totals_unknown(tmp_path):
    window = Window(tmp_path, [range(5, 30)])
    whole = window.session

    def capped(env, target, cutoff):
        record = whole(env, target, cutoff)
        return record | {"capped": True, "exit": None, "result_event": False, "usage": {}, "total_cost_usd": None}

    window.session = capped
    pages, done, usage = run(tmp_path, window)
    assert usage == {"total_cost_usd": None}
    assert pages[0]["total_cost_usd"] is None
    assert (done["capped"], done["exit"], done["result_event"]) == (True, None, False)


def test_row_metrics_count_only_the_agents_own_time(tmp_path):
    op = tmp_path / "operator"
    op.mkdir()
    (op / "done.json").write_text(
        json.dumps({"started_at": stamp(10), "ended_at": stamp(300), "pages": 2, "agent_seconds": 80})
    )
    (op / "usage.json").write_text('{"input_tokens": 30, "output_tokens": 3, "total_cost_usd": 1.0}')
    row = row_metrics.measure(tmp_path)
    assert (row.arm, row.agent_wall_s, row.responder_cost_usd) == ("vanilla", 80, 1.0)
