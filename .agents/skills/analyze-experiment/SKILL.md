---
name: analyze-experiment
description: Analyze SDO and SREGym experiment runs using lifecycle provenance, operational-memory outcomes, broker/controller evidence, strict production receipts, benchmark result CSVs, and agent-specific trajectories when present. Use when asked to review or compare experiment runs, explain deployment or incident behavior, find detours, assess controller/responder evidence, or invoke /analyze-experiment.
---

# Analyze experiment

Analyze a run from durable evidence outward. Do not assume that a process exit code, agent log, or benchmark score proves the production lifecycle completed.

## Locate evidence

SREGym runs normally live under `third_party/sregym/logs/`:

- single run: `<timestamp>_<agent>/`
- pipeline: `<timestamp>_pipeline_<name>/stage_<index>_<name>/`
- per problem: `problem_runs/<problem-id>/`

Resolved `experiment_config.toml`, `tasklist.yml`, `pipeline_config.toml`, and `pipeline_state.json` establish configuration and stage state. Per-problem result CSVs, `agent/` artifacts, benchmark logs, `application_workspace/`, and pipeline lifecycle seeds provide run evidence.

For SDO adapter runs, prioritize:

1. `agent/sdo_production_receipt_strict.json`;
2. the application workspace's `.sdo/outcomes/` documents and `.sdo/lifecycle-provenance.yaml`;
3. broker incident ledgers in the Git common directory when preserved;
4. controller/responder Kubernetes logs or copied logs;
5. benchmark result CSVs and harness logs.

Agent-specific trajectories may exist for generic CLI benchmark agents. Treat them as explanatory evidence, not the authoritative SDO record.

## Workflow

