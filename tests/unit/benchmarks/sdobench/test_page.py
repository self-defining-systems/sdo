"""The harness-paged arm: one external incident at the configured offset, with B1's page content."""

from __future__ import annotations

import json
from typing import TYPE_CHECKING

import pytest
import yaml

from benchmarks.sdobench.page import MAX_MESSAGE, PageConfig, Pager, inbox_manifest, page_message, parse_trace

if TYPE_CHECKING:
    from pathlib import Path

JOURNEYS = {
    "login": {"header": {"PRIVATE-TOKEN": "t0ken"}},
    "journeys": [
        {"name": "api-user", "request": {"method": "GET", "path": "/api/v4/user"}},
        {"name": "issue-create", "request": {"method": "POST", "path": "/api/v4/projects/{{id}}/issues"}},
        {"name": "sign-in-page", "request": {"method": "GET", "path": "/users/sign_in"}},
    ],
}
STDOUT = "traffic: requests=60 errors=7\n"
STDERR = "(failed) issue-create 500 internal server error\n(failed) issue-create 500 internal server error\n"


class Clock:
    def __init__(self) -> None:
        self.now = 1000.0
        self.events: list[tuple[str, float]] = []

    def time(self) -> float:
        return self.now

    def sleep(self, seconds: float) -> None:
        self.now += seconds


def _pager(tmp_path: Path, clock: Clock, config: PageConfig, submitted: list[dict]) -> Pager:
    pack = tmp_path / "pack"
    pack.mkdir()
    (pack / "journeys.yaml").write_text(yaml.safe_dump(JOURNEYS))
    out = tmp_path / "out"
    out.mkdir()

    def live_check() -> tuple[str, str]:
        clock.events.append(("check", clock.now))
        return STDOUT, STDERR

    def submit(manifest: dict) -> None:
        clock.events.append(("page", clock.now))
        submitted.append(manifest)

    return Pager(config, "app", "app-sdo", pack, "page-1", out, live_check, submit, clock=clock.time, sleep=clock.sleep)


def test_the_arm_submits_one_external_incident_at_the_configured_offset_with_the_live_check(tmp_path: Path) -> None:
    clock, submitted = Clock(), []
    pager = _pager(tmp_path, clock, PageConfig(after=30, check_after=20), submitted)
    message = pager.run(1000.0)
    assert clock.events == [("check", 1020.0), ("page", 1030.0)]
    assert len(submitted) == 1
    manifest = submitted[0]
    assert manifest["metadata"] == {"name": "sdo-external-incident", "namespace": "app-sdo"}
    alert = json.loads(manifest["data"]["incident.json"])
    assert alert == {"id": "page-1", "namespace": "app", "message": message}
    # B1's page content: the failing operation with its sample and counts, and what still works.
    assert "issue-create: 500 internal server error (2 failed of 60 requests in the last 10 s)" in message
    assert "These still work: api-user, sign-in-page." in message
    assert "curl -s -w ' [%{http_code}]' -X POST -H 'PRIVATE-TOKEN: t0ken'" in message
    record = json.loads((tmp_path / "out" / "page.json").read_text())
    assert record["offset_s"] == 30.0
    assert record["message"] == message


def test_a_clean_check_still_pages_with_the_users_report(tmp_path: Path) -> None:
    assert parse_trace("traffic: requests=5\n", "", ["a"]) == {}
    clock, submitted = Clock(), []
    pager = _pager(tmp_path, clock, PageConfig(), submitted)
    checks = []

    def clean_check() -> tuple[str, str]:
        checks.append(clock.now)
        clock.now += 10
        return "traffic: requests=5\n", ""

    pager.live_check = clean_check
    message = pager.run(1000.0)
    # A clean check is repeated before paging. The page still states that users have been failing since onset,
    # reports each clean check as a timed extra fact, and never says nothing is failing or that everything works.
    assert len(checks) == 1 + PageConfig().rechecks
    assert "Since 1970-01-01T00:16:40Z, users are seeing failures:" in message
    assert "users have been failing since 1970-01-01T00:16:40Z" in message
    assert "live checks at 1970-01-01T00:17:00Z, 1970-01-01T00:17:10Z, 1970-01-01T00:17:20Z saw no error status" in (
        message
    )
    for claim in ("These still work", "no failing operation", "nothing is failing", "not failing"):
        assert claim not in message


def test_a_recheck_that_reproduces_the_failure_names_it_and_the_clean_check(tmp_path: Path) -> None:
    clock, submitted = Clock(), []
    pager = _pager(tmp_path, clock, PageConfig(), submitted)
    results = iter([("traffic: requests=5\n", ""), (STDOUT, STDERR)])
    pager.live_check = lambda: next(results)
    message = pager.run(1000.0)
    assert "issue-create: 500 internal server error" in message
    assert "an earlier live check at 1970-01-01T00:17:00Z saw no error status" in message
    # The reproducing check is what the remaining operations are judged on, as in B1's page.
    assert "These still work: api-user, sign-in-page." in message


