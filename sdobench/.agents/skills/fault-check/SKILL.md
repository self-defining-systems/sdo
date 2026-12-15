---
name: fault-check
description: Check an SDOBench fault family offline, with no cluster - bind it to every matching target of the pack's static inventory, validate schema, undo, evidence, the rendered admission points and the harm claim, and print the instance list. Use after fault-author and before any live run.
---

# Check a fault family (offline)

```
bin/sdobench fault check --pack examples/<app> [NAME...] [--targets F] [--out instances.json]
```

Reads the pack's `targets.json` (a committed, sanitized snapshot; no cluster needed. A pack without
one: `sdobench targets --from RAW_MAP --save --pack DIR`, or `--targets F`) and `journeys.yaml`.
Seconds. For each family it:

- lints (schema, TODOs, giveaways, `rationale`, `provenance`);
- **binds** it to every matching target (none is an error) at the strongest point, and renders every
  step, evidence and fix;
- checks undo and evidence: a store step's `undo` differs from its `statement`, `{{captured}}` needs
  a `capture`, evidence names workloads the inventory has;
- holds `impact` to the harm floor (10%), to the pack's journeys and to what they carry, readbacks
  counted.

Output: the instance IDs, and the admission points on the target `impact.target` names (a warning
and the first target when it names none): strongest, mild, and both ends of each parameter without a
direction. `--out` writes the instance list for `sdobench suite`. Exit 1 on any error.

The inventory is a snapshot, an approximation of live discovery. Live admission stays `sdobench fault
admit --id <point>`, per family; other targets of the match and the points between inherit the
verdict while harm grows monotonically (`docs/fault-admission.md`). An offline pass shows a family is
well formed, not that it hurts.