1. Read the resolved configuration and pipeline state.
2. Inventory every problem run and its result CSV before selecting deep dives.
3. For an SDO run, validate the strict receipt shape and correlate its incident and commits with lifecycle provenance, outcomes, and broker evidence.
4. Reconstruct the timeline: lifecycle bootstrap or reuse, detector firing, batching, dispatch, proposal, independent verification, outcome, reflection, rollout, acknowledgement, and cleanup.
5. Compare agent logs or trajectories with authoritative state. Flag contradictions instead of choosing the more favorable source.
6. Identify failed invariants, detours, repeated hypotheses, stale memory, uncorrelated commits, or missing evidence. Rule out eval confounds before attributing a result to SDO (see the eval rule in [run-experiment](../run-experiment/SKILL.md#rules)).
7. Report configuration, evidence paths, findings, and confidence. Separate production-lifecycle completion from benchmark diagnosis/mitigation scores.

When multiple runs are in scope and subagents are available, assign one run or one evidence layer per subagent, then reconcile incident IDs, commits, timestamps, and classifications centrally.

## Report structure

1. **Result** — what is proven, not merely claimed.
2. **Configuration** — resolved agent, model, problem set, stage, workspace mode, and relevant flags.
3. **Evidence chain** — receipt, provenance, controller/broker state, outcomes, and benchmark results.
4. **Timeline** — lifecycle and incident events in order.
5. **Detours or failures** — root causes and wasted work with source paths.
6. **Comparison** — normalized metrics and behavior differences when multiple runs are requested.
7. **Recommendations** — concrete changes or follow-up experiments.

At evidence discovery, read [evidence hierarchy and provenance](references/trajectory-schema.md); for a run with an evidence sink (trajectories outside the cluster), read [evidence sink](references/evidence-sink.md).
Before judging mitigation or learning, read [outcomes and program evidence](references/outcome-records.md).
For synthetic latency, timeout counts and effective scenario SLOs, read [traffic health evidence](references/traffic-health.md).
When Pods are Ready but creation or admission fails, read [admission health evidence](references/admission-health.md).
For offline fake-cluster checks, simulated effects and false positives, read [offline closed-loop reports](references/offline-closed-loop.md).
For menu selections, round reports and recovery receipts, read [mitigation menu receipts](references/mitigation-menu.md).
For first-mutation capture and evidence-gap semantics, read [capture boundaries](references/capture-boundaries.md).
For acceptance, ownership and restart analysis, read [native broker and memory](references/native-broker.md).
For why onboarding or an advance was accepted, corrected or held (items O1-O6, causes, owners, the `sdo-operability` ConfigMap, `SDO-Operability` trailer), read [operability report evidence](references/operability-report.md).
For traffic settling between recovery proof and broker closure, read [closure recovery observations](references/closure-recovery.md).
For sdobench-bench experiments (SDO hooks, run layout, first try and repeats, false alarms) and the SDO table, read [sdobench-bench results](references/sdobench-bench.md).
For incident deadlines and restart recovery, read [native incident recovery](references/native-incident-recovery.md).
For per-cause learning, reflection skips and retired incidents, read [native reflection](references/native-reflection.md); for cleared lifecycle effects and repair-encoding counts, read [reflection settlement](references/reflection-settlement.md).
For setup costs and interrupted responder accounting, read [phase-bound usage evidence](references/setup-usage.md).
Before pricing Claude responder/reflection phases, read [Claude cost completeness](references/claude-cost.md).
Before validating benchmark verdicts or costs, read [receipts and benchmark results](references/benchmark-results.md).
Before attributing throttled rows to SDO, read [provider capacity evidence](references/provider-capacity.md).
For fastloop timing, trust and learned findings, read [fastloop results](references/fastloop-results.md) and [restartable lane/conversion receipts](references/fastloop-sequences.md).
For injection identity, grade checkpoints and per-fault timings, read [fault tracking evidence](references/fault-tracking.md).
For scripted repair gates, read [scripted rehearsal evidence](references/scripted-rehearsals.md).
For persistent lane preparation and restart bind repair, read [warm-lane evidence](references/warm-lane.md).
Before judging mixed-app slot validity or recovery, read [slot cleanup evidence](references/slot-cleanup.md).
For fresh-memory installs and legacy onboarding references, read [fresh memory control state](references/fresh-memory.md).
Before reconstructing a timeline, read [telemetry and trajectories](references/telemetry.md).
For missing recordings and offline replay, read [checkpoint recording evidence](references/checkpoint-recording.md).
For replay-on/off measurements, read [replay run policy](references/replay-policy.md).
For repeat-only ablations, read [variant projections](references/ablation-variants.md) and [frozen memory](references/frozen-memory.md).
For oversized responder outputs, default stdout budgets and offline size audits, read [tool output audits](references/tool-output-audit.md).
For where a Claude Code session's wall time went (model vs tool categories vs waiting on subagents; stream-json or session JSONL with subagent sidechains), run `uv run python -m benchmarks.sregym.analysis.agent_wall_time <transcript|dir> [--categories rules.json]`; categories are ordered command regexes, and polls of a check's output file count toward that check.

For a batch of cells run `uv run python -m benchmarks.sregym.analysis <wall-time|learning-economics|sweep|detection|onboarding|all> <cell dirs or scorecard dirs> [--manifest m.json --pool dir] [--out dir]`: `learning-economics` gives per fault the first try's responder and closing-turn cost and time, each repeat's page-to-applied and page-to-recovered, break-even recurrences and median repeat/first ratios; `sweep` gives the per-kind table; `detection` gives inject, harm onset, page and operation-naming alert times with a miss class (detection, response, harness, not-run); `wall-time` reads a cell's agent transcripts; `phases` gives per cell the marks inject, harm onset, page, start, first action, first change, users recovered, closed and where the agent's span went (model, tools by category, waiting; main and subagents), for vanilla cells too with start and first change derived from the trajectory and flagged; `onboarding` summarizes scorecards with wall time; `all` is the end-of-batch hook that writes every applicable report as markdown and JSON.
When classifying behavior, read [common failures](references/failure-patterns.md); for latent drift or toy lanes,
also read [drift and toy failures](references/drift-failures.md).

For offline worker replay use `fastloop replay --run-dir <results/run> --incident N --stage responder|reflection|broker`: agent scripts are the only execution path, with no live fallback. Prompts, rollouts, tool calls and outcomes remain readable analysis evidence. See [the testing guide](../../../docs/testing-guide.md).

For automatic repair gate changes, defaults, match selection and historical receipt provenance, read [automatic repair evidence](references/automatic-repair.md).

For fastloop capability, infrastructure, ordered dispatch and image-delivery interpretation, read [dispatch evidence](references/fastloop-dispatch.md).

For ordered stage reports and pending rollout handoffs, read [ordered response stages](references/response-stages.md).

- Remote offline catch-up and derived-index conflicts: [shared memory synchronization](references/shared-memory-sync.md).

For pre-injection failures, setup usage and allocated-field restoration grades, read [setup accounting](references/setup-accounting.md).
