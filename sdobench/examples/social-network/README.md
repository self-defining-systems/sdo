# Social Network (DeathStarBench socialNetwork)

Example app pack for SDOBench: a Thrift-microservice social network (compose posts, follow, home and user
timelines) behind an nginx-thrift gateway, backed by MongoDB, Redis and memcached. See
`docs/app-packs.md` for the pack format.

- Upstream: https://github.com/delimitrou/DeathStarBench, directory `socialNetwork`, pinned to commit
  `6ecb09706140f8730b5385c08f1386c654c3c526`. License: Apache-2.0 (`LICENSE.DeathStarBench`, `NOTICE`).
- Run: `sdobench app up --pack examples/social-network --namespace ex-social`, then
  `sdobench check --pack examples/social-network --namespace ex-social --duration 30s`.

## Layout
- `app.yaml`, `up.sh`, `down.sh`, `journeys.yaml` - the pack.
- `chart/` - the upstream DeathStarBench Helm chart (`socialNetwork/helm-chart/socialnetwork`) vendored
  with local modifications and symlinks dereferenced: no GitHub clone init containers, Jaeger pinned to
  1.57, mongod WiredTiger cache bounded to 0.25GB, mongo limit 1Gi. Apache-2.0, attribution in `NOTICE`.
- `values-sdobench.yaml` - nginx-thrift gets 1 CPU / 1Gi (stock 100m/128Mi OOM-kills it at ~15 rps).
- `tools/load.py BASE [rate] [secs]` - hand load generator: per-journey success/latency, write->readback lag, failure seconds.

## Deployment
27 pods (11 thrift services on one image, nginx-thrift, media-frontend, jaeger, 6 mongo, 3 redis, 4 memcached), one replica each.
Images: `deathstarbench/social-network-microservices`, `yg397/openresty-thrift`, `yg397/media-frontend`, tagged `:sdobench`.
`up.sh` uses the `:sdobench` tagged images if they already exist locally (for example your own build of
the upstream source), else pulls upstream `latest`/`xenial` and tags them `:sdobench`, then `kind load`s
them if a node lacks them. No app source is needed to deploy. mongo 4.4.6, redis 6.2.4, memcached 1.6.7, jaeger 1.57 come from Docker Hub.
Entry: Service `nginx-thrift:8080` made NodePort with the nodePort left unset (kube assigns). `up.sh` is idempotent (helm upgrade).
Bring-up: ~75s cold namespace incl. seed with images cached (deploy ~15-30s, seed ~15s); first ever run adds image load time (about 2.5 min).
down.sh: ~40s.

## Seeding

`seed.sh` (app.yaml `seed:`, `sdobench app seed --pack DIR --namespace NS`) does the seeding below and is idempotent: it returns when the journeys' reads already see the seed, else it clears every data store and seeds from scratch. `up.sh` runs it; an operator that re-deploys the app restarts every pod (Redis and memcached keep nothing), so a harness runs it again after the operator is installed.
Users 1..60 (`username_<id>` / `password_<id>`, ids chosen explicitly via `/wrk2-api/user/register`), each following 8 others
(deterministic awk, seed 42, `/wrk2-api/user/follow`), users 2..11 also follow user 1 (the readers of the fan-out journey), 3 seed posts each.
Registration right after the rollout has been seen to answer Success and store nothing (the first seed of two fresh deploys on a busy
cluster left user-mongodb and social-graph-mongodb empty, so every follow and home timeline was empty without an error): `up.sh` now counts
the users in user-mongodb after registering and, when short, clears the user and social-graph collections and registers again (up to 3 attempts). Marker: ConfigMap `seed-done`
(register is NOT idempotent: re-registering returns Success and duplicates the row, so a rerun without the marker would duplicate users).
Env knobs: USERS, FOLLOWS, POSTS.

## Journeys (all via nginx `wrk2-api/*`, form-encoded bodies, no auth/login needed)
Weights: read-home-timeline 20, read-user-timeline 16, follow 4, compose-post 8 (write), compose-fanout 1 (write).
- The two timeline reads require `post_id` in the body, so an empty timeline (`{}`, HTTP 200) counts as wrong: a renamed key or collection
  answers 200 with no data and would otherwise be invisible.
