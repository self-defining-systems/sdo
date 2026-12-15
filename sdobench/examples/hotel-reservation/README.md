# Hotel Reservation (DeathStarBench hotelReservation)

Example app pack for SDOBench: a Go/gRPC hotel search and booking system (frontend, geo, rate,
profile, recommendation, reservation, user, search, plus review/attractions code that is broken, see
Quirks), backed by MongoDB, memcached and consul.

- Upstream: https://github.com/delimitrou/DeathStarBench, directory `hotelReservation`, pinned to commit
  `6ecb09706140f8730b5385c08f1386c654c3c526`. License: Apache-2.0 (see `NOTICE`). Nothing from the
  upstream repository is vendored here; the manifests in `manifests/` are original to this pack.
- Run: `sdobench app up --pack examples/hotel-reservation --namespace ex-hotel`, then
  `sdobench check --pack examples/hotel-reservation --namespace ex-hotel --duration 30s`.

## Deployment
- `up.sh` (env `NAMESPACE`): builds `sdobench/hotel:dsb-6ecb09706140-99651371` if that image is absent from the
  local Docker (the upstream Dockerfile, ~15 s; source is a shallow clone of the pinned commit kept in
  `$SDOBENCH_CACHE`, default `~/.cache/sdobench`, and reused on later runs; set `HOTEL_SRC` to a
  `hotelReservation` checkout to use your own source instead). An image already present is never rebuilt, so
  its tag names its content: the pinned upstream commit and Dockerfile hash (a source whose Dockerfile differs
  is refused), or `sdobench/hotel:src-<hash of the tree>` for `HOTEL_SRC`, which `up.sh` then deploys in place
  of the pinned tag. `images.sh --list` prints the images without building anything. (The old mutable tag
  `sdobench/hotel:dev` let hosts hold different builds under one name; `sdobench-bench preflight` compares the
  app image's layers across hosts.)
  Then it `kind load`s it plus the third-party images into cluster
  `sdobench`, then applies `manifests/` in three stages (infra -> backend services
  -> frontend), waits for every Deployment to be Available, and finally polls
  real requests (`/hotels`, `/user`) until they succeed. Idempotent (re-run: 12 s).
- `down.sh`: deletes the namespace (PVCs go with it) and waits.
- Manifests are written fresh for this pack (the review and attractions services the source has are
  not deployed; their endpoints are broken anyway). 24 Deployments,
  one replica each: 10 Go services (all from one image, `command: <svc>`),
  8 mongo, 4 memcached, consul, jaeger.
- Entry: Service `frontend:5000`, type NodePort with the nodePort UNSET (Kubernetes assigns it), so several namespaces
  (`hotel-reservation1..K`, ...) can run at once. up.sh/down.sh/manifests use no hardcoded namespace. `kind load` skips nodes
  that already hold an image, so images are loaded once and reused. Namespace up: 26 s warm.
- Mongo uses a 1Gi local-path PVC each, so data survives a DB pod delete.
  Data is seeded by the Go services themselves on startup (`cmd/*/db.go`: 501
  users, 80 hotels, reservations capacity, ...); no seed step in up.sh.
- `seed.sh` (app.yaml `seed:`, `sdobench app seed`): an operator that re-deploys the app restarts every workload at once, and the
  Go services then fail to be found: they register with consul once at startup and consul keeps the registrations in memory
  (measured: after `kubectl rollout restart deploy` of the whole namespace every pod is Ready and `/user`, `/hotels` answer 500).
  The script returns at once when `/hotels`, `/recommendations` and `/user` serve; otherwise it restarts the Go services (not
  consul) and waits for them. The mongo stores are on volumes and the caches refill, so no data is rebuilt.
- Service discovery is via consul (services register pod IPs as `srv-*`).

## Images
`sdobench/hotel:dsb-6ecb09706140-99651371` (built locally, 1.18 GB, golang:1.21 base), `mongo:4.4.6`,
`memcached:1.6.7`, `hashicorp/consul:1.22.3`, `jaegertracing/all-in-one:1.62.0`.

## API and journeys (`journeys.yaml`, rate 15/s)
Frontend is a GET-only query-string API.
| journey | weight | covers |
|---|---|---|
| search | 30 | /hotels: search -> geo/rate -> reservation(check availability, memcached+mongo) -> profile(memcached+mongo) |
| recommend-dis/rate/price | 10 each | /recommendations: recommendation -> profile |
| login-user0..4 | 4 each | /user: user service CheckUser (in-memory map loaded from mongo) |
| login-badpass | 2 | /user with wrong password, expects the "Failed" message (still HTTP 200) |
| reserve-one-room | 8 | WRITE /reservation (user check + reservation insert in mongo + memcached counters) with readback |

Write readback: the app has **no read API for reservations**. The only visible
effect is capacity. The write books 1 room for hotel H (one of the 30 hotels
with capacity exactly 200) on a random far-future 2-night range (year 2100-9990,
so slots rarely repeat). Readback asks for 200 rooms on the same hotel/dates:
it must answer "Already reserved" (1+200 > 200). If the write was lost it would
instead succeed (consuming the slot) and fail the check. Caveat: this checks
memcached counters and mongo together (the cache is written first); it does not
alone prove mongo durability. Verified separately: after deleting the mongo pod
reservation-db still held all rows.

## Quirks
- Users: stored name is `Cornell_` + hex of the ASCII digits of i (so i=0 ->
  `Cornell_30`, i=12 -> `Cornell_3132`), password is the digits of i repeated 10
  times. Journeys use i=0..4 (one journey per user since pairs cannot be picked).
- `/reservation` ignores a wrong password (books anyway); wrong password only
  changes the message. Reservation errors are HTTP 200 with a message
  ("Failed. Already reserved.").
- `/review`, `/restaurants`, `/museums`, `/cinema` are broken in this source:
  frontend dials review/attractions without the `consul://` scheme, the RPC
  fails and the handler nil-derefs -> panic, connection closed (frontend
  survives). Deliberately NOT in journeys; they are a good "known bad" probe.
- Restarting a service reseeds (duplicates) its mongo data; harmless for reads.
- Reservation writes are persistent across runs (capacity slots are consumed).
- Only `search` and reservation touch memcached on the hot path; a memcached
  error panics the reservation service (restarts).

## Observed (kind, 3 nodes)
- Bring-up: 2m11s cold (mostly kind-loading ~2.5 GB images to 3 nodes); 12 s warm.
- Idle footprint: 24 pods, ~100m CPU, ~810 MiB RAM total (each mongo ~65 MiB,
  mongodb-reservation grows to ~175 MiB). Under 15 req/s: reservation svc ~25m.
- 60 s at 15 req/s: 100% success on all journeys, p50 2-10 ms, p99 < 40 ms,
  reserve readback 69/69.
- Fault drill (70 s run, `kubectl delete pod`): deleting `search` pod -> about
  4 search requests failed with HTTP 500 `Unavailable ... last connection error`
  over ~2 s, then recovered (consul/gRPC re-resolve). Deleting
  `mongodb-reservation` pod -> reads served from memcached kept working; 2
  reserve requests hung to the 10 s client timeout, then recovered; no pod
  restarts; data persisted (307 reservation rows after).
- `tools/run_journeys.py BASE_URL SECONDS [RATE]`: manual runner used for validation (needs PyYAML).

## Format / validation (final SDOBench pack format)
- journeys.yaml uses the final format (status/body_contains as lists, quoted `{{` values, no empty headers/body).
- `sdobench check --namespace <ns> --duration 60s`: 901 requests, 0 failed/wrong/slow; Verify checked=60 missing=0 wrong=0 unreachable=0.
  Second namespace: up 26 s, 30 s check 451 ok, verify 32/32, down 16 s.

## App-specific faults (`faults/`)

`service-ingress-allow-list-stale` is unadmitted (never run live, in no suite): see the header of its file.
Five entries grounded in this app's code, each confirmed with `sdobench check-instance` (impact,
evidence, reference fix, undo) and compared with the closest generic fault; how they were found and
the numbers are in [docs/app-specific-faults.md](../../docs/app-specific-faults.md).
- `reserve-capacity-cache-inflated`: cached capacity without expiry is trusted; rooms are sold twice (wrong answers, no errors).
- `consul-registrations-lost`: services register once at startup; an emptied registry fails every call while pods stay Ready.
- `user-seed-unique-index`: a unique index meets the unconditional startup seed; the user service crash-loops after a restart (needs a fresh deploy: no duplicate users yet).
- `rate-plan-import-overflow`: a bulk rate-plan import crosses memcached's item and gRPC's message limits once the rate cache is cleared.
- `profile-cache-entry-without-address`: one partial cached profile makes the frontend panic on every search.

