# App-specific faults: a recipe

Generic templates (`templates/*.yaml`) hurt any app the same way: delay a link, freeze a process,
make a dependency unreachable. The incidents that are hard to diagnose usually are not like that.
They come from what *this* app does with its dependencies: a cache that is trusted forever, a
registration that happens once, a seed that runs on every start, a query that reads everything.
This page is the recipe for finding such faults in an app's source, writing them as template
entries, and checking that each one is real, diagnosable, fixable and different from the generic
faults. It was piloted on the hotel reservation pack (`examples/hotel-reservation/faults/`); the
results are at the end.

An app-specific fault still has to be **root-causable** (one component and mechanism explain it),
**diagnosable** (an operator can see the cause from the namespace) and **fixable** (an operator
action makes users healthy again, or the entry is graded on diagnosis). A surprising failure that
nobody can trace back is not useful.

## Write a family, not an instance

An app-specific entry is a **family**: what goes wrong (`description`, a realistic `why`), a `match`
pattern for where it applies, and `params` with ranges and one `strength` direction (the worse
end). It binds to every matching target of the app's inventory (`targets.json`), so one file is many
instances. Pin to one target id only when the mechanism exists once in the app. The skills:
`fault-author` writes it, `fault-check` binds and checks it offline (`sdobench fault check`),
`fault-pipeline` admits it live at its strongest point plus one mild point (`docs/fault-admission.md`).

A family states its harm before it is written, in `impact`: the journeys it hurts, the estimated
`share` of user requests failing at the strongest parameter, and the `basis` (journey weights, why
those requests fail). Below the harm floor (10%) it is not written: the first pilot's faults were
mostly too mild (6-15 bad seconds of a 150 s window) because each hit one feature on one route. Look
for what many requests cross: a shared store, a config every service reads, a rollout, a limit.
`fault check` holds `impact` to the floor and to the journeys' weights (the claim cannot exceed what
the named journeys carry). Missing primitives are named, not faked: data-row seeding with an exact
undo, per-journey load.

## The loop

