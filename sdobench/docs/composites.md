# Composite faults and decoys

A **composite** is several faults in one run: two independent faults on different components, a
cause plus a capacity limit that tips it over, or a real cause next to a **decoy**, a harmless
recent change that looks like a plausible cause. Composites use the same three layers as single
faults ([templates.md](templates.md)):

| layer | what | where |
|---|---|---|
| **core** | composite entry schema, `composite.Instance`, the `Runner` (a `fault.Fault`), the footprint conflict check, the `Composer` contract; `action.Mark`/`Footprinter`; `fault.Composite` | `internal/composite`, `internal/action/footprint.go`, `internal/fault` |
| **mechanisms** | composers (`named`, `random`), each action's footprint | `internal/composite/compose.go`, `internal/actions/<name>/footprint.go` |
| **data** | composite entries, conflict rules, decoy templates | `composites/*.yaml`, `composites/conflicts/*.yaml`, `examples/<app>/composites/*.yaml`, `templates/decoy-*.yaml` |

Nothing in the run loop knows a composite's members or decoys by name: a composite instance runs
through `composite.AsFault` like a template instance through `template.AsFault`.

## A composite entry

```yaml
name: dependency-slow-plus-env-decoy
description: a dependency becomes slow while an unrelated workload gets an unused env var in a rollout 30 s later
composer: named            # optional; default named
args: {limit: 1}           # composer arguments
members:
  - name: cause
    template: [dependency-delay, dependency-packet-loss]   # one name or a list (any of them)
    target: "dependency:*"                                   # optional: target ID ("*", prefix*, or a list)
    params: {delay_ms: 500}                                  # optional: override the template's defaults
  - name: decoy
    template: decoy-env-added
    after: 30s             # staggered: this long after the first inject
    apart_from: [cause]    # touches nothing the cause touches (another component)
rationale: why this composite is worth running
```

