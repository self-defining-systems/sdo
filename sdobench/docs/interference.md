# Grading on a shared host

The host a suite runs on is often shared with other work (a CI server, other suites). Its load
changes for reasons that have nothing to do with the run: rollouts, pod restarts and undos take
seconds at one hour and minutes at the next, and the bad seconds users see change with them.
Interference is itself a kind of operational fuzz, but a grade must not flip because of it. This
page says how SDOBench measures interference on every run, cancels it with a concurrent control,
refuses to grade runs it cannot cancel, and stretches its own waits on a slow host.

## What every run records (`Record.Interference`)

A sampler reads, every 5 s from the start of the run to the end of the tail:

| signal | how | judged |
|---|---|---|
| probe ms | a fixed piece of CPU work (hashing 4 MiB) timed in the SDOBench process on a locked OS thread | no (two-valued by core) |
| api ms | `kubectl get --raw /readyz` round trip | yes |
| kubelet ms | a kubelet's `/healthz` through the API server proxy (nodes in turn) | yes |
| node cpu / mem / io psi | PSI "some avg10" of the kind node containers' own cgroups (highest node) | cpu yes |
| host cpu / mem / io psi | `/proc/pressure/*` | no |
| load per cpu, busy %, steal % | `/proc/loadavg`, `/proc/stat` | no |

SDOBench runs next to its cluster (locally or as a worker on the remote host), so `/proc` and the
nodes' cgroups are read directly. Each signal is summarized (n, mean, p50, p90, max) for the span
before the inject (reset and warm-up), the window, the tail, and the **measured** span (inject to
the end of the tail, whose bad seconds are graded). At the end of the run the scheduling latency
(created to scheduled) and start latency (scheduled to first container running) of the pods
created during the run are added (`pods`). `sdobench load --cluster C` prints the same samples live.

Host-wide PSI and load are recorded but not judged: on a 224-core shared host they move with work
that never touches the cluster (host CPU PSI "some" sat at 30-65% with the host 20% busy, and fell
while a stressor took 89 cores). The judged signals are those a slow cluster shows directly.

## Interfered runs

A run is **interfered** when one judged signal over its measured span is above both