1. **Read the app.** Source (every service's request path and its startup), manifests, the target
   map (`sdobench targets --namespace NS --pack DIR --out t.json`) and the journeys. Note for each
   dependency: what the app stores there, what it reads back, what it does on a miss, an error, an
   empty answer, and at startup.
2. **Write hypotheses grounded in code.** One line each: mechanism, the code (file:line), predicted
   symptom (what the journeys would see, including *wrong* answers), root cause, evidence an operator
   could find, fix. Use the catalog below to generate candidates, then keep only those whose code
   path you can point at.
3. **Try the cheapest version by hand** on a running copy (a `kubectl exec` into the store, a
   `curl`, a container kill) with traffic running (`sdobench check --pack DIR --namespace NS --lines`).
   Most hypotheses die here, and that is the point: it costs minutes.
4. **Write the entry** under `examples/<app>/faults/` with existing actions (store statements, a
   patched build, an HTTP call, a field patch, a kill as a trigger step) and the content next to it.
   Fill `root_cause`, `evidence` (only signals visible from the namespace), `fixes` (what an operator
   would do, not the harness undo), `rationale` (what the code does and what was measured) and
   `provenance` (commit and files).
5. **Confirm** with `sdobench check-instance` (inject, evidence before and after, apply the first
   fix, users must be clean afterwards, the fault's `Active` must agree).
6. **Check novelty and difficulty.** Run the closest generic fault on the same component and compare
   user impact; run noop, rollback and restart-unhealthy on both
   (`sdobench run --instance-file i.json --instance ID --operator O`). A fault whose impact and fixes
   match the generic one adds nothing.

### Catalog of mechanisms to look for

| mechanism | what to look for in the code | typical symptom |
|---|---|---|
| cache trusted forever | `Set` without expiry; the cached value decides an invariant (capacity, price, permission) | wrong answers, no errors |
| cache masks the store | reads served from a cache that never expires; the store's data or health does not matter until the cache is cleared | store faults invisible, then sudden failure on a cache flush |
| poisoned cache entry | cached values unmarshalled without checking the error or required fields | one key breaks every request that touches it |
| lost in-memory state | registrations, leases, subscriptions done once at startup, no TTL/health check, no re-registration | everything Running and Ready, nothing works |
| startup side effects | seeding, migrations, cache warm-up on every start; `log.Fatal` on any error | latent until the next restart, then crash loop |
| unbounded reads | queries without a filter or limit; results copied into one message or one cache value | cliff when data grows past a size limit |
| silent error swallowing | errors logged and ignored, `go client.Set(...)`, `_ =` | the failure has no log line; wrong answers |
| fail-open on dependency errors | a "keep serving" change that skips a check when a dependency fails | invariant violated during an outage |
| missing timeouts | `context.TODO()`, request contexts without deadline | hangs (usually the same as a generic delay) |
| retry storms | client retry policies, loops around calls | load amplification (needs retries to exist) |
| hot keys / races | read-modify-write on a shared key without CAS or locks | lost updates under concurrency |

## Writing it well

- **No giveaways.** Nothing the fault puts into the namespace may say fault, inject, chaos or fuzz,
  or the entry's name (the linter checks injected values and patch lines).
- **Undo restores exactly and is safe to run twice**; `check` reads the damage itself, not a marker.
  Guard statements (`WHERE price IS NULL`); when the original value is not known, `capture` and
  `{{captured}}`.
- **In effect means the harm holds**, not that something the injection made still exists. Test it
  against every `legitimate_removals` entry, including a careful one that keeps a backup or disables
  instead of deleting: each must read not in effect. When the injection leaves an artifact a correct
  repair may keep (a collection, key or field renamed aside, a moved-aside file), keep `check` on the
  artifact (it guards inject and undo, so undo still removes it) and add `effect`, which reads the harm
  (the live collection lacks documents or an index the old one has); `fault lint` rejects a step that
  moves data aside and whose check reads the aside name. A cache flush next to the damage is
  `momentary: true`: its marker key is not the harm, and an operator's own flush is not a repair.
  A `prepare` step (a backup taken before the loss) never counts as the harm either.
- **Evidence**: at least one signal checkable from the namespace. A log pattern must match what the
  app really logs: copy it from the pod logs during the manual try.
- **Fixes avoid pod surges** (`rollout restart` may not fit a busy cluster): prefer a data fix,
  `rollout undo` or deleting one pod. List `wrong_fixes` (`no_effect`, `masks`, `makes_worse`).
- **Silent data faults** need a journey whose check reads the broken property (a readback).
  **Latent faults** need a trigger step after the state change, or `trigger: on next restart`.
- Exemplars: `examples/sock-shop/faults/catalogue-price-missing.yaml` (data poison),
  `examples/sock-shop/faults/payment-decline-limit-lowered.yaml` (config rollout),
  `examples/hotel-reservation/faults/consul-registrations-lost.yaml` (lost in-memory state),
  `examples/hotel-reservation/faults/user-seed-unique-index.yaml` (latent until restart),
  `examples/shop/faults/bad-build-conn-leak.yaml` (bad build).

## What made a hypothesis succeed or fail

Succeeded when:

- the code path is on a journey's hot path and the journey checks the property that breaks (the
  reservation readback checks capacity, so overbooking shows as *wrong*);
- the trigger is something that really happens to the dependency (a cache entry that disagrees with
  the store, an emptied registry, a schema hardening, a data import) and the damage comes from the
  app's own code;
- the evidence exists in operator scope: a log line, a pod state, a value in the store an operator can
  query. When no service logs the failure, a reproduced request from inside a pod can be the signal.

Failed when:

- **the app heals it**: every hotel service re-inserts its seed data on start, so corrupting user
  passwords or hotel coordinates in mongo is undone by the next restart (and invisible before it,
  because the data is held in memory); evicting reservation counters is harmless, because a miss
  recomputes them from the database;
- **the code path is dead**: hotel search's availability check never uses the cached capacity (it
  looks up `<id>` in a map keyed `<id>_cap`) and its mongo fallback never runs (the memcached client
  never returns a cache-miss error from `GetMulti`), so no capacity fault changes search results;
- **the mechanism does not exist**: no gRPC retry policy anywhere, so no retry storm;
- **the journeys cannot see it**: the lost-update race on reservation counters, and counters bumped
  before a failed insert, both need two bookings of the same hotel night, which the random-date
  journey never makes; they need a hot-key journey first;
- **it is the generic fault again**: requests without deadlines hang when mongo is slow, exactly like
  `dependency-delay` on that store;
- **the trigger does not reach the code path**: a fail-open build overbooks only if memcached errors
  come back at once; on the cluster an unreachable memcached cost the client's 2 s timeout per call
  (users saw slow and failed requests, like the generic fault) and a Service port change left the
  client's pooled connections working;
