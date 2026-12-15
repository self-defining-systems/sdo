---
name: onboard-app
description: Onboard a new Kubernetes application into SDOBench end to end - pin and deploy it as an app pack, write its user journeys, screen the built-in generic faults against it, then find, write and admit app-specific faults. Use when adding an app under examples/, when asked to "onboard", "add an app", "make a pack", or to extend an existing pack's journeys.
---

# Onboard an app

The commands do the repeated work; this skill is about the choices they cannot make. Run
everything from the repository root after `make build`. Formats: `docs/app-packs.md` (pack and
journeys), `docs/templates.md` (fault entries).

## 0. Ground rules

- **Pin, don't vendor.** Name the upstream repository, the commit or tag, and the license in
  `README.md` and `NOTICE`. Use public images by tag, and read each service's source at the tag
  of its image (shallow clone into `$SDOBENCH_CACHE`; see `examples/hotel-reservation/images.sh`
  for a build that needs it). Manifests you write are original to the pack; do not copy upstream
  manifests in.
- **Your own namespaces only.** On a shared cluster use a prefix such as `onb-<app>`, check room
  first (`sdobench pod-room`; a kind node holds 110 pods unless raised) and delete what you made
  (`sdobench app down`, or the suite does it unless `--keep-lanes`).
- Never name public ops benchmarks in code, docs or commits.

## 1. Scaffold

```
bin/sdobench pack init examples/<app> --entry-service <svc> --entry-port <port> \
  --images img:tag,... --upstream <url> --commit <rev> --license <spdx>
```

It writes `app.yaml`, `up.sh`, `down.sh`, `images.sh`, `journeys.yaml`, `README.md`, `NOTICE`
and empty `manifests/`, `faults/`. Every `TODO(...)` is something only you can fill;
`sdobench pack check` lists the ones left.

## 2. Manifests and readiness (judgment)

- Start from the upstream deployment, keep only what users need. Drop monitoring, tracing and
  load generators; the harness brings its own traffic.
- No `namespace:` and no fixed `nodePort:` (parallel lanes would collide). The entry Service is
  `type: NodePort`. Name files so stores come before the services that use them.
- Keep requests small (a lane is one copy of the app, several run at once) and keep the upstream
  probes: fault faithfulness depends on them (a liveness probe turns a hang into a restart).
- Pin the store images too (an untagged `mongo` is a different database every month; old drivers
  need old servers).
- Services that start slowly (JVMs) need a readiness probe, or `up.sh` returns before they serve
  and the first runs fail their warm-up. CPU limits from upstream demos can make a cold start take
  minutes; drop them and say so in the README.
- When a setting lives in the image's command (a flag, not an env value), writing the command out
  in the manifest makes it a visible, rollable setting of the workload, as a team tuning it would
  have it.
- `READY_PATH` in `up.sh`: a request that crosses every dependency and needs the seed data. An
  app whose pods are Ready but whose catalog is empty is not up.

## 3. Journeys (judgment)

Journeys are the only thing SDOBench sees of users; a fault no journey touches is masked.

- **Cover each user-facing path once**: the main read (browse, search), something that needs a
  session (login, cart), and the main write (order, post, booking). Weight by how often real users
  do it; reads dominate.
- **At least one write with a readback by ID.** The readback is what turns silent data loss or
  corruption into a wrong answer. Check a field that the write set (`body_contains` with a value
  you generated, `{{uuid}}`), not just a 200.
- **Never read back a bounded view** (newest N, first page) without `within`: later writes push the
  item out and you report losses that are not there (`docs/app-packs.md`, social-network pack).
- **Expect exactly what a healthy app answers**: list each status you accept; a known-broken
  endpoint stays out (put it in Quirks instead).
- **Seed checks** (`seed_checks`) for data that exists before traffic (catalog items, users):
  they catch a fault or an operator that destroys old data.