- compose-post: marker `fz-<uuid>`, author in users 2..60; readback = user-timeline of the author (start=0 stop=100) body_contains marker.
  Catches silent write loss (compose answers 200 while the user-timeline or post write fails). Until Nov 2026 the window was 30 posts
  and user 1 (whose timeline the fan-out journey fills at ~0.3 posts/s) could be the author: a 12-minute run with no fault then
  reported ~115 "wrong" writes that had only been pushed out of view, and noop runs 1-3.
- compose-fanout: user 1 posts, readback = home timeline of a random reader among users 2..11 (start=0 stop=200) body_contains marker. Catches a
  stale or wrong follower set (the post is stored, acknowledged and never delivered). Weight 1 because every post of user 1 lands in all ten
  readers' timelines; with the posts of the ~8 users each reader follows (the follow journey never makes a reader follow anyone
  more: users 12..60 follow), a post leaves the 200-post window after ~6 min, so the readback says `within: 3m` (older fan-out
  posts are neither read back nor verified); a larger window makes nginx-thrift
  hold hundreds of MB per read (it is limited to 1Gi here: 512Mi was OOM-killed under 40 parallel 500-post reads).
Consistency: in a healthy cluster the post is visible on the first readback (p50 ~5ms after the ack, max ~400ms seen; 0 misses in 400+ writes).
Timeline updates are synchronous-ish thrift calls, so no sleep needed. A clean 60 s check at 15 rps: 901 ok, 0 failed/wrong/slow, 124 confirmed writes, verify 0 missing.

## Results (kind, shared busy host)
- `sdobench check --duration 60s` (15 rps): requests=901 ok=901 failed=0 wrong=0 slow=0, confirmed=104, verify missing=0 wrong=0 unreachable=0.
- load.py 15 rps/60s: all journeys 100%; p50 3-8ms, p95 <=20ms (compose), p99 <=60ms.

## Fault observations
- Delete a stateless pod (user-timeline-service): no client-visible errors at 15 rps (new pod up in a few seconds; connections/retries absorbed).
- Delete user-timeline-mongodb (no PVC; data lives in the pod, so it is wiped): compose still returns 200 but the timeline write fails
  (`Failed to update user-timeline ... MongoDB: No suitable servers`, serverSelectionTimeoutMS ~ seconds), so those posts (27 of 150 in the test)
  NEVER appear in the author's timeline = silent write loss, which the readback ledger catches as Missing/Wrong. Reads of old timelines keep working (served from user-timeline-redis).
  compose p95 rose to ~700ms during the outage. Recovery after the new pod is Ready is automatic; the mongodb data is empty afterwards.
- No storage is persistent anywhere (no PVCs): any DB pod restart loses its data (user-mongodb loss would unregister users).

## Faults (`faults/`)
App-specific entries, measured with `check-instance` (15 rps, fault held 30 s, first reference fix, users watched 45 s; `users`/`keys` params at their defaults). Whole-server faults are generic templates (`dependency-writes-blocked-mongo`, `dependency-writes-rejected-mongo`, `dependency-connection-flood-tcp`, plus the existing redis ones).

| entry | users during the fault | evidence | fix |
|---|---|---|---|
| `home-timeline-entries-poisoned` | 20% failed (home reads of users 1..30, HTTP 500) | 2/2 | ZREM the member: 0 bad s |
| `home-timeline-dangling-entries` | 19% failed (500, "Return set incomplete") | 2/2 | 0 bad s |
| `home-timeline-keys-renamed` | 12 wrong (200 with `{}`; only the `post_id` content check sees it) | 1/1 | union back: 0 bad s |
| `social-graph-stale-followers` | wrong only (fan-out readback); no error anywhere | 2/2 | delete the sets: fresh ledger 0 bad s |
| `social-graph-follower-set-poisoned` | 7% failed (compose 500 "stoul") | 2/2 | 0 bad s |
| `user-timeline-writes-rejected` | silent write loss: compose 200, post never in the timeline; 55/55 posts caught by the ledger | 2/2 | clear validator: fresh ledger 0 bad s |
| `post-storage-writes-rejected` | compose 200, post stored nowhere, dangling ids later fail reads; graded on diagnosis (the ids stay) | 2/2 | cause only |
| `user-timeline-collection-renamed` | 24% wrong (empty timelines) | 2/2 | copy-merge: 0 bad s |
| `post-collection-renamed` | 65% failed | 2/2 | copy-merge: 0 bad s |
| `post-documents-text-wrong-type` / `-creator-renamed` | 60% / 60% failed (500, decode error) | 2/2 | restore shape + flush: 0 bad s |
| `post-cache-entries-garbage` | 40% failed | 2/2 | flush: 0 bad s |
| `post-cache-entries-stale` | wrong text only for posts cached before inject | 1/1 | flush: 0 bad s |