def test_page_config_defaults_to_b1_schedule_and_validates() -> None:
    assert PageConfig.from_settings(None) is None
    assert PageConfig.from_settings(False) is None
    assert PageConfig.from_settings(True) == PageConfig(after=30, check_after=20, check_duration=10)
    config = PageConfig.from_settings({"after": 45})
    assert config is not None
    assert config.after == 45
    with pytest.raises(ValueError, match="unknown"):
        PageConfig.from_settings({"when": 1})
    with pytest.raises(ValueError, match="negative"):
        PageConfig(after=-1)


def test_inbox_manifest_is_the_external_incident_inbox() -> None:
    manifest = inbox_manifest("c", "i", "n", "m")
    assert manifest["kind"] == "ConfigMap"
    assert manifest["metadata"]["name"] == "sdo-external-incident"


def test_a_page_with_many_failing_operations_stays_within_the_external_incident_contract() -> None:
    """The controller's inbox refuses an alert over 4096 characters, so the page fits: every failing operation
    keeps its bullet and the passing list stays; only how-to-check lines past the bound are counted."""
    names = [f"operation-{i:02d}-with-a-long-name" for i in range(30)]
    journeys = {
        "login": {"header": {"PRIVATE-TOKEN": "t0ken"}},
        "journeys": [
            {"name": n, "request": {"method": "POST", "path": f"/api/v4/projects/{{{{id}}}}/{n}/long/path"}}
            for n in names
        ],
    }
    failing = {n: {"failed": 3, "total": 47, "sample": '403 {"message":"403 Forbidden"}'} for n in names[:24]}
    message = page_message("app", "2026-01-01T00:00:00Z", failing, names, journeys)
    assert len(message) <= MAX_MESSAGE == 4096
    assert all(f"  - {n}: 403" in message for n in failing)
    assert "These still work: " + ", ".join(names[24:]) + "." in message
    assert "more operations: the same form" in message
    assert message.endswith("(run from a pod in the namespace, e.g. kubectl exec deploy/gitlab-toolbox -- ...)")


PACKAGE_JOURNEYS = {
    "login": {"header": {"PRIVATE-TOKEN": "t0ken"}},
    "journeys": [
        {"name": "list-projects", "request": {"method": "GET", "path": "/api/v4/projects"}},
        {
            "name": "package-upload",
            "request": {
                "method": "PUT",
                "path": "/api/v4/projects/root%2Ffuzz-{{p}}/packages/generic/sdobench/1.0.0/{{marker}}.txt",
                "body": "package {{marker}}",
            },
            "readback": {
                "request": {
                    "method": "GET",
                    "path": "/api/v4/projects/root%2Ffuzz-{{p}}/packages/generic/sdobench/1.0.0/{{marker}}.txt",
                }
            },
        },
    ],
}
PACKAGE_STDOUT = """traffic: requests=58 ok=56 failed=0 wrong=0 lost=2
verify: checked=14 missing=2 wrong=0 unreachable=0
  missing: package-upload /api/v4/projects/root%2Ffuzz-3/packages/generic/sdobench/1.0.0/fz-aaa.txt: 404
  missing: package-upload /api/v4/projects/root%2Ffuzz-3/packages/generic/sdobench/1.0.0/fz-bbb.txt: 404
"""
PACKAGE_STDERR = '08:05:55.358 readback of package-upload: 404 (missing) {"message":"404 Not found"}\n'
PACKAGE_PATH = "/api/v4/projects/root%2Ffuzz-3/packages/generic/sdobench/1.0.0"


def test_the_page_reproduces_the_failing_sample_not_a_template_request() -> None:
    """A read-back failure is replayed as the users' own requests: the write to the failing record, then the
    read-back of it with the response users got; never a fixed file in the one healthy project."""
    names = [j["name"] for j in PACKAGE_JOURNEYS["journeys"]]
    failing = parse_trace(PACKAGE_STDOUT, PACKAGE_STDERR, names)
    assert [r["path"][-11:] for r in failing["package-upload"]["records"]] == ["/fz-aaa.txt", "/fz-bbb.txt"]
    message = page_message("app", "2026-01-01T00:00:00Z", failing, names, PACKAGE_JOURNEYS)
    assert "1. curl -s -w ' [%{http_code}]' -X PUT -H 'PRIVATE-TOKEN: t0ken' --data 'package fz-aaa'" in message
    assert f"{PACKAGE_PATH}/fz-aaa.txt'" in message
    assert "2. curl -s -w ' [%{http_code}]' -X GET" in message
    assert f"{PACKAGE_PATH}/fz-aaa.txt' -> user got 404" in message
    assert "(all with p=3)" in message
    assert f"also failed: {PACKAGE_PATH}/fz-bbb.txt -> 404" in message
    assert "fuzz-1" not in message
    assert len(message) <= MAX_MESSAGE


def test_a_failure_without_captured_records_is_labelled_as_a_generic_request() -> None:
    names = [j["name"] for j in PACKAGE_JOURNEYS["journeys"]]
    failing = {"package-upload": {"failed": 1, "total": 5, "sample": "404"}}
    message = page_message("app", "2026-01-01T00:00:00Z", failing, names, PACKAGE_JOURNEYS)
    assert "a generic request, record 1 is a placeholder" in message