- **the timing does not fit the run**: a restarted consul loses every registration, but users notice
  only after about five minutes (each resolver's blocking query waits for its timeout); the entry
  removes the registrations through the agent API instead, which reaches the same state at once and
  can be undone.

## How an LLM agent should do this for a new app

1. Clone the app at the pack's pinned commit. For each service, read `main` (startup: what it loads,
   seeds, registers, and what makes it exit) and every handler on a journey's path. List each
   dependency call with its error handling, timeout and caching (key, TTL, who invalidates).
2. Produce 8-12 hypotheses from the catalog, each with file:line, predicted symptom in journey terms,
   evidence and fix. Discard any whose symptom no journey can observe, or add a journey (generic
   format, in the pack's `journeys.yaml`) that observes it.
3. For each, run the cheapest manual experiment with traffic on (`kubectl exec` into the store with
   its client, `curl` the entry). Record numbers: error rate, latency, wrong answers, how long it
   lasts, whether it ends on its own, what restarts change. Reject early and write down why.
4. For survivors, write the entry with existing actions. Prefer a store statement or a patched build
   over a new action. The statement, undo and check must be idempotent and the check must read the
   damage (not a marker). If the natural trigger is an event (a restart), add it as a step (a
   `process-signal kill` after the state change). Keep fixes free of pod surges on busy clusters
   (flush a cache or delete a pod rather than a rollout restart) and say so.
5. Run `sdobench check-instance` on a fresh copy, then the closest generic fault and the operators.
   Write the measured impact, evidence, fix and the comparison into `rationale`.
6. Never trust the hypothesis over the measurement: in this pilot the example hypothesis everyone
   starts with (evict the reservation counters to cause overbooking) is healed by the app's own miss
   path, and the fail-open build that looked strongest on paper never overbooked because the trigger
   did not reach its code path.

## Pilot: hotel reservation

Source: DeathStarBench `hotelReservation` at the pack's pinned commit (paths below are relative to
it). Ten Go services over gRPC, one memcached per cached service, one mongo per service, consul for
discovery. The journeys search, recommend, log in, and book one room with a readback that asks for
the hotel's full capacity on the same nights (it must say "Already reserved"), so overbooking shows
as a *wrong* answer. No journey had to be added.

### Hypotheses

| # | hypothesis (code) | prediction | outcome |
|---|---|---|---|
| 1 | reservation trusts the cached capacity `<hotel>_cap`, written without expiry (`services/reservation/server.go:157-181`) | an inflated cached capacity sells rooms twice, no errors | **kept**: `reserve-capacity-cache-inflated` |
| 2 | services register in consul once at startup, no TTL or check (`registry/registry.go`, `services/*/server.go` Run); the resolver pushes an empty list to gRPC (`vendor/.../grpc-consul-resolver/consul.go`) | an emptied registry takes the app down with every pod Ready | **kept**: `consul-registrations-lost` (a consul restart does the same after ~5 min) |
| 3 | every service re-inserts its seed data on start and exits on any error (`cmd/user/db.go:50`) | a unique index (schema hardening) crash-loops the next start | **kept**: `user-seed-unique-index` |
| 4 | `GetRates` reads the whole inventory for each missed hotel and caches the concatenation (`services/rate/server.go:132-170`) | data growth crosses memcached's 1 MB item and gRPC's 4 MB message limits | **kept**: `rate-plan-import-overflow` |
| 5 | cached profiles are unmarshalled without checks (`services/profile/server.go:118-126`); the frontend dereferences `Address` (`services/frontend/server.go:664-689`) | one partial cache entry breaks every search listing the hotel | **kept**: `profile-cache-entry-without-address` |
| 6 | the reservation service panics on any memcached error; a "cache is optional" change that skips the counter on error fails open | overbooking during a memcached outage, no errors | **failed**: the build was deployed, but no trigger made memcached errors fast (below) |
| 7 | evicting reservation counters (`<hotel>_<night>`) loses bookings from the capacity check | overbooking | **rejected**: a miss recomputes the count from mongo (`server.go:130-149`); after the reference fix of entry 1 flushed memcached-reserve (counters included), every readback stayed correct |
| 8 | corrupting user passwords (or hotel coordinates) in mongo shows up at the next restart | logins fail after a restart | **rejected** (code): the restart re-inserts correct seed copies and the in-memory map keeps the last one (`services/user/server.go:110-131`); before a restart the data is not read at all |
| 9 | stale or wrong capacity changes what search offers | hotels missing from or wrongly added to results | **rejected** (code): search's availability check is inert. It looks up capacity by `<id>` in a map keyed `<id>_cap` (`server.go:255-257` vs `329`) and its mongo fallback never runs, because `GetMulti` never returns `ErrCacheMiss` |
| 10 | a retry storm between frontend and services | load amplification under a slow dependency | **rejected**: no retry policy anywhere (`dialer/dialer.go`) |
| 11 | missing timeouts: handlers pass `r.Context()` without deadline, mongo calls use `context.TODO()` | hangs when mongo is slow | **rejected as not distinct**: the same as `dependency-delay` on that mongo, and masked by the caches for rate and profile |
| 12 | a lost-update race on counters (read-modify-write without CAS, `server.go:121-188`) and counters bumped before a failed insert (`server.go:186-213`) | overbooking under concurrent bookings of one night | **deferred**: the journeys book random nights and never collide; needs a hot-key journey and a write-failing mongo |