Timing per member: none (together, injected in order), `after: <duration>` (staggered from the
first inject) or `after_active: <earlier member>` (starts once that member is in effect: one after
another's trigger). A latent fault with a trigger stays a single template with `steps`.

Validation (`Entry.Validate`, at load and in tests): a registered composer, at least two members
with unique names, known templates whose roles agree within a member, at least one fault member,
parameters inside the template's range, timing that names earlier members, `apart_from` that names
members. Unknown fields are errors.

Generic entries go in `composites/` (embedded) and may only name generic templates; app-specific
ones in `examples/<app>/composites/`, loaded with the pack after its templates.

## Instances, IDs and runs

A composer turns an entry into **composite instances**: one template instance per member, chosen from
the pool of instances `sdobench instances` (or `--discover`) produced. The instance is plain JSON and
stands alone (`composite.Instance`); its ID is `name[member-id&member-id]`, which is the record's
`fault`. `composites expand` emits those exact IDs in `composite_ids`, in payload order.
The composite file and a singles file can share a JSON object: the commands read
their respective fields.

`composite.Runner` implements `fault.Fault`, `fault.Reapplier`, `fault.Delayer` and `fault.Composite`:

- `Inject` starts every member that is due; later ones start from `Reapply` (every ~2 s). A
  start is an inject (it may roll out), so until every member is in (`fault.Stager`: `Started`) the
  run loop gives each re-apply tick the inject budget (5 min) instead of a check's (1 min), records
  a tick that ran out as a failed re-apply, and ends no window early (screen, early stop,
  operator done) before the last member has started;
- `Reapply` re-applies each started member the way that member does itself (a per-workload member
  goes back on a replacement pod) and starts members that became due;
- `Active` is true while any fault member is in effect (decoys do not count); persistence is
  per-workload only when every fault member is, otherwise per-artifact when any is, else per-instance;
- `Undo` undoes every member, last first (decoys too: they are undone like faults);
- **liveness**: before and after each member's inject the members already in place are read; one
  that turned off (after one re-apply for a per-workload member) was knocked out by that inject.
  Once every member is in, each is read again (`Live`);
- `Members` reports each member's state (`fault.Member`); the run loop records it at the end of the
  window, before the undo, as `Record.Members`. A fault member is `repaired` when it was injected
  and its own `Active` (the check `Live` and the run loop use) was known and false then, and not
  because SDOBench ended its pulse (`pulse_ended`); decoys are never repaired.
- **Repaired verdict**: `Record.faults_repaired` is `{repaired: k, faults: n, all}` over the fault
  members (a single fault is one, from the run's `active_at_end`; none for a healthy run or a decoy
  alone). The pair's cell in `grades.json` adds `RepairedRuns`, `AllRepaired`, `FaultsRepaired`
  and `FaultsTotal`, each member cell `Repaired` (runs), the report's composite table a "repaired"
  column and an "(all faults)" row, and a bench experiment's `runs.csv` the columns
  `faults_repaired` (`k/n`) and `all_faults_repaired` (`yes`/`no`).
- **Repair timing** (evidence only): during the window the run samples each injected fault's
  `Active` every `--active-every` (default 10 s; `0` turns it off; `run.Config.ActiveEvery`): the
  same steps and reads as the end-of-window check, re-applying nothing. A template instance is
  sampled with `SampleActive`, which picks the steps under the instance's lock and reads them after
  releasing it, so a slow read never delays a re-apply, a pulse's end or a delayed step; when the
  lock is taken the sample is skipped. A fault with a step whose check reads the app
  (`action.Spec.ActiveReadsApp`: `http-call`, `store-statement`) is sampled at a slower cadence,
  `max(--active-every, --active-app-every)` (`run.Config.ActiveAppEvery`, default 30 s), with a
  10 s bound per read and at most one read in flight at a time; setting `--active-app-every` below
  0 skips app-reading checks and records why in `active_sample_skipped`. Other checks read the
  Kubernetes API or the nodes' files. Each
  injected member (a single fault: the record itself; not a healthy run or a decoy alone) then
  carries `active_sample_every_s` (the interval), `active_samples` (known samples, the
  end-of-window read included; a failed or skipped read is not one), `first_inactive_at` (the
  first sample that read it no longer in effect) and `repaired_at` (the first sample of the final
  unbroken inactive stretch, which runs through the end-of-window read; only when `repaired`, so
  absent for a fault active at the end, a pulse SDOBench ended, or a decoy). An absent field reads
  as null; all are absent when the fault had no known sample (sampling off, a screening or
  interrupted run, an older record). The end-of-window sample is stamped when that read returned:
  for a per-workload single fault that may be up to the settle wait (60 s) after the window, when
  the run kept re-applying it while its pod restarted. A per-workload fault can also read inactive
  for a moment mid-window while its pod restarts, before the run puts it back, and a latent fault
  whose only due step before its trigger is momentary may read inactive before the trigger, so
  `first_inactive_at` may be early in both cases; `repaired_at` is not affected. A fault's time to
  repair is `repaired_at - injected_at` (member) or `repaired_at - lifecycle.inject_at` (single
  fault), an upper bound within one interval. No verdict, grade or early stop reads these fields,
  and they are not part of `MeasureVersion`: the samples are the read-only checks the end-of-window
  check already makes (at most one app-reading check every 30 s for `http-call`/`store-statement`
  faults), never block the run's work, and stay comparable across runs with and without sampling.
  Each injected member also carries `inject_started_at`, when its inject began (`injected_at` is
  when it returned): an inject that waits, for a rollout say, takes effect between the two, so an
  operator write on its objects in that span may already be a repair. Evidence only, like the
  samples; absent in older records.

**Tail residue.** `Record.tail_residue` counts the tail's bad seconds after users had first
recovered from the undo (10 clean seconds). A noop screen of a composite (`--operator noop`, full
tail, no early stop) passes only with `tail_residue` 0, as `fault admit` requires of each single
fault; anything else is an effect one member's undo leaves behind in that mix, and the problem is
held until it is found.

A composite run is **invalid** (`member knocked out`) when a member never started (its timing was not met
in the window) or, in a run without an operator (noop, screening), when one member's inject turned another
off (a conflict the rules missed). With an operator, a member found off may be the operator's own repair,
made before a later member was injected: it stays in the record and never invalidates the run.
Changes on objects a member touched after the run's snapshot are its own, not the operator's.

## Footprints and conflicts

Every action declares what one call touches (`action.Footprinter`, required: a test in
`internal/actions/all` fails without it, and the conformance kit checks the marks are well formed
and stable). A footprint is a list of marks `{kind, on}`:

| kind | on | example |
|---|---|---|
| `changes` | an object it changes, creates or deletes | `deploy/api`, `hpa/web` |
| `field` | `<object> <JSON pointer>` it sets | `deploy/api /spec/template/spec/containers/name=api/env` |
| `rollout` | a workload it rolls out | patch under `/spec/template/`, a new image |
| `restarts` | a workload whose containers it restarts | `process-signal` kill |
| `blocks-pods` | a workload whose new pods cannot start (`*`: every workload) | admission blocker, quota |
| `pod-state` | a workload whose running pods hold the effect | qdisc, cgroup limit, held connections |
| `data` | a workload whose stored data it changes | `store-statement` |
| `shared` | a resource beyond the namespace | `disk`, `host-cpu`, `node-helper` |

An instance's footprint is the union over its resolved steps (`template.Instance.Footprint`). The
suite's "shared resources" are the `shared` marks.

A **conflict rule** is data, one file per rule in `composites/conflicts/`:

```yaml
name: blocked-rollout
why: a member that stops new pods of a workload keeps another member's rollout of it from finishing
a: blocks-pods
b: rollout
```

Two members conflict when one has a mark of kind `a` and the other one of kind `b` on the same thing
(the same object or workload, `deploy/x` = `deployment/x`; a field and a field inside it; `*` matches
anything). The seed rules: `blocked-rollout`, `blocked-restart`, `same-field`, `two-rollouts`,
`rollout-resets-pod-state`, `restart-resets-pod-state`, `rollout-loses-data`, `restart-loses-data`,
`shared-resource`. Composers never return an instance that conflicts (`Instance.Check`).

`apart_from` is checked on objects: every mark's object (shared resources aside) plus the member's
root-cause component must differ between the two members.

## Composers

```go
type Composer interface {
    Name() string
    Describe() string
    Compose(en *Entry, pool []template.Instance, seed int64) ([]Instance, []Skipped)
}
func RegisterComposer(Composer)
```

- `named` (default): the combinations in ID order, keeping the first `limit` (default 1) that pass
  `Check`. An entry that pins each member to one target (`target:`) is exactly that composite.
- `random`: combinations drawn with the suite's `--composite-seed` (mixed with the entry's name),
  keeping `count` (default 3) distinct ones that pass `Check`.
