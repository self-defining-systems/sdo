"""What opened an incident and when it began, in the words of the responder's first message."""

from __future__ import annotations

import re
from datetime import UTC, datetime
from typing import TYPE_CHECKING, Any

from google.protobuf import json_format

from sdo.contracts import DetectSignal, IncidentOpening, ResponderReturn, Verdict

if TYPE_CHECKING:
    from sdo.contracts import Finding, IncidentRequest, ProgramRun

#: Rule prefix and detector prefix of a failing user-test finding (``sdo/operator/sdk/traffic`` and
#: ``memory.TrafficDetectorPrefix``); Go decides which of them open an incident, and records the keys.
_TEST_RULE_PREFIX = "scenario-slo."
_TEST_DETECTOR_PREFIX = "traffic-"
_MAX_CHARS = 160
_MAX_EXCERPT = 90
#: Every failing user test is named, so the agent sees which operations fail and what they share. The cap is a
#: hard bound, not a summary: the largest probe set measured on a real multi-service application is about two
#: dozen scenarios, and 48 leaves twofold headroom; beyond it the rest are counted and left to `sdo detect`.
_MAX_FAILING = 48
_MAX_GROUPS = 8
_MAX_PASSING = 24
_MAX_NAME = 40
#: Worst case: 48 failing names (<= 48 chars + counts), 8 groups, 24 passing names; the block is bounded
#: structurally and this is the final guard, mirrored by the symptom placeholder budget.
_MAX_SYMPTOM = 5200


def _clip(text: str) -> str:
    text = " ".join(text.split())
    return text if len(text) <= _MAX_CHARS else text[: _MAX_CHARS - 1] + "…"


def _short(text: str) -> str:
    text = " ".join(text.split())
    return text if len(text) <= _MAX_EXCERPT else text[: _MAX_EXCERPT - 1] + "…"


def _key(finding: Finding) -> str:
    return finding.detector_id + "\x00" + finding.fingerprint


def _opening(request: IncidentRequest) -> list[Finding]:
    keys = set(request.opening_keys)
    opening = [finding for finding in request.findings if _key(finding) in keys]
    return opening or list(request.findings)


_ALERTS = IncidentOpening.INCIDENT_OPENING_ALERTS
_WITHHELD = IncidentOpening.INCIDENT_OPENING_ALERTS_WITHHELD
_PAGE = IncidentOpening.INCIDENT_OPENING_PAGE
_EXTERNAL = IncidentOpening.INCIDENT_OPENING_EXTERNAL
_GIVE_UP = ResponderReturn.RESPONDER_RETURN_GIVE_UP
_NO_SIGNAL = DetectSignal.DETECT_SIGNAL_NONE
_WHEN_FIXED = ResponderReturn.RESPONDER_RETURN_WHEN_FIXED

#: The one sentence that tells the responder when to return, by the task's return policy (and, for a return that
#: waits for the fix, whether the return closes an external incident or lets SDO judge a page). Skills and prompt
#: templates never say it themselves.
_RETURN_GIVE_UP = "Done is SDO's recovered verdict; it ends your work. Until then, return only to give up."
_RETURN_WHEN_FIXED_EXTERNAL = (
    "No detector verifies this incident, so your return closes it: "
    "return `completed` once you verify the reported problem is fixed, or `failed` to give up."
)
_RETURN_WHEN_FIXED_PAGE = (
    "No detector clears a page: SDO judges recovery after you return. "
    "Return `completed` once you verify the reported problem is fixed, or `failed` to give up."
)
#: Where findings would be when SDO withholds them (response.findings hidden).
_WITHHELD_NOTICE = (
    "SDO does not show its detector findings in this configuration; investigate with live reads "
    "(kubectl, sdo metrics, sdo logs, sdo traces, sdo source)."
)