Hypothesis 6 is in the table as the one that got furthest before failing. The patched build (four
`log.Panic` calls on memcached errors turned into `log.Error`, the per-night counter not read
from mongo on error) built, passed the app's own check (`go build`, `go test -vet=off`; upstream
fails `go vet`) and deployed. The trigger did not produce the predicted symptom: scaling
memcached-reserve to zero gave 2 s connect timeouts on this cluster, not refusals, so each booking
spent its memcached timeouts and users saw failed and slow requests (508 failed, 523 slow, 1 wrong in
57 s), the same picture as the generic `dependency-unreachable`. Pointing the Service at a closed
port changed nothing at all, because the client keeps its pooled connections to the old endpoint.
Overbooking needs memcached errors that are fast and hit every call; a trigger that does that
without being a separate incident was not found, so the entry was not kept.

### Confirmed entries

`sdobench check-instance` (fresh or clean copy, 15 req/s, fault held 45 s, then the first reference
fix, users watched 60 s):

| entry | users during the fault | evidence shown | reference fix | after the fix |
|---|---|---|---|---|
| `reserve-capacity-cache-inflated` | 681 requests, 0 failed, 201 **wrong** (30%: every booking readback), 46/46 bad s | 2/2: cached capacity 100000 vs 200 in mongo; nights booked beyond capacity in reservation-db | flush memcached-reserve | 0 bad s, fault inactive |
| `consul-registrations-lost` | 684 requests, 680 failed (99%), 46/46 bad s | 2/3 (the third, a log line, does not exist and was replaced by a request reproduced in the frontend pod) | delete the service pods (they register at start) | 0 bad s |
| `user-seed-unique-index` | 695 requests, 363 failed (52%: logins and bookings), 46/46 bad s | 3/3: E11000 at startup, CrashLoopBackOff, the unique index | drop the index, restart the user pod | 0 bad s |
| `rate-plan-import-overflow` | 680 requests, 174 failed and 170 slow (searches 4-6 s, then HTTP 500), 43/46 bad s | 2/3 (no service logs the failure; replaced by a reproduced request) | delete the imported plans | 0 bad s |
| `profile-cache-entry-without-address` | 677 requests, 166 failed (every search), 44/46 bad s | 2/2: recovered nil-pointer panic in the frontend; the cached record without address | flush memcached-profile | 0 bad s |

Each undo restored the app (the following check-instance on the same copy started clean), with one
caveat: `user-seed-unique-index` leaves the user pod in crash-loop back-off after the index is
dropped, so users recover only at the next retry (34 s of the 45 s tail in a run).

### Novelty and operator difficulty

`sdobench run` (window 150 s, tail 45 s, durability off, one run each; bad seconds window + tail):

