"""The responder is told how its incident opened and when to return from the task's typed terms, never a guess.

Go's composition chooses ``opening`` and ``responder_return``; the worker renders exactly one return instruction
from them, and no skill or prompt file says one of its own.
"""

from __future__ import annotations

import ast
import re
from pathlib import Path

import pytest

from sdo.agents.responder import page_only
from sdo.agents.responder.codex import _responder_prompt
from sdo.agents.responder.incident_opening import NO_DETECTOR_NOTICE, page_opened, return_instruction, terms
from sdo.agents.responder.tool_output import render_summary, summarize_response
from sdo.contracts import DetectSignal, IncidentOpening, IncidentRequest, ResponderReturn
from tests.unit.sdo.agents.prompts.cases import incident

# Scans every skill and prompt file for a hard-coded return instruction.
CI_WHOLE_TREE = True

ROOT = Path(__file__).resolve().parents[5]
ALERTS = IncidentOpening.INCIDENT_OPENING_ALERTS
WITHHELD = IncidentOpening.INCIDENT_OPENING_ALERTS_WITHHELD
PAGE = IncidentOpening.INCIDENT_OPENING_PAGE
EXTERNAL = IncidentOpening.INCIDENT_OPENING_EXTERNAL
GIVE_UP = ResponderReturn.RESPONDER_RETURN_GIVE_UP
WHEN_FIXED = ResponderReturn.RESPONDER_RETURN_WHEN_FIXED
NO_SIGNAL = DetectSignal.DETECT_SIGNAL_NONE

#: What a detected incident's responder must never be told: that a page opened it, or to return on a fix.
WHEN_FIXED_WORDS = ("once you verify the reported problem is fixed", "your return closes it", "return when it is fixed")
GIVE_UP_WORDS = ("return only to give up",)


def _shaped(shape: str, *, legacy: bool = False) -> IncidentRequest:
    """A task of the shape as Go's responder view encodes it; ``legacy`` drops the terms (a task from before them)."""
    request = incident(1)
    if shape in ("external", "external with clues"):
        del request.findings[:]
        del request.detector_history[:]
        del request.opening_keys[:]
        request.external_message = "synthetic external alert: checkout fails"
        request.opening, request.responder_return = EXTERNAL, WHEN_FIXED
        request.detect_signal = DetectSignal.DETECT_SIGNAL_LIVE if shape == "external with clues" else NO_SIGNAL
    elif shape == "page opened":
        del request.opening_keys[:]
        request.page = "synthetic report: checkout fails"
        request.opening, request.responder_return = PAGE, WHEN_FIXED
    elif shape == "page joined":
        request.page = "synthetic report: checkout fails"
        request.opening_keys[:] = [f"{f.detector_id}\x00{f.fingerprint}" for f in request.findings]
        request.opening, request.responder_return = ALERTS, WHEN_FIXED
    elif shape == "withheld":
        # Hidden findings: no finding, history or key, and no stand-in page.
        del request.findings[:]
        del request.detector_history[:]
        del request.opening_keys[:]
        request.opening, request.responder_return = WITHHELD, GIVE_UP
    else:
        request.opening, request.responder_return = ALERTS, GIVE_UP
    if not request.detect_signal:
        request.detect_signal = DetectSignal.DETECT_SIGNAL_LIVE
    if legacy:
        request.ClearField("detect_signal")
        request.ClearField("opening")
        request.ClearField("responder_return")
    return request


SHAPES = ("alerts", "withheld", "page opened", "page joined", "external")


def _first_messages(request: IncidentRequest, monkeypatch: pytest.MonkeyPatch) -> dict[str, str]:
    messages = {"go": str(_responder_prompt(request)), "page only": str(page_only.prompt(request, ""))}
    monkeypatch.setenv("SDO_AGENT_GUIDANCE", "shell")
    messages["shell"] = str(_responder_prompt(request))
    return messages


@pytest.mark.parametrize("shape", SHAPES)
def test_every_first_message_carries_the_one_return_of_its_terms(shape: str, monkeypatch: pytest.MonkeyPatch) -> None:
    request = _shaped(shape)
    detected = request.responder_return == GIVE_UP
    for guidance, message in _first_messages(request, monkeypatch).items():
        lowered = message.lower()
        assert return_instruction(request) in message, guidance
        assert message.count(return_instruction(request)) == 1, guidance
        if detected:
            assert not any(words in lowered for words in WHEN_FIXED_WORDS), (guidance, message)
            assert "opened on a page" not in lowered, (guidance, message)
            assert "return only to give up" in lowered, guidance
        else:
            assert not any(words in lowered for words in GIVE_UP_WORDS), (guidance, message)
            assert "once you verify the reported problem is fixed" in lowered, guidance