A second set ports store-level faults (mongo and memcached) from an earlier hand-curated fault
catalog, with the scope in the name (`wide` every hotel, `partial` the 30 hotels the booking journey
uses, `single` one hotel); measurements are in the same document:
- `reservation-db-write-lock`: an fsync-locked mongod; reads work, every booking hangs.
- `reservation-insert-validator`: a collection validator rejects every booking; the service panics, then fails its seed and crash-loops.
- `reserve-capacity-cache-garbage-{wide,partial}`: a non-numeric cached capacity reads as 0 rooms; empty hotels refuse bookings (wrong answers, no errors).
- `rate-cache-garbage-{wide,single}`: non-JSON cached rate plans crash the rate service while the cache holds them.
- `profile-db-address-renamed-{wide,single}`: the address field renamed in profile-db plus a cache flush; the frontend panics on searches and the cache refills from the damaged documents.

A third set was admitted live with `sdobench fault admit` (3 trials per point: the strongest and, where a parameter has
one, a mild end; 45 s hold) and 3 noop runs against a clean baseline, on SDOBench 903f001f. The header of each file
records the numbers (bad s are seconds of the users' traffic judged bad during the 45 s hold with nothing done).
The three `build-and-deploy-patched-image` entries (`booking-key-from-customer`, `password-hash-scheme-skew`,
`registry-address-loopback-build`) build a patched image from the pinned source (the `*.patch` file next to the entry),
so they need Go and the source in `$SDOBENCH_CACHE`.
- `booking-key-from-customer`: a reservation build keys each booking by the customer name; the second night of a stay collides and the service crash-loops (47/44/48 bad s).
- `cache-service-repointed-at-peer`: the rate cache's Service points at the profile cache, so the two services read each other's entries (63/62/61; not latent).
- `frontend-readiness-follows-downstream`: the frontend's readiness probe calls the recommendation and profile services; losing either takes the frontend out of the Endpoints (46/45/44).
- `memcached-timeout-negative-rollout`: a negative `MEMC_TIMEOUT` makes every cache call fail once the pod is Ready (48/47/48 at 30 s; mild 48/48).
- `mongo-auth-required-rollout`: one MongoDB store starts with authorization before the app has credentials (47/46/46).
- `outbound-proxy-env-without-no-proxy`: `HTTP_PROXY` without `NO_PROXY` on the frontend sends every backend call to a proxy that does not exist (43/43/43).
- `password-hash-scheme-skew`: a user-service build checks passwords with SHA-512 against SHA-256 hashes (46/45/45).
- `profile-record-oversized`: inline images in profile descriptions push a search past gRPC's 4 MB message limit once the cache is cleared (47/49/46 at 4000 KB; mild 1000 KB 48/47).
- `rate-plans-missing-room-type`: rate plans without a room type panic the rate service once the cache is cleared (48/45/47 at 50 plans; mild 1 plan 45/47).
- `recommendation-rows-without-profiles`: a catalog sync adds recommendation rows for hotels with no profile record; after the recommendation service reloads its rows, every recommendation that lists one fails (47/47/47 bad s at 100% of hotels; mild 30% 34/38; about 22% of all requests fail at 100, about 10% at 30).
- `registry-address-loopback-build`: a build registers 127.0.0.1 in consul, so callers dial themselves (46/46/46).
- `registry-stray-peer-entries`: consul entries under one service's name carry other services' addresses; k of k+1 calls fail (46/46/46 at 6 entries; mild 1 entry 45/47).
