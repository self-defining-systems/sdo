---
name: playbook-writing
description: Turn the fix you just made into a playbook SDO can run by itself next time.
---

Start from `examples/template-drift/` or `examples/stuck-pods/`. Write `diagnose.go` and `mitigate.go` in `.sdo/playbooks/<id>/`. Every signature is on [sdk-card.md](../sdo-playbook-authoring/references/sdk-card.md) (actions, `program.EnsureExec` for SQL/CLI) and [sdk-card-2.md](../sdo-playbook-authoring/references/sdk-card-2.md) (store and HTTP reads, app map, cause classes, detector reads). Read both once; do not grep SDK sources.

The playbook must fix the next occurrence, not replay this one:

- **Bind, never hard-code.** Find every target from live state: the bound finding, the app map (`ComponentOf`, `Sources`, `StoreTargetFor`), owners, selectors, or what `DiffAgainstSource` flags. No literal object, collection, key or value from this incident: the same fault on a sibling component must bind too.
- **Diagnose the cause, not the symptom.** Test the state your fix changed (row, setting, key or field), read live. A failing test, timeout or log line is a symptom: never require one; at most `Evidence` once matched.
- **The whole repair.** Every step users needed, in order, including follow-ups: restart clients holding a stale address after recreating a Service, readers of a fixed cache.
- **One bounded pass.** Each step once; wait on the effect (`WaitFor`, an Ensure observation), never a fixed sleep; bound every wait.

Rules:

- `Spec()`: the `ID` and no object role. Every pass tries it, so `Diagnose` finds its subject through `ReadView` and returns `program.NoMatch` when absent.
- `Diagnose`: select the fault's state exactly as seen (column type, constraint text, key). Return `program.Match`, `program.NoMatch` or `program.Unknown` (failed read, unbaselined store, unscanned `ScanTruncated`). It must Match its incident and stay `NoMatch`, not an error, when healthy or on another fault. An absent object is not a failed read; check its list.
- Secret drift: test only declared keys via `DiffAgainstSource`. Deliberate rotation can match and be reverted.
- `Mitigate`: the changes that fixed it (`program.DeletePod`, `program.RestartRollout`, `program.SetField`); for an `sdo mitigate X`, `program.X`, same fields. Fastest equivalent action; omit changes that didn't help. Carry a whole source restore as `program.ReconcileFromSource`.
- Scope absence claims to where you looked. Before recreating or overwriting lost data, require a live check for the authoritative copy; restore it if found, else leave the write to the responder.
- State the app manages (schema, migrations, caches): encode the app's own maintenance path, not the hand edit.
- Set the known-good value directly, not from controller history a repeat may lack.
- Memory may name this application's commands and fields; generalize over what varies, not away from the application. Automate mechanical steps; leave judgement to the README. No passwords. Script output is dropped; signal by exit code.

A cause with its own signal gets a detector naming the playbook: [detector.md](detector.md).

Write all playbooks, then run `sdo-operator memory check` once in the foreground (fix all it finds), then `memory test <id>`. Common results:

- `detector.healthy-baseline`, active finding: the predicate also holds on the healthy app; key it on the fault value itself.
- `diagnose on incident: failed` (NoMatch): compare your conditions with the capture it names, not with live state.
- `unverified` (Unknown, no evidence): the capture lacks a read your Diagnose makes. It never blocks; move on.
- `go.format`: `gofmt -w` the file. An unknown cause class: use one on sdk-card-2.md.

At closing it also runs new or edited playbooks on the recovered cluster: a Diagnose Match fails; checks exit 0 holds, 1 needs change; another exit or a read failing twice fails.

Reply in one line: what it does, or why none.
