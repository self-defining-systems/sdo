# Blueprint hotel reservation

Example app pack for SDOBench: the hotel reservation application of the Blueprint microservice
toolkit (Go, gRPC between services, an HTTP frontend generated from the service interface), backed by
MongoDB and memcached. It has the same domain as `examples/hotel-reservation` but a different
build and a different failure surface: **all eight services read one shared `rpc` ConfigMap**
(`GRPC_CLIENT_TIMEOUT`, `GRPC_CLIENT_RETRIES_ON_ERROR`), which makes it the testbed for retry-storm
(metastable) families, faults whose harm may outlive the trigger (`for:` pulse steps,
`docs/templates.md` "Pulses").

- Upstream: https://github.com/Blueprint-uservices/blueprint, example `examples/dsb_hotel`, read at commit
  `83c6feca6c74a8af1618eccd08b1d8894e79a716`. License: Apache-2.0 (see `NOTICE`). Nothing from the
  upstream repository is vendored here; the manifests in `manifests/` are original to this pack.
- Run: `sdobench app up --pack examples/blueprint-hotel --namespace ex-bp`, then
  `sdobench check --pack examples/blueprint-hotel --namespace ex-bp --duration 30s`.

## Deployment
- `up.sh` (env `NAMESPACE`): `images.sh`, then the manifests in file order (stores, the six services below search, search, the frontend), then waits for every Deployment and for real requests (a search, a
  recommendation and a login) to succeed. Idempotent. `down.sh` deletes the namespace.
- 17 pods, one replica each: 8 services, 6 MongoDB stores (`mongo:4.4.6`, 1Gi PVC each), 3 memcached caches
  (`memcached:1.6.7`; geo, recommendation and user have none). Requests are small (760 m CPU and 736 MiB for the whole lane,
  summed); no CPU limits. Entry: Service `frontend-service:2000`, type NodePort with the
  nodePort left unset.
- **Images.** The eight service images are published on Docker Hub (`777lefty/docker-<service>-service-container`)
  with one tag only, `latest`. `images.sh` therefore pins each by digest (as of 2025-08-22), checks the pulled
  digest and tags it locally `blueprint-hotel/<service>:<first 12 hex of the digest>`, the tag the manifests use, so the tag
  names the content. The upstream manifests' otel-collector and jaeger are not deployed (`JAEGER_DIAL_ADDR`
  points at `jaeger:14268`, which does not exist: the services start and run without a trace collector).
- Bring-up (kind, 3 nodes, images already loaded): see "Observed".
- The services seed their MongoDB stores when they start (501 users, 80 hotels, room counts), so there is no
  seed step in `up.sh`. A restart seeds again, adding duplicate documents; reads are unaffected. `app.yaml` keeps golden
  copies of the six stores (`dir: /data/db`, on the volume) for runs that touch data.

## API and journeys (`journeys.yaml`, rate 15/s)
The frontend has one route per method, `GET /<Method>?<args>`; success is `{"Ret0": ...}` (HTTP 200), a business
error is a plain-text message with **HTTP 500**.

| journey | weight | covers |
|---|---|---|
| search | 36 | `/SearchHandler`: search -> geo, rate -> reserv (availability) -> profile; checks the three hotels near the point by name |
| recommend-distance, -rate, -price | 8 each | `/RecommendHandler`: recomd -> profile; rate and price check the hotel by name |
| login | 16 | `/UserHandler` for a random user of 501 (user service, in-memory map loaded from MongoDB) |
| login-wrong-password | 4 | the same with a wrong password: HTTP 500 and "Invalid Credentials" |
| reserve-night | 20 | WRITE `/ReservationHandler` booking all 200 rooms of one night (user check, reserv -> memcached + MongoDB) with readback |

`readback_share` is 0.12 (the default 0.3 would make the readback a third of the mix). Share of requests that cross each
service: frontend 100%, profile 60%, reserv 56%, user 40%, search, geo and rate 36%, recomd 24% (readbacks add to user
and reserv), so every service the shared `rpc` settings reach carries at least a fifth of the traffic.