def test_withheld_findings_say_so_not_that_a_page_opened_the_incident(monkeypatch: pytest.MonkeyPatch) -> None:
    request = _shaped("withheld")
    assert not page_opened(request)
    for guidance, message in _first_messages(request, monkeypatch).items():
        assert "Opened on SDO's detector alerts" in message, guidance
        assert "SDO does not show its detector findings" in message, guidance
        assert "Opened on a page" not in message, guidance


def test_each_opening_names_its_source() -> None:
    assert "Opened on external alert" in str(_responder_prompt(_shaped("external")))
    assert "Opened on a page" in str(_responder_prompt(_shaped("page opened")))
    joined = str(_responder_prompt(_shaped("page joined")))
    assert "Opened on a page" not in joined
    assert "A page also reported:\nsynthetic report: checkout fails" in joined
    assert "Opened on a page" not in str(_responder_prompt(_shaped("alerts")))


def test_the_external_return_closes_the_incident_and_a_page_lets_sdo_judge() -> None:
    assert "your return closes it" in return_instruction(_shaped("external"))
    for shape in ("page opened", "page joined"):
        assert "SDO judges recovery after you return" in return_instruction(_shaped(shape))


@pytest.mark.parametrize("shape", SHAPES)
def test_a_task_from_before_the_terms_reads_them_as_go_chose_them(shape: str) -> None:
    if shape == "withheld":
        pytest.skip("hidden findings did not exist before the terms")
    assert terms(_shaped(shape, legacy=True)) == terms(_shaped(shape))


def test_a_page_opened_result_defaults_to_failed_only_for_a_page() -> None:
    assert page_opened(_shaped("page opened"))
    for shape in ("alerts", "withheld", "page joined", "external"):
        assert not page_opened(_shaped(shape)), shape


#: A sentence telling the responder when to return. Only ``incident_opening.py`` renders one, from the task.
HARD_CODED_RETURN = re.compile(
    r"return when (it is|it's|the reported problem is) fixed|return only to give up|ends your work"
    r"|ends? (detector-opened|the incident) (incident )?work|declare completion"
    r"|return (your|the) (completed |structured )?(incident )?result (when done|immediately)"
    r"|verify the reported (operation|problem)( is fixed)? and return|return `?completed`? once you verify"
    r"|your return closes it|return unless",
    re.IGNORECASE,
)


def _responder_facing_texts() -> list[tuple[str, str]]:
    documents = sorted((ROOT / "sdo/skills").rglob("*.md")) + sorted((ROOT / "sdo/agents").rglob("prompts/*.md"))
    texts = [(str(path.relative_to(ROOT)), path.read_text(encoding="utf-8")) for path in documents]
    for path in sorted((ROOT / "sdo/agents/responder").glob("*.py")):
        if path.name == "incident_opening.py":
            continue
        texts.extend(
            (f"{path.relative_to(ROOT)}:{node.lineno}", node.value)
            for node in ast.walk(ast.parse(path.read_text(encoding="utf-8")))
            if isinstance(node, ast.Constant) and isinstance(node.value, str)
        )
    return texts


def test_no_skill_prompt_or_tool_text_hard_codes_when_to_return() -> None:
    offenders = [
        f"{where}: {match.group(0)!r}"
        for where, text in _responder_facing_texts()
        for match in [HARD_CODED_RETURN.search(" ".join(text.split()))]
        if match
    ]
    assert not offenders, (
        "render the return from the task's terms (incident_opening.return_instruction):\n" + "\n".join(offenders)
    )


#: What sends the responder to wait on a detector reading.
DETECT_PROMISES = ("Start with `sdo detect`", "Candidates: `sdo detect`", "check recovery with")


@pytest.mark.parametrize("shape", [*SHAPES, "external with clues"])
def test_no_first_message_promises_a_detector_signal_the_task_lacks(
    shape: str, monkeypatch: pytest.MonkeyPatch
) -> None:
    """With no detector running (detect_signal none) the first message says so and never points at `sdo detect`."""
    request = _shaped(shape)
    live = request.detect_signal != NO_SIGNAL
    messages = _first_messages(request, monkeypatch)
    messages.pop("page only")  # the plain responder has no sdo command
    for guidance, message in messages.items():
        assert (NO_DETECTOR_NOTICE in message) is not live, (guidance, message)
        if not live:
            assert not any(promise in message for promise in DETECT_PROMISES), (guidance, message)


def test_tool_output_prints_only_the_next_commands_go_chose() -> None:
    """The worker invents no next command: a composition without detectors gets none from Go and prints none."""
    for response in ({"command": "mitigate"}, {"command": "detect"}, {"command": "apply", "error": "refused"}):
        assert "Next:" not in render_summary(summarize_response(response, "/tmp/details.json"))
    chosen = {"command": "mitigate", "next_commands": ["sdo detect --wait 60"]}
    assert "Next: sdo detect --wait 60" in render_summary(summarize_response(chosen, "/tmp/details.json"))
