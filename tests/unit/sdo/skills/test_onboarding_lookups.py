"""Onboarding agents answer SDK and workload questions from the skill, not from SDO's source."""

from __future__ import annotations

from pathlib import Path

ROOT = Path(__file__).resolve().parents[4]
SKILL = ROOT / "sdo/skills/sdo-onboarding"


def test_card_points_each_name_to_its_full_doc() -> None:
    text = (SKILL / "SKILL.md").read_text(encoding="utf-8")
    assert "func Eventually(" in text
    assert "(../sdo-detectors/references/traffic.md), not SDO's source" in text
    assert (SKILL / "../sdo-detectors/references/traffic.md").is_file()


def test_probe_design_says_which_side_effects_to_declare() -> None:
    text = (SKILL / "references/probe-design.md").read_text(encoding="utf-8")
    assert "Go infers `read`" in text
    assert "custom Endpoint only through the request its Build returns" in text


def test_example_names_per_scenario_workload_keys() -> None:
    text = (SKILL / "references/example.md").read_text(encoding="utf-8")
    assert "`scenarios: [{id, weight, slo,\nknownBroken}]`" in text
    assert "`sampleInterval` is per file" in text