- its host's **fence**: the upper quartile of that signal over the host's valid baseline noop runs
  plus `Rules.InterferenceFence` (3) interquartile ranges (Tukey's "far out" fence; never closer to
  the upper quartile than the signal's resolution: 1 ms, 10 ms, 1% PSI), and
- every other baseline run of its own fault (a fault that loads the host itself, such as a load
  surge, raises its own limit).

The fences are derived from the recorded baselines, not set by hand; a host needs 8 baseline runs
with readings before anything is judged. The report's "Interference" section lists the fences, the
load each kind of run saw and every interfered run with the signal that tripped.

What happens to an interfered run:

- **in the suite** (`--interference-reruns 1`): it is run again at the end of the queue (the host
  may be quieter then); the thrown-away attempt goes to `retried.jsonl`; the last attempt is kept,
  marked `interfered`, with `interference_reruns`;
- **in grading**: an interfered noop run leaves the baseline and the noise band (and the A/A check);
  an interfered operator run is graded only against its concurrent control (below) and is left out
  otherwise. A pair whose runs were all left out is **inconclusive (host interference)**. A run is
  never graded silently against baselines it is not comparable with.

## Paired runs (`--control auto|paired|off`, default auto)

With pairing, each operator run starts together with a noop **control** run of the same fault on a
local lane of another kind cluster of the same host. Both lanes set up independently (reset or
reuse, warm-up, warm-up run), then meet at a rendezvous and inject at the same moment (`timing.pair_wait`
is the wait). A CI job that slows the host slows both. The control's record has `kind: control` and
the operator run's `pair_id`; it is not a baseline (not cached, not in the noise band).

Grading uses a control in one of two ways:

- **the host did not interfere** with the control: it is one more noop run of its fault, measured
  beside an operator run, and joins the baseline (mean and spread). The operator run is compared with
  that baseline as before. A single control is a noisier reference than five or more baseline runs: in
  the first validation run, comparing every paired run with its own control graded an idle operator
  "tolerated" once, because one control of a fault with 0..13 baseline bad seconds had 55;
- **the operator run was interfered with** and its control saw the same host (on every judged
  signal both runs are above the fence, or both at or below it): the run is compared with its
  control instead of the baseline ("paired" in the grade column). The margin is unchanged,
  max(25 s, 25% of the reference, the baseline noop spread): the control removes the shift the host
  causes, not the fault's own variation, which the baseline still measures. A difference from the
  control stands only when the baseline points the same way (both say better, or both worse);
  otherwise the grade is "inconclusive (host interference)": one interfered run against another
  can differ by more than the margin by chance (a shop noop control had 207 bad seconds, its idle
  twin 148, the baseline 102..126). With no matching control the run is left out (above).

- `auto` pairs when the local lanes span at least two clusters. One cluster cannot pair (two runs of
  one fault never overlap on a cluster), and neither can remote lanes (the rendezvous is in the suite
  process). Faults that share a host resource (disk throttle, load surge, node helper) are not paired:
  two of them at once would change the fault.
- **Cost**: about one extra noop run per operator run, running at the same time, so operator runs
  need twice the lanes; an operator job waits for a free lane on another cluster, and both runs of a
  pair occupy their fault on both clusters, so a fault's operator runs run one pair at a time.
  Noop runs are cheaper than operator runs (no durability probe), and the baselines stay cached.
- **Benefit**: grades stay put when the host's load changes between the baseline runs and the
  operator runs, which the noise band cannot absorb (it widens only by the fault's own spread).
- `off` grades against cached baselines plus the noise band, and leaves interfered runs out.

The `noop-twin` operator does nothing and is graded as an operator: an A/A check through pairing,
the interference rule and the margin.

## Waits scale with host speed (`--time-scale`, default on)

The suite passes each run the host's reference load (`LoadRefOf`: the upper quartile, over its
baseline runs, of the API round trip's p50 before the inject; the upper quartile so the baselines'
ordinary spread stretches nothing). A run reads its own API p50 over the 60 s before its inject; the
ratio, bounded to 1..3 (`MaxTimeScale`), is its slowdown (the CPU probe is not used: on a large
host it is two-valued, ~11 or ~36 ms by core). Until the inject the factor is live (the warm-up's
waits use it); from the inject on it is fixed, and the run stretches by it:
the early-stop periods (min window, settle, stuck), the tail's clean period, the warm-up's extra
wait, the warm-up run's recovery wait, the settle wait for a re-apply, the inject and cleanup
timeouts, and the rollout waits of actions and of the durability probe (`Env.RolloutTimeout`); pack
scripts get it as `SDOBENCH_TIME_SCALE`. The full window and the tail's length, the yardsticks of
grading, are not stretched. The factor used is `interference.time_scale`. With no baseline readings
yet, the factor is 1.

## Measured (Nov 2026, shared 224-core CI host)

Eight faults (shop: bad build with a connection leak, wrong DB timeout, wrong liveness probe;
social: wrong image, 300 ms delay to post storage, wrong target port; hotel: wrong liveness probe,
frozen frontend process), operators `noop-twin` (A/A through the operator path), `rollback` and, on
the shop, `fix-by-edit`; 2 repeats, 5 cached noop runs per fault, two kind clusters of 1+3 nodes,
4 lanes per app, `--control paired`. Condition A ran under the host's ordinary CI load; condition B
ran the same suites against A's cached baselines while a stressor (89 of 224 CPUs as spinners and
memory streamers, two fsync disk writers, its own container cgroup) ran beside them.

| | A (CI load) | B (CI load + stressor) |
|---|---|---|
| wall clock | 61 min | 76 min (incl. one restart) |
| operator runs valid | 38 | 38 |
| control runs valid | 40 | 51 |
| operator runs interfered (kept) | 1 | 12 |
| control runs interfered | 5 | 18 |
| attempts thrown away and run again | 4 | 12 |
| API p50 over operator runs, median (max) | 82 ms (116) | 94-113 ms (335) |

What tripped in A was the kind nodes' CPU pressure of one cluster (up to 80% while other lanes
deployed on it); in B it was the API server and kubelet round trips (up to 3.5x the baselines' upper
quartile). One B control showed what interference does to a grade: a shop liveness-probe noop
control under 210 ms API latency had 252 bad seconds against a baseline of 102..126.

Grade stability, A against B, operator cells (19):

| grading | cells whose grade changed | of which "claims a difference" in one and not the other |
|---|---|---|
| before (cached baseline and noise band only: `sdobench report compare --plain`) | 4 | 4 (three idle `noop-twin` cells and one rollback graded net-harmful under the stressor) |
| interference rule + controls | 3 | 0 (shop wrong DB timeout moved between "inconclusive (noisy fault)" and "no difference": quiet controls joined its baseline) |

The A/A leave-one-out check over the baselines (condition A, 40 runs): 34 no difference, 4
inconclusive, 2 tolerated (the "recovered in the window while no other noop run did" rule, on two
faults whose noop runs sometimes recover; not interference). Every `noop-twin` cell, in both
conditions, was no difference or inconclusive under the new rules.

Limits seen: a pair matches only when both runs are on the same side of every fence, so a run just
above a fence with a control just below it is thrown away and run again (several of B's reruns);
the CPU probe was two-valued (~11 or ~15 ms by core) and tripped falsely until it was taken out of
the judged signals; the time scale stayed at 1.0-1.4 in B (the API latency before most injects was
near the baselines'), so the stretching rarely mattered here.
