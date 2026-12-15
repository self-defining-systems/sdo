# Changelog

All notable changes to SDO are documented in this file. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/). SDO is a research
prototype: interfaces and on-disk formats may change between releases.

## [Unreleased]

### Added

- **SDOBench in the repository** (`sdobench/`): the fault injection and
  end-to-end operational grading benchmark now lives here as its own Go module
  (`github.com/self-defining-systems/sdo/sdobench`) with its own workflow
  (`.github/workflows/sdobench.yml`). `sdobench host setup HOST:/path` places the
  repository checkout so that the tree lands at `PATH` (for example
  `/srv/sdo/sdobench`).

### Changed

- **SDOBench adapter renamed** (`benchmarks/fuzzops/` → `benchmarks/sdobench/`):
  the Python adapter, its tests, `benchmarks/lanes`, workflows, scripts and docs
  use the names the in-repository `sdobench/` harness uses: `SDOBENCH_*`
  variables, `bin/sdobench`, `sdobench-bench`, `sdobench.view/v1`,
  `sdobench.transcript/v1`, `sdobench.io/golden`, `values-sdobench.yaml`, and the
  `sdobench` keys in bench roots, specs and run records. Lane and step files still
  read and write the pre-`workload_rev` key `fuzzops_rev` for rollback.

## [0.2.0] - 2026-12-15

### Added

- **Go operability report (O1-O6).** Acceptance of a deployment, health commit or
  source advance is a typed, subject-bound Go report with no verdict field. The
  broker and every reader recompute the decision, and failures route by cause to
  the deployer, detection designer, responder or a human. The report is persisted
  outside `.sdo/` (evidence store, `SDO-Operability` trailer, `sdo-operability`
  ConfigMap).
- **User-journey-first onboarding.** Free-text user journeys from the people
  running the application (`--journeys`/`--journeys-file`, or `journeys:` in the
  goal file) drive onboarding; `onboarding.journeys_required` defaults to true.
  The detection designer writes probes for each journey, and SDO judges them
  against the healthy application and soaks them in the installed controller.
- **Executable playbook memory.** Responder-owned Go programs under
  `.sdo/playbooks/`, shared `.sdo/lib/` helpers and immutable `.sdo/corpus/`
  replay cases, validated by the same `validate.Check` the broker runs
  (`sdo-operator memory check` and `memory test`).
- **Closing turn.** After Recovered, the responder's own session gets one short
  closing turn to write or refine playbooks and to keep or remove leftover
  application edits; Go derives the decision, writes the corpus case and credits
  the playbook.
- **Automatic playbook stage.** A learned playbook whose Diagnose matches live
  and whose parameters all bind is applied without the agent;
  `response.after_playbook` decides what happens if recovery does not hold.
- **Request-metrics incidents.** Failing real user traffic on an operation or
  route can open an incident, with failing request samples from access logs.
- **Incident notifications** for the people on call, through a webhook and
  Kubernetes Events.
- **Run evidence sink**: an opt-in sidecar that mirrors allowlisted runtime
  evidence and broker ledgers into a runner-owned volume.
- **fuzzops benchmark adapter** (`benchmarks/fuzzops/`): SDO operates a fuzzops
  app pack while fuzzops injects faults and grades, with per-fault timing and
  repair-time metrics, plus shared benchmark lanes (`benchmarks/lanes/`).
- Typed operator configuration (`settings.Config`) resolved from defaults,
  `--config` files and `SDO_<SECTION>_<KEY>` environment variables, documented in
  [docs/config.md](docs/config.md).
- Incremental, parallel image builds through one long-lived BuildKit daemon per
  install.

### Changed

- **Native Go commit broker.** Artifact ownership, validated commits and outcome
  storage (`.sdo/outcomes/<sha256(incident_id)>.json`) live in Go under
  `sdo/operator/`; no Python broker remains on the production path. Python
  implements the registered agent workers behind versioned protobuf task/result
  contracts.
- **Incident model.** An incident opens only on a failing user test, failing real
  user traffic, or a Kubernetes failure condition that outlived Kubernetes' own
  self-healing; other findings are clues. User tests that start failing within
  the alert-join window join the open incident. Recovered means the whole alert
  set cleared and stayed clear for the stability window after SDO's last known
  write settled.
- **Responder source repairs** are committed in the responder's isolated
  checkout, deployed and verified by Go after the closure is acknowledged, and
  only then accepted.
- Operational memory now holds six artifact classes, adding `.sdo/deployment/`
  (an optional `plan.yaml` override) alongside goal, architecture, playbooks,
  diagnostics and outcomes. Repositories on older schemas are migrated by
  startup Upkeep or `sdo-operator memory migrate`.
- The health judge is now called the detection designer; it owns the health
  detectors and the application-map region of `arch.md`.

### Removed

- The Python commit broker and the controller's upstream follower; a branch head
  SDO did not write is deployed and verified like any new source.

## [0.1.0]

- Initial research prototype: source deployment, Go health detectors, a
  Kubernetes controller and a coding-agent incident responder with
  repository-backed operational memory, evaluated on SREGym.