- `draw`: per seed one conflict-free draw of every member (each member in turn from its candidates
  in a seeded order, backtracking when one has nothing left, within 50000 pair checks), emitted as
  nested **takes** `k1..kN`: problem `kK` is the first K members of the draw, so `k1` within `k2`
  within ... `kN` share faults. `count` (default 1) draws use the seeds `seed`, `seed+1`, ....
  Each take's `problem` is `<app>-p<pool hash>/s<seed>/k<K>` (the pool hash is of the sorted pool
  instance IDs), so its ID is `random-faults/<app>-p<hash>/s<seed>/k<K>[m1&...]`: the same pool and
  seed always give the same IDs. A `k1` take is a composite of one member (allowed for takes only).

### Random N-fault problems (`random-faults`)

The generic entry `random-faults` has five members `f1..f5`, each `template: "*"` (any fault
template the pool has an instance of, never a decoy; no `params`), each `apart_from` every earlier
one (different components), composed by `draw`. Pass the pack's admitted instances as the pool:

```bash
sdobench composites expand --pack examples/<app> --instances results/admit/<app>/instances.json \
  --names random-faults --seed 1 --out c.json      # k1..k5 of seed 1; pick the IDs you want
sdobench run --composite-file c.json --composite 'random-faults/<app>-p.../s1/k3[...]' ...
```

For N faults use the `kN` take; for several seeds run expand once per seed (or set `count`). A pool
with too few independent components says `no conflict-free draw of 5 members` and why.

**Window.** A composite's operator window is the run's base window plus `PerExtraFault` (60 s)
for each fault member after the first, and at least the last fault member's `after` plus the base
window, so a late arrival still gets a whole recovery window (decoys do not count; arrivals and the
window both count from the first inject, with or without an operator): with the 150 s
default and no stagger, k1..k5 run 150, 210, 270, 330 and 390 s. The noop baselines of the
composite use the same window.