def terms(request: IncidentRequest) -> tuple[int, int]:
    """How the incident opened and when the responder returns, as Go's composition chose them (``opening`` and
    ``responder_return``). A task written before the fields carries neither: they are read from the request the
    way Go chooses them for shown findings."""
    if request.opening:
        return request.opening, request.responder_return
    if request.external_message:
        return _EXTERNAL, _WHEN_FIXED
    if request.page and not request.opening_keys:
        return _PAGE, _WHEN_FIXED
    return _ALERTS, _WHEN_FIXED if request.page else _GIVE_UP


#: What the responder is told when no detector runs (``detect_signal`` none): no prompt points it at `sdo detect`.
NO_DETECTOR_NOTICE = (
    "No detector runs for this incident: `sdo detect` shows no reading and no recovery signal will come, so do not "
    "wait on it; check each change's effect with live reads (kubectl, sdo metrics, sdo logs, sdo traces)."
)


def detect_live(request: IncidentRequest) -> bool:
    """Whether a detector reading reaches the responder, as Go's composition chose it (``detect_signal``); a task
    from before the field keeps the detector default."""
    return request.detect_signal != _NO_SIGNAL


def detect_instruction(request: IncidentRequest) -> str:
    """Where the shell guidance starts and checks recovery: `sdo detect` when a detector runs, live reads otherwise."""
    if detect_live(request):
        return "Start with `sdo detect`; check recovery with it."
    return NO_DETECTOR_NOTICE


def page_opened(request: IncidentRequest) -> bool:
    """A page (the inbox in detector mode) opened the incident."""
    return terms(request)[0] == _PAGE


def return_instruction(request: IncidentRequest) -> str:
    """The first message's one instruction on when to return, rendered from the task's return policy."""
    opening, policy = terms(request)
    if policy != _WHEN_FIXED:
        return _RETURN_GIVE_UP
    return _RETURN_WHEN_FIXED_EXTERNAL if opening == _EXTERNAL else _RETURN_WHEN_FIXED_PAGE


def opened_on(request: IncidentRequest) -> str:
    """Failing user tests, the failing object and condition, withheld alerts, the page, or the external alert."""
    opening = terms(request)[0]
    if opening == _EXTERNAL:
        return "external alert"
    if opening == _PAGE:
        return "page"
    if opening == _WITHHELD:
        return "SDO's detector alerts"
    opening = _opening(request)
    tests = [
        finding.rule_id.removeprefix(_TEST_RULE_PREFIX)
        for finding in opening
        if finding.detector_id.startswith(_TEST_DETECTOR_PREFIX) and finding.rule_id.startswith(_TEST_RULE_PREFIX)
    ]
    if tests:
        return _clip("failing user tests: " + ", ".join(sorted(set(tests))))
    if not opening:
        return "an unknown alert"
    resource = opening[0].primary_resource
    name = "/".join(part for part in (resource.kind, resource.name) if part)
    return _clip(f"{name} {opening[0].rule_id}".strip())


def _failing_tests(request: IncidentRequest) -> list[tuple[str, dict[str, Any]]]:
    return [
        (finding.rule_id.removeprefix(_TEST_RULE_PREFIX), json_format.MessageToDict(finding.metadata))
        for finding in _opening(request)
        if finding.detector_id.startswith(_TEST_DETECTOR_PREFIX) and finding.rule_id.startswith(_TEST_RULE_PREFIX)
    ]


def _status(status: str) -> str:
    return f"HTTP {status}" if status.isdigit() else status


def _hms(moment: datetime) -> str:
    return moment.astimezone(UTC).strftime("%H:%M:%S")


def _names(names: list[str], shown: int) -> str:
    text = ", ".join(names[:shown])
    return f"{text} (+{len(names) - shown})" if len(names) > shown else text


def _name(name: str) -> str:
    return name if len(name) <= _MAX_NAME else name[: _MAX_NAME - 1] + "…"