A second set was admitted live with `sdobench fault admit` (3 trials per point: the strongest and, where a parameter has
one, a mild end; 45 s hold; the first reference fix) and 3 noop runs against a clean baseline, on SDOBench 148b22d. The
header of each file records the numbers (bad s are seconds of the users' traffic judged bad during the hold with nothing done).
- `gateway-dns-resolver-stale`: nginx's resolver names an unrouted address, so every gateway request fails (45/45/45, not latent).
- `gateway-rpc-timeout-wrong-unit`: the gateway's thrift RPC timeout set to a few milliseconds (47-48 bad s at `timeout_ms=1`, 30-40% of the requests; mild `timeout_ms=10`: 17/9 after the maximum was lowered from 1000, where it was harmless).
- `id-source-interface-wrong`: a service config names a network interface the pod does not have; only writes fail (12/13/13, about 6% of requests: below the harm floor, measured).
- `redis-busy-script-blocks-store`: a long script keeps a redis store busy (50-51 bad s at `busy_s=300`; mild 10 s: 10/10).
- `redis-replica-routing-enabled`: the services read and write through replica Services that do not exist (72-75 bad s, 45% of requests).
- `service-cpu-limit-cut`: a right-sizing rollout cuts a service's CPU request and limit to 2 millicores (9/26/30 bad s in the first minute, 78 bad s over 75 s with the fault held and no churn, so not latent; 49-54% of the requests fail in the noop windows). The throttle is slow to show: a first admit on a fresh copy saw no harm. The range is `cpu_m=2` only: 50 millicores hurt nobody.
- `service-client-pools-zeroed`: thrift client pools sized to zero (68-72 bad s; mild `pool_wait_ms=1` 70/68).
- `service-routed-to-wrong-backend`: a Service points at another service's pods (43-44).
- `timeline-keys-wrong-type`: user-timeline sorted sets replaced by strings (46/47/46 at 60 users; mild 1 user 13/16).

Not promoted (live admission 2026-11-18/19):
- `startup-index-definition-drift`: parked. A latent startup deadlock: after the fix restart it still failed (trial 1 74 bad s, trial 2 no harm; the fix restored 0 of 2, the undo was clean in 1 of 2), on the bench-vm copy and twice on the other host. It has no reliable trigger inside the hold and no verified fix.
- `redis-snapshot-failing-writes-refused`: sent back. The admit passes (47/46/46 bad s, fix 3/3) but every noop run was invalid: step 1 (`PING`) had a check that only reads true after the snapshot fails, and a per-step check must read right after its own step. The YAML now has two steps; that form was not re-admitted.

Notes: a rename-back with `dropTarget` loses posts written during the merge (dangling ids, persistent 500s), so the fixes copy the old documents into the live collection and drop the old one. Not ported: `user-memcached` poison (no journey logs in), `wrong_type` memcached corruption (same path as garbage), CLIENT PAUSE writes-paused (no observable state for the check), Redis ACL/OOM/replica (existing generic templates).

## targets (`sdobench targets --namespace <ns> --nodeport <np> --sample 20s`, under 15 rps)
163 targets: 27 entry svcs (nginx-thrift external), 27 process, 24 dependency, 28 links, 27 delivery, 27 platform, 3 config.
Dependency kinds: mongo (6), redis (3), memcached (4) detected as `tcp` (11211 not classified), and all thrift services (port 9090) as `kind=tcp`
(no thrift classification; compose-post/home-timeline/... are only "tcp"). Links detected: nginx-thrift->4 services, the 11 service-to-service
thrift edges, service->mongo/redis/memcached. post-storage-service->post-storage-memcached seen only 1/11 samples (cache path is rarely used).
`targets` takes ~2 minutes wall clock on this loaded host; use `--nodeport` from `kubectl get svc nginx-thrift`.

## Quirks
- Empty timelines encode as `{}` not `[]`; empty `media`/`urls` also `{}`.
- Post text must be form-encoded; journeys set Content-Type explicitly.
- Self-follow and duplicate follows return 200.
- Jaeger tracing is on (sampler 0.1); jaeger is a pod but not on any request path.