- **Sessions in cookies**: capture them with `cookie:NAME` and send them back in a `Cookie`
  header (in `login.header`, or per request). A write that needs its own session (a cart) can
  capture the cookie of its own answer and read back with it. If the app answers a lost session
  with something other than 401/403, list that status in `login.relogin_on` (sock-shop pack).
- **Keep writes from piling onto shared state** that changes later answers (a cart that grows
  until payment declines): reset it in `setup`, which runs again before every run.
- **Load**: 10-20 req/s is the norm. The healthy app must show zero failed, wrong or slow
  requests for minutes; if it does not, lower the rate or fix the journey before going on.

## 4. Check the pack

```
bin/sdobench pack check --pack examples/<app>                                # static
bin/sdobench pack check --pack examples/<app> --live --namespace onb-<app>1  # up, traffic, up again, traffic, down
```

Live check: a cold up, clean traffic with every write read back, a second `up` that changes
nothing (otherwise lanes are never reused) and the pod count to pass as `--lane-pods`. Write the
times and pod count into the README.

## 5. Map the app and screen the generic faults

```
bin/sdobench app up --pack examples/<app> --namespace onb-<app>1
bin/sdobench targets --pack examples/<app> --namespace onb-<app>1 --traffic --out results/onb/<app>-targets.json
bin/sdobench instances --targets results/onb/<app>-targets.json --pack examples/<app> --per-template 1 \
  --out results/onb/<app>-screen-instances.json
bin/sdobench suite --pack examples/<app> --instances-file results/onb/<app>-screen-instances.json --screen-only \
  --namespace-prefix onb-<app>s --lanes 4 --lane-pods <pods> --window 90s --tail 30s --out results/onb/<app>-screen
bin/sdobench pack report --pack examples/<app> --screen results/onb-<app>-screen
```

All templates times all targets is hundreds of instances for a dozen services (506 for
sock-shop); `--per-template 1` screens one instance of each template first (about 50, 30-40 min
on 4 lanes), and you widen later where it matters.

Save the component map for the catalog viewer from this same copy, while traffic runs (once per app
version; the safe attributes only, nothing with a value in it):

```
bin/sdobench targets --pack examples/<app> --namespace onb-<app>1 --traffic --sample 40s --save
```

It writes `examples/<app>/targets.json` (commit it; `docs/app-packs.md`, "Saved component map"). The
raw `--out` map above can hold config values and stays in `results/`. Check the result with
`make view`: the app's page should show its graph.

Read the target summary before screening: every store should show its protocol (an
unclassified dependency, `kind=tcp`, means its store faults will not match), every
service-to-service call should show as a link. Links of a client that opens a short connection
per call (Node.js `request`) are mostly missed by the connection sampling; note them in the
README rather than chase them.

Read the screen like a map of the app, not a score:
- **impact**: users see it at full strength; these are the generic faults worth running operators on.
- **masked**: the app absorbs it (a cache in front, a retry, a component users never reach).
  Masked faults on a store are the first hint for app-specific faults (what is the cache hiding?).
- **invalid**: the inject failed. That is a harness or pack problem: read the error, fix it or
  note it in the README (an action that needs something the app lacks).

## 6. App-specific faults

Follow `fault-pipeline` (`fault-author`, `fault-check`, then live admission) to write and admit them.
Aim for at least five admitted entries across different components and layers. A latent fault
gets its trigger set from admission (`fault admit` prints the `triggers:` line to copy into the
entry); runs fire background churn, so a latent fault that churn sets off hurts users in runs too.

## 7. Finish

```
bin/sdobench pack report --pack examples/<app> --screen results/onb-<app>-screen \
  --admit results/admit/<app> --noop results/onb-<app>-noop --out /tmp/<app>-onboarding.md
```

Confirm `examples/<app>/targets.json` is committed and the app's page in `make view` shows its graph
and its admitted faults. Copy the summary into the pack README (generic screening, one line per admitted fault), add the
pack to `examples/README.md`, run `go test ./...` (it lints every pack's entries), and delete
your namespaces.
