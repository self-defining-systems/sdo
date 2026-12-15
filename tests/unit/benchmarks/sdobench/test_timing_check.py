"""Timing completeness of a run: arrival, page, repair write and recovery, from synthetic run directories."""

import json
from pathlib import Path

from benchmarks.sdobench.timing_check import coverage, main, run_timing, summary_table
from tests.unit.benchmarks.sdobench.test_fault_repairs import member, record
from tests.unit.benchmarks.sdobench.test_row_metrics import at, put, transcript


def plain_run(run: Path, *, write_db: bool) -> None:
    record(run, [member("f1", ["deploy/web"]), member("f2", ["deploy/db"], arrived=4)])
    put(run, "operator/done.json", {"started_at": at(5), "ended_at": at(90)})
    calls = [(10, 11, "kubectl rollout restart deploy/web", False, "deployment.apps/web restarted")]
    if write_db:
        calls.append((20, 21, "kubectl rollout restart deploy/db", False, "deployment.apps/db restarted"))
    transcript(run, "operator/transcript.jsonl", calls)


def test_a_complete_run_has_every_time_with_its_source(tmp_path: Path) -> None:
    plain_run(tmp_path, write_db=True)
    timing = run_timing(tmp_path)
    assert timing.complete, timing.gaps
    assert (timing.page_s, timing.page_source) == (5, "harness_page")
    # The record's last bad second is 59: users recovered the second after.
    assert (timing.users_recovered_s, timing.recovery_source) == (60, "grader_user_series")
    assert [(m.member, m.arrived_s, m.repaired_s) for m in timing.members] == [("f1", 0, 10), ("f2", 4, 20)]


def test_a_repaired_member_without_a_write_is_a_named_gap_and_lanes_gets_it_with_the_file(tmp_path: Path, capsys):
    plain_run(tmp_path, write_db=False)
    assert main(["--lanes", str(tmp_path)]) == 0
    captured = capsys.readouterr()
    line = json.loads(captured.out.splitlines()[-1])
    assert line["complete"] is False
    assert line["gaps"] == ["f2: repair_write (no_write_on_member_objects)"]
    assert "1/2 repairs timed" in line["summary"]
    assert "TIMING GAPS" in captured.err
    written = json.loads((tmp_path / "timing-check.json").read_text())
    assert written["complete"] is False
    assert [m["member"] for m in written["members"]] == ["f1", "f2"]


def test_an_unpaged_harmed_run_and_an_unrecovered_one_are_reported_as_such(tmp_path: Path) -> None:
    plain_run(tmp_path, write_db=True)
    (tmp_path / "operator/done.json").unlink()
    doc = json.loads((tmp_path / "record.json").read_text())
    doc["recovered_in_window"] = False
    put(tmp_path, "record.json", doc)
    timing = run_timing(tmp_path)
    # Not recovered is no gap; an arm that was never paged is.
    assert "run: page (no page reached the arm)" in timing.gaps
    assert timing.users_recovered_s is None
    assert not any(gap.startswith("run: recovery") for gap in timing.gaps)


def test_coverage_counts_timed_repairs_pages_and_recoveries_per_arm(tmp_path: Path) -> None:
    complete, gap = tmp_path / "a", tmp_path / "b"
    plain_run(complete, write_db=True)
    plain_run(gap, write_db=False)
    cov = coverage([run_timing(complete), run_timing(gap)])
    cell = cov["vanilla"]
    assert (cell["members"], cell["repaired"], cell["repair_write_timed"]) == (4, 4, 3)
    assert (cell["harmed_runs"], cell["page_timed"], cell["recovered_runs"], cell["recovery_timed"]) == (2, 2, 2, 2)
    assert cell["missing"] == {"repair_write": 1}
    assert "| vanilla | 2 | 4 | 4/4 (100%) | 3/4 (75%) |" in summary_table(cov)
