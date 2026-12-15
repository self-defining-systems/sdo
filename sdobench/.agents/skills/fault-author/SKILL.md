---
name: fault-author
description: Write one parameterized fault family for an SDOBench pack from its journeys, components and stores - story, match pattern, params with a worse direction, inject, undo, evidence, fixes - with a harm estimate. Use to add app-specific faults; stage 1 of fault-pipeline.
---

# Author a fault family

A family is one entry in `examples/<app>/faults/<name>.yaml` that binds to every matching target,
not one pinned id. Format: `docs/templates.md`; method, catalog, good practice:
`docs/app-specific-faults.md`.

1. Read the pack: `journeys.yaml` (what users do, weights), `targets.json` (components, stores),
   then the source at the pinned versions (fetch into `$SDOBENCH_CACHE`, never the repo).
2. Pick a mechanism **many requests cross**: a shared store, a config several services read, a
   rollout, a limit. One feature on one route is too mild (the pilot's faults failed 6-15 s of 150 s).
3. Write the entry:
   - `description`: what goes wrong. `why`: the realistic story (an upgrade, an import, an expiry).
   - `match`: a pattern (`kind` plus `attrs`, or `id`/`ref` with `*`), so one file is many instances.
   - `params`: ranges, one `strength: higher|lower` (the worse direction); the strongest end must hurt.
   - Steps use `{{target.*}}` and `{{param.*}}`, never a name only one target has. `undo` is exact and
     safe twice; `check` reads the damage; evidence is real signals (copy log patterns from pod
     logs); `fixes` are what an operator does; `rationale`, `provenance`.
   - Policy, budget, ingress: `apply-object`. One setting in a ConfigMap file: `patch-config-key`, match `via: file-key`, `key_path: "/flags/*/x"`; `config_key` fixes. Metastable: a steady step plus a `for:` pulse step.
   - Nothing in the namespace says fault, inject, chaos or fuzz. Never read Secret values.
4. State the harm in `impact`: `target` (the target the share covers), `journeys`, `share`, `basis`.
   `share` is an estimate, in the admission bar's unit: failed requests over all requests the
   checker sends, readbacks included, at the strongest parameter (the point a suite runs).

## Harm floor

A family estimated below **10%** of user requests failing at the strongest parameter is not written
(`template.HarmFloor`): at that level its bad seconds fall inside the noise. Widen the match or pick
a shared mechanism instead. Missing primitives (data-row seeding with an exact undo, per-journey
load) are named NEEDS-PRIMITIVE, not faked. Next: `fault-check`. Never name public ops or SRE benchmarks.
