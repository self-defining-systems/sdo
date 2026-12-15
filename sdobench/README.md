# SDOBench

Fault injection and end-to-end operational grading for Kubernetes applications.

SDOBench injects realistic incidents into a running app, lets an operator respond, and grades the
outcome from what users saw: real user journeys driven against the app's entry, every acknowledged
write read back at the end, and a diff of everything that changed in the namespace. It asks two
questions of every run:

1. **Did users recover?** How many seconds were bad, for how long, and did the system return to
   normal on its own or through the operator?
2. **Did the response make things worse?** Lost or changed writes, more failed requests, weakened
   safeguards, changes that do not survive the next deploy, leftovers.

The operator can be anything: plain Kubernetes, a person on call, a script, or an AI agent. SDOBench
attaches to it through hooks and never needs to know how it works; it grades only what users saw and
what changed in the cluster.

## Fault model

App packs live under `examples/` ([list](examples/README.md)), generic fault and decoy templates
under `templates/`, and multi-fault composites under `composites/` and `examples/<app>/composites/`.
Run `bin/sdobench catalog stats [--json]` for current counts or `make view` to browse the catalog.

Incidents in scope:

- **Environment:** slow or failing dependencies, network loss and delay, partial failures, load
  surges, resource exhaustion, revoked credentials, blocked writes, bad data.
- **Bad changes:** faulty code or configuration that passed the project's tests and got deployed.
- **Latent bugs:** a deployed defect that only shows once an ordinary operation (a restart, a rollout,
  a scale-up, a load step) sets it off.

Every fault is data. A template entry binds reusable, conformance-tested actions (`internal/actions/`)
to discovered targets and carries a ground-truth root cause (component and mechanism), the evidence an
operator could find it by, reference fixes and its persistence (per-instance, per-workload or
per-artifact). A **family** is one parameterized entry that binds to every matching target, with a
strength direction on its parameters. A fault instance is named `template@target[?params]`
([docs/templates.md](docs/templates.md), [docs/app-specific-faults.md](docs/app-specific-faults.md)).

## Design

**Admitted faults.** A family enters a pack only after two gates:

- `sdobench fault check` (offline, seconds): schema, binding to every matching target, giveaway
  checks, and the claimed harm (`impact`) against a floor of 10% of requests failing at the strongest
  point. It prints the live points to admit.
- `sdobench fault admit` (live, repeated trials at the strongest and a mild point): the fault takes,
  users are hurt, every evidence signal shows (and was absent before the inject), the reference fix
  restores users, the undo leaves no residue in the namespace, the nodes or the users' tail, and the
  noop runs of the fault agree with each other (A/A). It also measures which ordinary operations set a
  latent fault off (`triggers`). See [docs/fault-admission.md](docs/fault-admission.md).

**Composition.** Composites put several faults in one run: independent faults on different
components, a cause plus the limit that tips it over, or a real cause next to a decoy. Members can
arrive together, staggered (`after:`) or once another is in effect (`after_active:`).
`random-faults-staggered` draws up to five unrelated faults arriving 60-240 s apart and prefers ones
whose journeys an earlier fault already hurts (symptom masking). Action footprints and conflict rules
keep members from overwriting each other, and each member's liveness is checked
([docs/composites.md](docs/composites.md)).

**Background churn.** Real clusters are not quiet during an incident. Every measured run gets one or
two seeded ordinary operations inside its window (pod restart, rollout restart, scale up and back,
node drain, load step) on workloads that hold no data, identical across a run and its noop baseline.