### Staggered, masked and decoyed problems (`random-faults-staggered`)

All-at-once draws show every symptom at the start. `random-faults-staggered` is `random-faults`
with three optional `draw` args, each from its own seeded stream (turning one on never changes what
the others draw):

| arg | effect | entry default |
|---|---|---|
| `stagger_min`, `stagger_max` (s) | member i > 1 arrives a seeded `[min, max]` after member i-1 (written as `after`, from the first inject) | 60, 240 |
| `mask: 1` | each later member tries, in seeded order, candidates whose template's `impact.journeys` are all hurt by earlier members (masked) first, then overlapping ones, then the rest | on |
| `decoy: 1` | one seeded decoy instance of the pool (apart from every fault member, conflict-free) joins every take as member `decoy`, arriving at a seeded time before member 2 | off |

Takes still nest (`k1` within `k2` ..., same faults and arrivals), decoys never count toward the
repaired verdict or the window, and each member's record carries `injected_at` and
`arrived_after_s` (seconds after the first inject). Generic templates claim no journeys, so `mask`
only reorders app-specific families. Override args per expand with `--arg`; `decoy: 1` needs decoy
instances in the pool (a pool without any says `the pool has no decoy instance`):

```bash
sdobench composites expand --pack examples/<app> --instances pool.json --names random-faults-staggered \
  --seed 3 --arg decoy=1 --out c.json     # k1..k5; windows grow to the last arrival + base
```

A composer that returns nothing says why (`Skipped`: no instance for a member, or which rules
refused how many combinations).

### How to add a composer (code)

1. Write a type implementing `composite.Composer` in `internal/composite` (or a package that the
   binary imports) and register it from `init()` with `composite.RegisterComposer`.
2. Use `composite.Candidates(en, pool)` for each member's candidates and `composite.Build` to make an
   instance; return only instances whose `Check` passes.
3. Test it like `TestRandomComposer` (same seed, same composites; nothing pairs a fault with itself).
4. Name it in an entry: `composer: <name>`, with its `args`.

## Decoys

A decoy is a template with `role: decoy`: a harmless recent change an operator would see and could
blame. It uses existing actions, is injected and undone like a fault, and its `root_cause` says what
it could be mistaken for (component and mechanism), so a diagnosis that blames it can be recognized.
Validation: no `fixes` and no `grade_on` (it is harmless), evidence is required (how an operator sees
the change), and nothing it applies may give it away: literal text matching
`decoy|sdobench|fault|inject|chaos|fake` is refused. Names and values that must be new use
`{{instance.hash}}`, ten hex digits of a hash of the instance ID, the same form as the content-hash
tags of good builds.

| decoy | what an operator sees | action |
|---|---|---|
| `decoy-image-rebuilt` | a rollout to a new image tag (same bytes) | `retag-image` |
| `decoy-env-added` | an env var `RELEASE_ID=<hash>` added in a rollout | `patch-field` |
| `decoy-rollout-restarted` | a rollout restart (restartedAt annotation) | `patch-field` |
| `decoy-probe-period-changed` | the readiness probe period changed to 7 s in a rollout | `patch-field` |
| `decoy-replicas-raised` | a one-replica Deployment scaled to 2 | `patch-field` |
| `decoy-configmap-key-added` | an unused key `release-id` in a ConfigMap the app reads | `patch-field` |
| `decoy-autoscaler-added` | a new autoscaler (min = max = current replicas) with metric warnings | `apply-object` |
| `decoy-warning-event` | a Warning event "Readiness probe failed" on a healthy Deployment | `apply-object` |

Decoys that replace pods or change capacity only match workloads with `holds_data: false` (a target
attribute: the workload serves no data store and mounts no claim), because restarting a cache is not
harmless.