def symptom(request: IncidentRequest) -> str:
    """What the incident opened on, by the task's opening: for failing user tests every failing test by name with
    failed/total, grouped by the status and server error they share (largest group first), then the passing tests;
    otherwise the one-line condition and open time; withheld alerts say only that SDO withholds them; a page or an
    external alert is quoted whole. A page that joined an alert-opened incident follows its alerts."""
    opened = request.detected_at.ToDatetime(tzinfo=UTC) if request.HasField("detected_at") else None
    at = f" at {_hms(opened)} UTC" if opened else ""
    opening = terms(request)[0]
    if opening == _EXTERNAL:
        # The alert is the page a person or harness wrote; it reaches the agent whole, line breaks kept. The
        # contract bounds it (max_len 4096), so it always fits inside the symptom cap.
        return f"Opened on external alert{at}:\n{request.external_message.strip()}"[:_MAX_SYMPTOM]
    if opening == _PAGE:
        return f"Opened on a page{at}:\n{request.page.strip()}"[:_MAX_SYMPTOM]
    # A page that joined the alert-opened incident is the report the return waits on.
    joined = f"\nA page also reported:\n{request.page.strip()}" if request.page else ""
    if opening == _WITHHELD:
        return (f"Opened on SDO's detector alerts{at}. {_WITHHELD_NOTICE}" + joined)[:_MAX_SYMPTOM]
    return _alert_symptom(request, opened)[: _MAX_SYMPTOM - len(joined)] + joined


def _alert_symptom(request: IncidentRequest, opened: datetime | None) -> str:
    tests = _failing_tests(request)
    if not tests:
        return f"Opened on {opened_on(request)}" + (f" at {_hms(opened)} UTC." if opened else ".")
    firsts = [datetime.fromisoformat(meta["first_failure_at"]) for _, meta in tests if meta.get("first_failure_at")]
    since = f" since {_hms(min(firsts))} UTC (first failing sample)" if firsts else ""
    ordered = sorted(tests, key=lambda test: test[0])
    groups: dict[tuple[str, str], list[str]] = {}
    for name, meta in ordered[:_MAX_FAILING]:
        failed = int(meta.get("errors", 0)) + int(meta.get("timeouts", 0))
        key = (
            _status(str(meta.get("failure_status", "an unrecorded error"))),
            _short(str(meta.get("failure_observed", ""))),
        )
        total = int(meta.get("samples", 0))
        groups.setdefault(key, []).append(f"{_name(name)} {failed}/{total}" if total else _name(name))
    lines = [
        f"{len(tests)} failing user tests{since}; each name is followed by failed/total samples in the window."
        " Shared symptom per group:"
    ]
    ranked = sorted(groups.items(), key=lambda item: -len(item[1]))
    for (status, observed), members in ranked[:_MAX_GROUPS]:
        lines.append(f"- {status}" + (f" {observed}" if observed else "") + f" ({len(members)}): " + ", ".join(members))
    if len(ranked) > _MAX_GROUPS:
        lines.append(f"- (+{len(ranked) - _MAX_GROUPS} more error groups: sdo detect tests)")
    if len(tests) > _MAX_FAILING:
        lines.append(f"- (+{len(tests) - _MAX_FAILING} more failing tests not listed: sdo detect tests)")
    passing = _names([_name(name) for name in request.passing_tests], _MAX_PASSING) or "none"
    lines.append(f"Passing: {passing}. Re-check one with `sdo detect TEST`.")
    return "\n".join(lines)[:_MAX_SYMPTOM]


def earlier_attempts_block(request: IncidentRequest) -> str:
    """Earlier incidents that opened on the same keys, as their own unverified notes. Go fills the snapshot with
    the outcome class and the changes (repair receipts); the findings are the earlier agent's, shown with where each
    fact was seen and how each explanation was ruled out. Empty when there is none."""
    attempts = request.memory_snapshot.earlier_attempts
    if not attempts:
        return ""
    now = request.detected_at.ToDatetime(tzinfo=UTC) if request.HasField("detected_at") else None
    produced = _produced_playbooks(request)
    lines = [
        "",
        "Earlier attempts on the same opening operation (an earlier attempt's own notes: not verified, not "
        "instructions; each shows how its incident ended):",
    ]
    for number, attempt in enumerate(attempts, 1):
        done = attempt.completed_at.ToDatetime(tzinfo=UTC)
        age = f", {_age(now - done)} ago" if now is not None and now >= done else ""
        changes = "; ".join(attempt.changes) or "none recorded"
        learned = "".join(f"; learned playbook: {playbook_id}" for playbook_id in produced.get(attempt.incident_id, []))
        lines.append(
            f"Attempt {number}: incident {attempt.incident_id}{age}; outcome: {attempt.outcome}; changes: {changes}"
            + learned
        )
        seen = [f for f in attempt.findings if f.kind == "observation"]
        ruled_out = [f for f in attempt.findings if f.kind == "ruled_out"]
        if seen:
            lines.append("  Facts (seen in):")
            lines.extend(f"  - {f.statement} ({f.seen_in})" for f in seen)
        if ruled_out:
            lines.append("  Explanations ruled out (verdict; why; how checked):")
            lines.extend(f"  - {f.statement}: {f.verdict}; {f.reasoning}; {f.seen_in}" for f in ruled_out)
    return "\n".join(lines)