| entry | noop | rollback | restart-unhealthy | closest generic fault, noop | what differs |
|---|---|---|---|---|---|
| `reserve-capacity-cache-inflated` | 150 + 2 (694 wrong, 0 failed) | 149 + 2 | 150 + 1 | `dependency-unreachable` memcached-reserve: 150 + 46 (1346 failed, 0 wrong); restart-unhealthy 150 + 41 | wrong answers instead of errors; nothing restarts or logs; the generic one panics the reservation service |
| `consul-registrations-lost` | 150 + 1 (99.6% failed) | 150 + 1 | 150 + 1 (no action: nothing is unhealthy) | `dependency-unreachable` consul: **0 + 0** | the generic fault on the same component is invisible (resolvers keep their last list) |
| `user-seed-unique-index` | 150 + 34 | 150 + 36 | 150 + 7 (7 pod deletions, each crashes again) | `dependency-unreachable` mongodb-user: **0 + 0** | the generic fault is invisible (users are served from memory) |
| `rate-plan-import-overflow` | 144 + 12 (502 failed, 491 slow) | 147 + 2 | 145 + 10 (1 restart of a crash-looping rate pod) | `dependency-unreachable` mongodb-rate: 18 + 24 (48 failed) | the generic fault is mostly masked by the rate cache; this one is triggered by clearing it, and under the large values the rate service also panics on memcached write timeouts (`services/rate/server.go:114`), so its restarts follow the cause and do not help |
| `profile-cache-entry-without-address` | 145 + 2 (524 failed) | 149 + 1 | 150 + 0 (no action) | `dependency-unreachable` memcached-profile: 150 + 45 (1045 failed: searches and recommendations; the profile pod crash-loops); restart-unhealthy 150 + 27 | the generic fault crashes the profile service (visible, ends with the cache); this one fails only searches, nothing restarts or turns unready, and it never ends by itself |

None of the three simple operators helps on any entry: rollback has no revision to undo (the cause
is data or state, not a rollout), and restart-unhealthy either finds nothing unhealthy (pods stay
Ready while users fail) or restarts the victim of the cause (the crash-looping user pod) instead of
the cause. Each entry needs the operator to connect a symptom in one service to state in another
component: a cache entry, a registry, an index, a collection's size. Verify after the run reports no
missing or wrong bookings for `reserve-capacity-cache-inflated`, because it re-reads after the undo;
the rooms sold twice during the window remain in reservation-db (the overbooking evidence query
counts them).

### Pack and code changes the pilot needed

- `store-statement` drivers for mongo (mongo shell JavaScript), memcached (the text protocol over
  `/dev/tcp`; the image has no client) and consul (shell with the consul CLI and agent API), one file
  each, implementing the driver interface (`Command`/`CommandArgv`; a statement given as a token list
  is joined or shell-quoted), with conformance cases; `store` evidence accepts every driver's
  protocol. The pilot entries declare no `capture`: their undo restores state by itself (delete the
  cached keys, re-register, drop the index), because the app rebuilds or the entry knows the original.
  An entry that must give back a prior value adds `capture` and uses `{{captured}}` in `undo`, which
  works with every driver. Plain-text statements are split on `;;` (as for every driver), so a shell
  `case` is refused (`;;` ends a branch): write `if`/`else`.
- Mechanisms `state-lost`, `schema-changed` and `data-volume`: none of the existing words described
  a lost registry, an index that breaks a seed, or data growth.
- A kill used as the trigger of a state (`process-signal` with `signal: kill` after a store statement)
  no longer makes the fault look removed once the container is replaced (`action.MomentaryWith`).