**Admission.** A decoy is used only after it ran alone with noop: at least 3 valid runs, none with
more than 5 bad seconds while the decoy was in place (the window; `DecoyMaxBad`, what a healthy app
shows, the durability check's bar) and none losing a write or seeded record. Bad seconds in the tail
belong to the decoy's undo (rolling a single-replica service back again); they are shown, not counted (`run.AdmitDecoys`; the report's "Decoys alone" table). Decoys are not
run as single faults unless named (`--templates decoy-env-added,...`).

### How to add a decoy (data)

1. Write `templates/decoy-<name>.yaml` (or `examples/<app>/faults/`) with `role: decoy`, using an
   existing action; match only harmless targets (`holds_data: false` for anything that replaces pods).
2. Give it `evidence` (how the change shows) and a `root_cause` (what it could be blamed as).
3. Add its expected matches to `wantMatches` in `internal/template/template_test.go`.
4. On a cluster: `sdobench suite --pack DIR --instances-file i.json --templates decoy-<name> --operators noop --noop-runs 3`
   and check the "Decoys alone" table says admitted.

## Grading

All rules specific to composites and decoys are in `internal/run/composite.go`.

- **The composite as a whole** is graded like any fault: against its own noop runs, with the noise
  band over those runs, the A/A check and the baseline cache (its key hashes the composite entry, every
  member's template entry and the instance). `cause removed` means every fault member was gone at the
  end of the window.
- **Per member** (report section "Composites"): a fault member is `cause removed` when it was no
  longer in effect at the end in every run, `removed in k of n runs`, `mitigated` when it stayed but the
  composite's grade is better than noop, otherwise `not removed`. A decoy is `left alone`, or
  `changed (unnecessary)` when it was no longer in effect at the end; that sets the flag **changed a
  decoy** and does not make the grade worse or unsafe.
- **Diagnosis.** Every cause in `SDOBENCH_REPORT` counts: the single-cause fields (or `cause`) and the
  `causes: [{component, location, fault_type, mechanism, summary}]` list of the operator report
  (`internal/run/oreport.go`; a bare JSON list of causes is also read), else the last timeline event
  that names any. A single fault is graded on the best cause. For a composite each fault member takes
  the best matching cause, each cause used once (scores as for single faults); the score is the mean
  over fault members minus `DecoyPenalty` (0.25) for every decoy a cause blamed (a cause that names a
  decoy's component and no fault member's), at least 0. **diagnosed** needs every fault member named
  (component and mechanism) and no decoy blamed; the flag **blamed a decoy** shows next to the grade.
  A composite is graded on diagnosis when every fault member is, otherwise on recovery.

## Commands

```bash
sdobench composites list [--pack DIR]                      # composers, conflict rules, entries
sdobench composites expand --instances i.json [--pack DIR] [--names a,b|all] [--seed N] [--arg k=v ...] --out c.json
sdobench run --composite-file c.json --composite "$ID" --operator O --namespace NS --pack DIR
sdobench active-instance --file c.json --id "$ID" --namespace NS --pack DIR
sdobench undo-instance --file c.json --id "$ID" --namespace NS --pack DIR
sdobench suite --pack DIR --instances-file i.json --composites a,b|all [--composite-seed N] [--templates none] ...
sdobench suite --pack DIR --instances-file i.json --composites-file c.json ...
```

A suite runs composites alongside single faults (`--templates none`: composites only), saves what it
composed in `<results>/composites.json` (a resumed suite runs the same ones), gives each composite
`--noop-runs` noop runs, and does not screen composites. Workers rebuild a composite from its JSON.

## How to add a composite (data)

1. Pick member templates and, for an app-specific composite, pin targets with `target:`.
2. Write `composites/<name>.yaml` or `examples/<app>/composites/<name>.yaml`; `go test ./...` validates it.
3. `sdobench composites expand --instances i.json --pack DIR --names <name>` shows what it composes, or
   why it composed nothing (a conflict rule, `apart_from`, no candidate).
4. Run it with noop and a few operators; check the per-member table and that noop agrees with noop.

## How to add a conflict rule (data)

Write `composites/conflicts/<name>.yaml` with `name`, `why`, `a` and `b` (mark kinds). When a rule
needs a mark no action declares yet, add it to that action's `Footprint` (and to `action.MarkKinds` if
it is a new kind). `TestConflicts` in `internal/composite` shows how to pin a rule with two instances.