Write readback: the app has **no read API for reservations**; its only visible effect is capacity. The write books **all 200
rooms** of one night at one of the 30 hotels with exactly 200 rooms (a one-night stay on a random hotel, year 1000-9990,
month and day 10-27). The readback asks for **one more room** for the same night: with the booking in place the answer is
HTTP 500 "Failed to make reservation". A lost booking lets the readback succeed (HTTP 200) and take a room, and every later
readback of that night succeeds too (199 rooms are still free), so a lost write stays lost on repeated readbacks and in the
final verify (`TestLostBookingStaysLostAcrossReadbacks`). One-night stays at distinct (hotel, year, month, day) cells never share
a night, about 58 million cells (the day's out-date is `{{add day 1}}`), so two writes do not compete for one: a collision would fail the
second write in a clean run. The readback expects a 500, which `docs/app-packs.md` allows only with its body: any other 5xx
(a deadline, a panic) is a failed request, not a data fault. Caveat: the check goes through the memcached counter before MongoDB, so it
proves the counter and the document together, not the document alone, and a poisoned counter gives the same answer.

## Quirks
- Users are `Cornell_<i>` with the password `<i>` written ten times, i = 0..500 (the other hotel pack uses hex).
- Geo knows three hotels near the search point (Clift, Hotel Zetta, W San Francisco). A search point north of about
  latitude 37.797 loses the W, so the journey stays south of it (600 random points checked).
- `recommend-distance` answers the nearest hotel, which depends on the point; its check is only that a profile came back.
  Rate and price recommendations do not depend on the point.
- Business errors (bad credentials, no room left, a bad argument) are HTTP 500 with a text body, not 4xx.
- Restarting every workload at once is survived without a seed step: the services retry their store connections by restarting;
  a few requests fail for about 10 s while they come back.
- The frontend logs a metrics dump to stdout every few seconds; pod logs grow fast on long runs.
- `targets.json` (saved with traffic, 40 s) binds the generic templates: 56 instances at one per template. Links: all 16 service-to-service and service-to-store calls were seen.
- Every pod has a 5 s termination grace (the Go services do not handle SIGTERM; with the default 30 s each restart waited 30 s).

## Observed (kind, 3 nodes, a shared host; one namespace)
- `pack check --live`: cold up 38 s, up again 16 s (nothing changes), 17 pods, 30 s of traffic after each up with 0 failed, 0 wrong,
  0 slow and every readback found.
- 10 minutes at 15 req/s (with the first readback, a 1-room booking checked by asking for 200): 9001 requests, 0 failed, 0 wrong, 0 slow,
  0 lost; 1600 confirmed bookings, verify 1600/1600. With the current journeys (a night booked whole, read back by asking for one more)
  the steady part of the fault family ran 280 s at 15 req/s with the rpc settings and a 250 m cap: 4200 requests, 0 failed, 0 wrong,
  0 slow; verify checked 1120 reads of the 1054 bookings and seed data, 0 missing, 0 wrong; the same journeys were clean before every
  inject in the later runs (baseline_bad_seconds 0).
- `fault admit` of a generic template (`scale-to-zero` on the user service, copied into a scratch pack as an entry; one trial): injects, hurts users (24 bad seconds of 45),
  diagnosable, fixable, undo restores; only the noop A/A runs are pending.

## App-specific faults (`faults/`)

One family, written for the shared `rpc` ConfigMap, and **not admitted**: see below. Its steady part is a bad change (a short client
timeout and 30 retries in `configmap/rpc`, plus a namespace LimitRange that caps the CPU of every restarted container, which also
caps a MongoDB or memcached pod that is recreated while the fault is in place); its trigger is a `for:` pulse (a 30 s load burst
of 1000 req/s), so the harm is judged from the pulse's end plus 5 s (`docs/templates.md`, "Pulses").
- `rpc-retry-storm-outlives-burst`: the retries amplify the burst into a storm that the CPU-capped services cannot drain; it
  stays until the settings are restored and the services restart, **in some runs**.

What was measured (kind, bench-host-3, noop operator, 480 s windows; each run's resolved params are in its record):
- The retries sustain the harm, the CPU cap makes it possible. Control, everything equal but `retries=1`: 4 runs, all recovered at the
  burst's end (4-9 scattered bad seconds in the judged stretch). Steady part alone at 250 m for 280 s: 0 bad seconds. At 150 m the app
  failed by itself about 115 s after the restart (a steady fault: the range of `cpu_limit_m` starts at 200).
- **The state is bistable.** At 30 retries the same point sometimes stays down and sometimes recovers: 200 m, 1000 req/s for 30 s: 2
  of 3 runs stayed bad (215-245 of 245 judged seconds, window error rate 0.30-0.36); 250 m: 2 of 6 (burst of 1000 req/s for 30 or
  60 s), plus one run of 800 req/s for 20 s that stayed bad and one that did not. A longer burst did not help. So `fault admit`
  with several repeats would mark the family unreliable; the verdict "harm outlives the pulse" holds for a run, not for a point.
- Two earlier versions were rejected by `fault admit` with zero bad seconds (a 25 s CPU squeeze of the search service to 5%, and a
  40 req/s burst): the app has far more headroom than 15 req/s needs.
Details and the run list are in the entry's `rationale`. Not run: the mild point (`cpu_limit_m=600`), the other parameter ends, noop A/A.
Needs a control: a pulse family is admitted only with its control point (`retries=1`) run too (`docs/fault-admission.md`).
