---
name: fault-pipeline
description: Orchestrate LLM fault generation for an SDOBench pack - author a family, check it offline, admit it live per family, report. Use when asked to generate or extend app-specific faults for an app with agents.
---

# Fault pipeline

One family at a time: `fault-author` -> `fault-check` (offline) -> live admission -> report.

## Rules

- Output lives outside the repo (`<exp>/fault-gen/<app>/<name>/`); a human promotes accepted
  families into `examples/<app>/faults/`. Held-out faults never enter the repo or the skills.
- `sdobench fault check` is the gate for a family (an entry with `impact`); `fault lint` alone, which
  CI runs, does not look at `impact`. The harm floor is 10% of requests failing at the strongest
  point. A missing journey is added, not a reason to drop; a missing primitive is named.
- Live admission is per family, not per instance: `sdobench fault admit --id` at the points `fault
  check` prints on the claimed target (strongest, mild, both ends of a parameter with no direction);
  the rest inherits only along the strength diagonal, within the match.
  One live stage per cluster, a quiet host, `docs/fault-admission.md` for reading failures.
- Runs record their own validity (`takes`, `hurts`, `docs/templates.md`): a fault that did not
  take or hurt is invalid and left out of grading.
- Never read Secret values; never name public ops or SRE benchmarks.

## Report (`REPORT.md`)

One row per family: claimed share (`impact`), instances bound, strongest point measured (bad
seconds, with noop baseline mean and spread over 3+ runs), mild point, call (KEEP, REVISE with the
fix, PARK for a primitive, DROP). Then: what is still injected (must be nothing), missing primitives
ranked, the lesson for these skills.
