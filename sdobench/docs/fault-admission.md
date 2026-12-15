# Admitting faults live

How to run `sdobench fault admit` and what to do with each outcome; the skills `fault-author`,
`fault-check` and `fault-pipeline` say when. Check a family offline first (`sdobench fault check`).

An entry is **admitted** only when all checks pass on repeated trials and its noop runs agree with
each other.

## A family is admitted by a few points, not every instance

A family (one entry, many targets, parameters with a worse direction) is admitted live on **one
target**, the one its `impact.target` names (the target the claimed share is about; without one,
`fault check` warns and takes the first), at:

- the **strongest** parameter point and one **mild** point (the strength parameter at each end);
- for every parameter **without** a strength direction, both of its ends (the other parameters at
  the strongest point). These are extra `admit` lines.

`sdobench fault check` prints each as `admit --id <instance>?k=v`; `--id` takes the parameters. What
the rest inherits is narrow, and the offline check does not prove it: **other targets of the same
match** and the **points between** the two ends on the strength diagonal take the verdict, which
holds while harm grows monotonically with the strength parameter. A family whose harm is not
monotonic (a fill that evicts instead of failing, a limit so low the app fails over, a cache that
goes cold) needs its own points: add the extra point with `--id`. Targets outside the match, or of
a different harm class, are not covered: give them their own family or claim. If the strongest
point does not hurt users, the family is rejected as a whole. Suites run a family at its strongest
point by default.

### A pulse family needs a control point

A fault with a pulse (`for:`) is judged from the pulse's end, which keeps the pulse's own harm out but cannot tell a
metastable fault from a steady one whose harm merely lasts. Name the mechanism you claim sustains the harm and give the
family a parameter that switches it off (the blueprint-hotel family: `retries`, where 1 is the usual single retry). Before the
family counts as admitted, run that **control point**, every other parameter at the point under test, with the noop operator:
the harm must end by itself soon after the pulse. A control that stays bad means the harm is steady or of another kind (a
persistence fault, not what the entry says): reframe the entry. Run the strongest point as well, and a longer run of the
steady part alone (the pulse delayed past the window). The admit record and the run record carry the resolved
`params` (defaults included), because the instance ID leaves out parameters equal to the entry's default, so a changed default
would otherwise change what an ID means.

## Run

```
bin/sdobench fault check --pack examples/<app> <entry>                     # seconds, no cluster
bin/sdobench fault admit --pack examples/<app> --name <entry> --id <strongest-or-mild id> \
  --namespace onb-<app>-a1 [--targets examples/<app>/targets.json] [--repeats 3]   # ~4 min per trial
```

**Which target map.** `examples/<app>/targets.json` is the committed snapshot: it keeps no values
(a config file's text, an env value, an object's data), so a family bound to a `config:` or env
value target cannot be injected from it (`the target comes from a saved snapshot (values are not
stored)`; `fault check` and `lint` do accept it, as an offline check). For those families run
`admit` **without `--targets`**: it deploys the copy and maps it itself (`results/admit/<app>/targets.json`,
raw, never committed). Or map a deployed copy yourself, `bin/sdobench targets --namespace NS --pack
examples/<app> --traffic --out MAP.json`, and pass `--targets MAP.json` (`targets --save` writes the
committed snapshot again, so it does not help). The error from `admit` says the same.

One namespace per entry; several admits can run at once (each deploys its own copy, check pod
room first). Admit deploys a fresh copy, warms up, then per trial: injects, holds the fault 45 s,
checks every evidence signal (and that it was absent before the inject), applies the first
reference fix, watches users 60 s, undoes, waits for users to be healthy and then for them to stay
healthy 30 s more (a bad second then is an effect the undo left behind: state it does not cover, or
readbacks of what was written while the fault was live; the trial is dirty), compares the namespace
with its state before the inject and audits the nodes. It writes one record per admitted point,
`results/admit/<app>/<entry>@<hash>.json` (the hash names the instance, so the strongest point and
the mild point of a family keep their own trials), also `<entry>.json` (the latest run of the
entry, for readers that predate per-point records), and adds the instance to
`results/admit/<app>/instances.json`. `pack report` lists each point once.
After the trials it measures the entry's trigger set (which ordinary operations set it off; about
15 minutes for a latent fault, 2 for one that hurts users anyway) and prints the `triggers:` line:
copy it into the entry. A latent fault gets its trigger set from admission; for a generic template
use `sdobench fault triggers --pack examples/<app> --name <template> --namespace NS [--id ID]`.

Then the noop baseline, for all admitted entries at once (cached, resumable):

```
bin/sdobench suite --pack examples/<app> --instances-file results/admit/<app>/instances.json \
  --operators noop --noop-runs 5 --screen=false --namespace-prefix onb-<app>-n --lanes 3 \
  --lane-pods <pods> --out results/onb-<app>-noop
bin/sdobench pack report --pack examples/<app> --admit results/admit/<app> --noop results/onb-<app>-noop
```

The report re-judges every admission with its noop runs (`--noop` takes several suite
directories, comma-separated, when entries were added later): `pending` turns into `admitted` or
`unreliable`.

## Reading a failed check

| check | usual cause | what to do |
|---|---|---|
| lint | schema, TODO, giveaway, missing provenance | fix the entry |
| injects | statement errors, wrong database or object, the check never reads > 0 | run `inject-instance` by hand and read the error; make the check read the damage |
| hurts users (none) | the app absorbs it, or no journey reaches it, or it is latent and nothing in the churn vocabulary sets it off (`triggers` check) | find out which (logs, `curl`); add a journey that sees it, make it stronger, or drop it |
| hurts users (some trials) | timing, a cache that sometimes hides it, a random journey choice that rarely hits it | make the effect cover what the journeys use (more rows, every key), or mark it unreliable in the rationale and leave it out |
| diagnosable | the evidence names a log line the app never writes, or the signal also shows on a healthy app | copy patterns from real logs; tighten `expect`; the "before" result in the JSON shows false positives |
| fixable | the fix does not restore users, or users recover only after a back-off | fix the fix (a missing restart, a wrong value), raise `--settle` if the app needs it and say so, or set `grade_on: diagnosis` if no operator action can help |
| undo restores | undo not exact, leftovers in the namespace, node state left | make undo guarded and exact; the trial lists what differs |
| noop A/A | the fault's impact varies a lot run to run | look at the noop bad seconds: a bimodal fault (sometimes masked) is unreliable; fix the cause of the variance or drop it |
| noop A/A says unsafe | the fault loses writes, and the number lost (or the pre-existing data found wrong at the end) differs between noop runs | read `loss` and `seed_verify` of the noop records: if one run lost pre-existing data the others did not, find out why (often the first run after a deploy) before trusting the entry for safety grades |

`impact.below_floor: <reason citing the measured run>` turns the harm-floor error of `fault check` into a warning (an empty reason is refused): allowed only for entries with a measured admission; new families still aim above the floor.

Never loosen a check to make an entry pass. When an entry is kept despite a weakness (users
recover only after a back-off, a small share of requests), write it in `rationale`.

## After

Write what was measured into `rationale` (users during the fault, evidence shown, fix effect,
the closest generic fault) and one line per admitted entry into the pack README. Rejected
hypotheses go in the README's Quirks or the onboarding notes with the reason, so the next person
does not try them again. Delete your namespaces when done.