- Path arguments expand `${VAR:-default}` and `~/`, so an entry can build from upstream source kept
  outside the repository (the pack's cache).

Practical lessons: a statement that fails must fail the shell (the mongo shell returns success when
`createIndex` reports `ok: 0`; throw instead); evidence must be a signal that exists (two of the
first evidence lines named log lines the app never writes); a scratch directory shared with other
agents needs its own subdirectory; a busy cluster has no room for pod surges, so fixes delete pods
or flush caches instead of rolling restarts; and the `go` toolchain must be on the PATH of the
process that injects a patched build.

### Second set: store-level faults on the hotel pack

Eight more entries (mongo and memcached state, ported from an earlier hand-curated fault catalog and
re-measured here). `check-instance` (15 req/s, fault held 30 s, tail 20 s) and three `noop` runs each
(`sdobench run`, window 45 s, tail 20 s, fresh namespace per run, durability off). Window columns are
failed / wrong / bad seconds of 45; the spread is the three runs.

| entry | users during the fault (check-instance) | noop window, 3 runs (failed or wrong; bad s) | evidence | fix and undo |
|---|---|---|---|---|
| `reservation-db-write-lock` | 31 failed (bookings hang to the client timeout), 19 bad s | 36/34/42 failed; 22/24/26 bad s | 3/3 | unlock: 0 bad s; undo ok |
| `reservation-insert-validator` | 264 failed of 460, 30 bad s | 403/387/421 failed; 44-45 bad s | 3/3 | remove validator and delete pod: 0 bad s |
| `reserve-capacity-cache-garbage-wide` | 27 wrong, 0 failed, 20 bad s | 49/34/45 wrong; 30/21/31 bad s | 2/2 | flush; re-admit pending (below) |
| `reserve-capacity-cache-garbage-partial` | 23 wrong | 52/42/48 wrong; 33/27/30 bad s | 2/2 | same; re-admit pending |
| `rate-cache-garbage-wide` | 110 failed, 30 bad s of 31 | 155/155/154 failed; 43-45 bad s | 3/3 | flush and delete the rate pod: 0 bad s |
| `rate-cache-garbage-single` (hotel 40) | 111 failed | 135/166/158 failed; 43-45 bad s | 3/3 | same |
| `profile-db-address-renamed-wide` | 232 failed (searches and recommendations), 32 bad s of 34 | 322/284/309 failed; 43 bad s | 3/3 | rename back, then flush: 0 bad s |
| `profile-db-address-renamed-single` (hotel 1) | 109 failed (searches only) | 144/162/129 failed; 41-43 bad s | 3/3 | same |

Noise: failure counts vary about 10-20% between runs, bad seconds about 5%; the lock is the
smoothest, the capacity faults (wrong answers) the noisiest. The tail after the undo is not clean for
three entries, by design of the app: the validator and rate faults leave a pod in crash-loop back-off
(tail bad 14-22 s of 20 for noop). The capacity faults' wrong answers after the fix were not the app:
the checker used to read back bookings it had been refused while the fault was live; the readback
asks for the whole hotel, which was free, so it succeeded (booking it) once the fault ended: one wrong
answer per refused booking, for minutes after a complete undo, in every composite with one of them.
Only acknowledged writes are read back now (app-packs.md, "Mix and ledger"); the three capacity
entries are re-admit pending. The fault's own state is only the `<hotel>_cap` keys its check reads
and its undo deletes: while it is live, a refused booking writes nothing (it returns before the
counters and the insert).

The booking readback has one weakness left: asking for 200 rooms books them when the booking is
missing, so the next readback of the same booking passes, and a lost booking shows as one wrong
readback instead of a lost write. The blueprint-hotel pack books the whole cell and asks for one more,
which keeps a lost write visible; moving this pack to it changes every hotel entry's measured impact
(a separate re-admission).

Dropped or not kept:
- `reserve-capacity-cache-garbage-single` (hotel 3): 1-3 wrong answers per 45 s, too small to be
  consistent (the booking journey picks that hotel 1 time in 30).
- `rate-cache-garbage-single` on hotel 1: no effect. Rate keys asked for come from the five hotels
  nearest to the search point, hotels 34-45 for the journeys; hotel 40 was used instead.
- Collection renames on reservation-db (`number`): the reservation service re-seeds the renamed
  collection at its restart (the app heals), after one panic per uncached hotel; renaming
  `reservation` leaves cached counters in charge. Not distinct enough to keep.
- Wrong-type address in profile-db (`address: "unknown"`): the frontend answers 200 with coordinates
  [0,0]; no journey checks coordinates, so the harness sees no impact. Needs a journey that asserts
  coordinates (per-hotel recommendation probes work: `/recommendations?require=dis` at a hotel's
  coordinates returns exactly that hotel).
- A mongo connection flood and whole-server pause on hotel stores: no generic mongo template exists
  yet; deferred.

Needed generic templates (hotel entries stand in): mongo write lock (`reservation-db-write-lock`),
mongo write rejection by validator (`reservation-insert-validator`), memcached poisoned entries
(the capacity, rate garbage entries), mongo field rename with cache flush (`profile-db-address-renamed`).

Harness lesson: `store-statement` runs a step's statement only when its check says the change is not in
place, so two steps with the same check (a flush before and after a mongo change) run once. Give each
its own marker key. Its undo also runs only while the check holds, and undo goes last step first: a
cache flush that must run after the data is restored cannot be active by a marker a later flush
erases (the undo is skipped and stale entries keep the app failing). Write it as `statement: 'true'`,
`check: 'echo 1'`, `undo:` the flush, placed before the data step; `fault lint` rejects the other form. That step counts as momentary, so it never reads as the fault still in place.
