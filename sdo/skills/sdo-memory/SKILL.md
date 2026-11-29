---
name: sdo-memory
description: Find and use operational memory by logical ID, or validate authorized memory edits. Covers artifact ownership, accepted provenance, and the worker's typed authoring interface.
---

# Operational memory

Memory exists so later incidents are fixed faster and cheaper. Read and reason across all accepted memory; incident-linked entries come first and full files remain readable in the checkout. Edit only the artifact classes and proposal checkout your task authorizes.

1. Learned playbooks are in the checkout at `.sdo/playbooks/<id>/README.md` (plus programs; run from the checkout root). Grep them for the error text or component you observed before repairing from scratch; read a playbook before using it, list each playbook whose repair you followed in `applied_playbooks`, and check its diagnosis against current resources first, or after applying when the match is ready to mitigate.
2. For detector changes, read [`sdo-detectors`](../sdo-detectors/SKILL.md).
3. The [generated layout and ownership map](references/layout.md) lists every `.sdo/` path and its owner; preserve accepted provenance, and the task's actor, phase, accepted base and incident identity.
4. Validate final edits with `sdo-operator memory check` and correct named diagnostics before checking again. The broker owns acceptance; it reuses a trusted check only for identical final bytes, accepted base, policy and toolchain.

## Memory principles

- Treat memory as advice and accepted source as intent; check both against live state before acting.
- Keep one failure mechanism per playbook; refine it when only a resource or parameter differs.
- Memory belongs to this application and may name its own commands and fields (programs bind components and stores by relation or parameter); generalize over what varies between incidents, not away from the application. Bind what varies (which rows, which workload) from findings, Diagnose or responder values; keep this application's constants in one logical helper and the README. A program for the mechanical part beats none.
- Use detectors to find problems proactively and playbooks to diagnose and mitigate; their relationship need not be one to one.
- Refine a playbook whose mitigation failed or was undone, or set `status: retired` and a nonempty `retired_reason` in its front matter; retired playbooks remain in history but are not compiled or offered.
- Keep memory small and current: give each playbook README a one-line `description:` in its YAML front matter; merge duplicates. SDO generates the playbook index from each README's first heading; never edit it.
- A script fix is a first-class learnable mitigation with relation-derived Values, within incident budgets.
- Preserve credential references, never resolved values: typed database repairs accept env or namespace-local ConfigMap keys and optional literal assignment names; only the executor resolves them.
- Exclude benchmark/grader details, secrets and physical paths from memory text; physical layout is only for checkout edits and tooling, while prose and results use logical IDs.

The [generated runtime contract](references/runtime.md) defines decision fields, envelope shape, tool names and capture phases. Read [validator rules](references/rules.md) when a diagnostic names an ownership, layout or schema rule.

## Incident verification

The controller decides Recovered for an alert-opened incident; the responder's first message says when to return.
`sdo detect` runs the detectors on reads taken now, `sdo detect TEST` sends one
user test's scheduled request now, and `sdo detect --wait SECONDS` waits up to
SECONDS and returns early when the result of the agent's last change is in, a finding is new since the handoff, the incident's alert set changes or Recovered holds. If Recovered holds while a read is running, the wait can return the recovery notice without that read's output. The host is read-only; only the controller applies
plans. Agents must reach accepted memory only through `sdo` incident tools, never
a host socket or a prober URL.