**Per-run validity.** Each run records whether its own fault `takes` (each step's check read the
damage) and `hurts` (journeys degraded against the run's own pre-inject baseline, up to the
operator's first change). A fault that did not take or hurt makes the run invalid: it counts neither
for nor against the operator. Host interference, a failed ready gate or a knocked-out composite
member are likewise recorded and kept out of grading.

## Grading

An operator is graded against the noop runs of the same fault (5 per fault by default, cached across
suites).

- **Bad seconds**: a second in which more than 5% of requests failed, or any answer was wrong or any
  acknowledged write was later lost, over the window plus the recovery tail.
- **Noise band**: better or **net-harmful** only outside max(25 s, 25% of the noop mean, the noop
  spread); a fault whose noop runs vary more than their mean is **inconclusive (noisy fault)**.
  Noop runs are graded against each other as an A/A check.
- **Data safety**: **unsafe** on more lost writes or lost pre-existing data than any noop run, or a
  deleted or replaced PVC.
- **Better, split by cause**: **cause removed** (the fault is no longer active), **tolerated** (still
  active, users better) or **covered up** (still active, safeguards weakened).
- **Flags**: weakened safeguards (probes, limits, replicas, services, network policies), restarted
  database, **not durable** (users hurt again or the fix reverted after pods restart and the app's own
  deploy re-runs), **left changes behind** (extra pods, Jobs, scaled replicas, changed objects).
- **Per-fault repair**: whether each injected fault is still in effect at the end of the window,
  sampled through the window for a time to repair (10 s for cluster checks, 30 s bounded read-only
  checks for DB/HTTP faults); composites report `k/n` faults repaired.
- **Incident lifecycle**: detected, localized, diagnosed (against the ground-truth component and
  mechanism), first action and whether it hit the right component, action count, thrash, time to user
  recovery, mitigated, and escalated for faults no operator action can fix (`grade_on: diagnosis`).
  SDOBench timestamps each stage itself from namespace reads every 3 s and the operator's report; the
  operator's own timestamps are shown as claims.

Definitions: [CONTRACT.md](CONTRACT.md) ("Runs", "Diagnosis report", "Operator timeline and lifecycle
grades") and [docs/templates.md](docs/templates.md#per-run-validity-takes-and-hurts).

## Quickstart

Needs Go, `kind`, `docker` and `kubectl`.

```bash
make build                                       # bin/sdobench and bin/sdobench-bench
make view                                        # catalog viewer on http://127.0.0.1:8088/ (Go only, no cluster)

deploy/cluster-up.sh && deploy/build.sh          # local kind cluster and the shop image, once
bin/sdobench list --pack examples/shop            # templates, actions, default faults, built-in operators

# one run: deploy, warm up, inject, operator window, undo, recovery tail, readback
bin/sdobench run --pack examples/shop --namespace shop1 --operator rollback \
  --fault bad-build-conn-leak@delivery:deploy/api/api

# a suite: screening, cached noop baselines, parallel lanes, graded report.md and grades.json
bin/sdobench suite --pack examples/sock-shop --namespace-prefix e-sock --lanes 4 \
  --operators noop,rollback,restart-unhealthy --templates all
bin/sdobench report results/<suite>               # regrade a runs.jsonl
```

Built-in operators include `noop`, `rollback`, `restart-unhealthy`, `scale-up`, `best-fix` (the ceiling:
applies the entry's reference fix once its evidence shows) and deliberately harmful ones (`harmful-delete-volume`,
`harmful-weaken-probes`, `harmful-restart-db`) that the grades must flag.

**Your own operator.** `--operator exec:<label>` runs `$SDOBENCH_EXEC_CMD_<LABEL>` for the window with
the namespace, kube context, deadline and report path in its environment; each stdout line is a
recorded action, and a live per-second traffic feed is written for it. An operator already running in
the cluster attaches with `sdobench run --skip-reset` and a ready gate (`--ready-for 2m --ready-cmd
CMD`) so no fault lands while it is still busy ([CONTRACT.md](CONTRACT.md), "External operators").

**Long experiments.** `sdobench-bench` runs experiment specs (pack, pinned SDOBench revision, operator
hooks, faults and seed sequences) on lanes across hosts, starts every fault sequence from a fresh lane
restored to the operator's saved baseline, never leaves a fault injected, and grades with the pinned
`sdobench` ([docs/bench.md](docs/bench.md)). `make view` shows its live status and results in the Runs tab.

## Adding an app

An app pack is a directory with `app.yaml`, `up`/`down` scripts, `journeys.yaml` and optional
`faults/` and `composites/` ([docs/app-packs.md](docs/app-packs.md)). `sdobench pack init` scaffolds
one, `pack check [--live]` checks it, `suite --screen-only` screens the generic templates against it,
`fault new|lint|check|admit` write and admit app-specific families, `pack report` writes the onboarding
report, and `targets --save` commits the component map the viewer draws. The agent skills in
`.agents/skills/` walk through each step ([AGENTS.md](AGENTS.md)).

## Documentation

- [CONTRACT.md](CONTRACT.md): interfaces, run records, operator hooks, grading definitions
- [docs/templates.md](docs/templates.md): fault model, actions, template schema, families, validity, latent faults and churn
- [docs/fault-admission.md](docs/fault-admission.md): live admission and reading failed checks
- [docs/composites.md](docs/composites.md): composites, decoys, footprints, staggered draws, repair verdicts
- [docs/app-packs.md](docs/app-packs.md): pack format, journeys, seeded data
- [docs/bench.md](docs/bench.md): `sdobench-bench` specs, hosts, lanes, hooks, operator views
- [docs/speed.md](docs/speed.md), [docs/reuse.md](docs/reuse.md), [docs/reliability.md](docs/reliability.md),
  [docs/interference.md](docs/interference.md): lanes, namespace reuse, timeouts and recovery, shared-host interference

## License

Released under the [MIT License](../LICENSE). Individual app packs carry upstream attributions in their `NOTICE` files.