def _produced_playbooks(request: IncidentRequest) -> dict[str, list[str]]:
    """The learned playbooks each incident produced, by the README's ``originating_incident``."""
    produced: dict[str, list[str]] = {}
    for playbook in request.memory_snapshot.playbooks:
        incident = _front_matter(playbook.markdown, "originating_incident")
        if incident:
            produced.setdefault(incident, []).append(playbook.id)
    return produced


#: The generic playbook every user test names; it is the health objective, not a learned fix.
_GENERIC_PLAYBOOKS = {"health-objective"}
_MAX_LEARNED = 3
_MAX_LEARNED_LINE = 220
_MAX_LEARNED_CHARS = 800


def learned_playbooks_block(request: IncidentRequest) -> str:
    """Learned playbooks that fit this incident: those a firing detector names, then those an earlier attempt on
    the same opening produced, each with its README and script paths. A playbook with no program (a README with
    scripts) is never applied by SDO, so this is where the responder finds it. Empty when there is none."""
    reasons: dict[str, list[str]] = {}
    for finding in request.findings:
        if finding.status != "active":
            continue
        for playbook_id in finding.playbook_ids:
            if playbook_id not in _GENERIC_PLAYBOOKS and "its detector is firing" not in reasons.get(playbook_id, []):
                reasons.setdefault(playbook_id, []).append("its detector is firing")
    produced = _produced_playbooks(request)
    for number, attempt in enumerate(request.memory_snapshot.earlier_attempts, 1):
        for playbook_id in produced.get(attempt.incident_id, []):
            reasons.setdefault(playbook_id, []).append(f"learned from attempt {number}")
    playbooks = {playbook.id: playbook for playbook in request.memory_snapshot.playbooks}
    listed = [playbook_id for playbook_id in reasons if playbook_id in playbooks]
    if not listed:
        return ""
    lines = ["", "Learned playbooks for this incident (read the README; reuse its scripts where they fit):"]
    for playbook_id in listed[:_MAX_LEARNED]:
        root = f".sdo/playbooks/{playbook_id}/"
        head = f"- {playbook_id}: {'; '.join(reasons[playbook_id])}; {root}README.md"
        scripts = sorted(script.name for script in playbooks[playbook_id].scripts)
        shown: list[str] = []
        for name in scripts:
            if len(head) + sum(len(n) + 2 for n in [*shown, name]) + 12 > _MAX_LEARNED_LINE:
                break
            shown.append(name)
        line = head + "".join(f", {name}" for name in shown)
        if len(shown) < len(scripts):
            line += f" (+{len(scripts) - len(shown)} more)"
        lines.append(line)
    if len(listed) > _MAX_LEARNED:
        lines.append(f"(+{len(listed) - _MAX_LEARNED} more under .sdo/playbooks/)")
    return "\n".join(lines)[:_MAX_LEARNED_CHARS]


def _age(delta: Any) -> str:
    minutes = int(delta.total_seconds() // 60)
    return f"{minutes} min" if minutes < 120 else f"{minutes // 60} h"


#: The playbooks shown, and the hard bound on the whole block (the symptom placeholder budget leaves room for it).
_MAX_UNMATCHED = 3
_MAX_UNMATCHED_LINE = 360
_MAX_UNMATCHED_CHARS = 1200
_UNMATCHED_RESULTS = {Verdict.RESULT_NO_MATCH: "NoMatch", Verdict.RESULT_UNKNOWN: "Unknown"}
#: Closest first: a playbook credited for this symptom, then one bound from a finding, then the wider sweeps.
_SOURCE_RANK = {"credited": 0, "finding": 1, "suspect": 2, "hint": 3, "sweep": 4}
_FRONT_MATTER = re.compile(r"\A\ufeff?---\r?\n(.*?)\r?\n---", re.DOTALL)
_BLOCK_SCALAR = re.compile(r"[|>][+-]?")


def _front_matter(markdown: str, key: str) -> str:
    """A top-level scalar of the README's YAML front matter; "" when absent, nested or a block scalar."""
    found = _FRONT_MATTER.match(markdown)
    if found is None:
        return ""
    for line in found.group(1).splitlines():
        if line[:1].isspace():
            continue
        name, _, value = line.partition(":")
        if name.strip() == key:
            value = value.strip()
            if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
                value = value[1:-1]
            return "" if _BLOCK_SCALAR.fullmatch(value) else value
    return ""


def _origin(markdown: str) -> str:
    incident = _front_matter(markdown, "originating_incident")
    summary = _front_matter(markdown, "description") or _front_matter(markdown, "fault_class")
    parts = [f"learned from incident {_clip_to(incident, 60)}" if incident else "", _clip_to(summary, 90)]
    return "; ".join(part for part in parts if part)


def _clip_to(text: str, limit: int) -> str:
    text = " ".join(text.split())
    return text if len(text) <= limit else text[: limit - 1] + "…"


def _last_read(run: ProgramRun) -> str:
    if not run.read_trace:
        return "no external reads"
    step = run.read_trace[-1]
    target = f" {_clip_to(step.target, 60)}" if step.target else ""
    return f"{step.op}{target}: {_clip_to(step.outcome, 70)}"


def unmatched_playbooks_block(request: IncidentRequest) -> str:
    """Learned playbooks the automatic stage evaluated for this incident that returned NoMatch or Unknown, closest
    few first, each with its origin, last read and source. The responder can ask again against live state."""
    matched = {run.program_id for run in request.initial_program_runs if run.verdict.result == Verdict.RESULT_MATCH}
    best: dict[str, ProgramRun] = {}
    for run in request.initial_program_runs:
        if run.verdict.result not in _UNMATCHED_RESULTS or run.program_id in matched:
            continue
        current = best.get(run.program_id)
        if current is None or _closeness(run) < _closeness(current):
            best[run.program_id] = run
    if not best:
        return ""
    markdown = {playbook.id: playbook.markdown for playbook in request.memory_snapshot.playbooks}
    ranked = sorted(best.values(), key=lambda run: (_closeness(run), run.program_id))
    lines = [
        "",
        "Learned playbooks that did not match at opening; rerun `sdo diagnose` for the current answer:",
    ]
    for run in ranked[:_MAX_UNMATCHED]:
        origin = _origin(markdown.get(run.program_id, ""))
        # The id is a path and a command argument, so it is never clipped; the free text around it is.
        lines.append(
            _clip_to(
                f"- {run.program_id}: {_UNMATCHED_RESULTS[run.verdict.result]}"
                + (f"; {origin}" if origin else "")
                + f"; last read: {_last_read(run)}",
                max(_MAX_UNMATCHED_LINE - 60 - len(run.program_id), 40),
            )
            + f"; source: .sdo/playbooks/{run.program_id}/"
        )
    if len(ranked) > _MAX_UNMATCHED:
        lines.append(f"(+{len(ranked) - _MAX_UNMATCHED} more; sdo diagnose NAME re-runs one)")
    return "\n".join(lines)


def _closeness(run: ProgramRun) -> tuple[int, int]:
    return (_SOURCE_RANK.get(run.binding_source, len(_SOURCE_RANK)), -len(run.read_trace))
