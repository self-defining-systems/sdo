# Train Ticket

Example app pack for SDOBench: the Train Ticket microservice benchmark system (46 Java/Spring services,
Nacos, RabbitMQ, MySQL). Heavy: about 16 GiB of memory requests. Upstream: https://github.com/FudanSELab/train-ticket
at commit `313886e99befb94be6cd45f085c98e0019f59829`, images `codewisdom/ts-*` 1.0.0/1.0.1. License:
Apache-2.0 (`LICENSE.train-ticket`, `NOTICE`). Entry: `ts-ui-dashboard:8080` (nginx/openresty UI that
proxies `/api/v1/` to `ts-gateway-service:18888`); journeys use the REST API through it.

```
sdobench app up --pack examples/train-ticket --namespace ex-tt
sdobench check  --pack examples/train-ticket --namespace ex-tt --duration 60s
```

## Deployment
- Sources: the upstream quickstart manifests (`deployment/kubernetes-manifests/quickstart-k8s/yamls`)
  copied into `manifests/` (`svc.yaml`, `deploy.yaml`), with edits: resources lowered (requests 20m CPU / 320Mi,
  limits 1 CPU / 1200Mi per JVM), readiness initial delay 30s, upstream fixed nodePorts removed
  (ts-ui-dashboard is `NodePort` with the nodePort left to Kubernetes; the gateway is ClusterIP).
- Images: public `codewisdom/ts-*` (docker hub, 1.0.0/1.0.1) for the 41 app services + ui-dashboard, plus
  `nacos/nacos-server:2.0.1`, `codewisdom/rabbitmq:3`, `mysql:5.7`. No build from source.
- `manifests/infra.yaml` replaces the upstream HA helm charts (3x radondb MySQL+xenon, 3x Nacos, rabbitmq) with
  single instances: `tsdb-mysql` StatefulSet (MySQL 5.7, 5Gi PVC `data-tsdb-mysql-0`, one database `ts` shared by all
  services = upstream "all-in-one" mode), `nacos` (standalone, embedded store; service discovery for the gateway),
  `rabbitmq`. `manifests/secrets.yaml` holds the per-service `ts-<svc>-mysql` Secrets (all point to `tsdb-mysql`).
- 49 pods / 1 replica each (46 ts-* + nacos + rabbitmq + mysql). Requests total 1.4 CPU / ~16 GiB (sum of requests);
  actual working set is roughly 15-20 GiB once warm (JVM -Xmx200m + metaspace ~350 MB each).
- `up.sh`: idempotent; creates the namespace, applies infra, waits for mysql/nacos/rabbitmq, applies services, waits for
  every Deployment, then polls the real API (login, then a trip search) until it answers. Prints the URL.
  Timing on this host: ~3.5 min on a warm node (images cached, existing PVC); first cold run incl. image pulls and
  contention was ~12 min. The default SDOBench script timeout is 15 min, so a cold first up may need a longer timeout.
- Host robustness: the app images ship OpenJDK 8u111 (no container awareness), so on a big host every JVM sized its GC
  and compiler thread pools from all host CPUs and started too slowly for the probes (crash loops on a 224-core host).
  Each JVM now gets `JAVA_TOOL_OPTIONS` pinning SerialGC, 2 compiler threads, C1 only, small stacks and
  ForkJoinPool parallelism 2, plus a `startupProbe` (up to 15 min) so the liveness probe never kills a slow starter.
  `up.sh` starts the services in stages (core services, then batches of `BATCH`=8 Deployments, default), prints unready
  pods and recent events on any timeout, and re-runs are idempotent. Verified on a 224-core shared host: ~4 min cold
  namespace, ~40 s on re-run, zero restarts.
- `down.sh`: deletes the namespace (PVC included) and waits (~50 s).

## Seeding
No seeding step is needed: the services seed themselves on start (Hibernate `ddl-auto: update` + init code):
user `fdse_microservice` / `111111` (also `admin`/`222222`), two contacts (`Contacts_One`, `Contacts_Two`), stations,
routes, train types, trips (D1345 Shang Hai->Su Zhou; G1234-G1237 Nan Jing/Su Zhou->Shang Hai) and three preexisting
orders. Trip search works for any date (also 2030-*), so journeys use fixed future dates.

## Journeys (`journeys.yaml`, 10 req/s default)
setup: login the seeded user, capture `user_id`, then its first contact `contact_id`. login: `POST /api/v1/users/login`
capturing the JWT (Bearer header; the token lives 1h, SDOBench relogs on 401/403). Journeys: stations, routes, contacts,
search_outbound/search_inbound (`/travelservice/trips/left`), cheapest_plan (`/travelplanservice/travelPlan/cheapest`),
my_orders (`/orderservice/order/refresh`), preserve_ticket (full booking workflow through preserve -> seat, security,
contacts, basic, order, ...), and book_order (WRITE + readback).

Quirk: `/preserveservice/preserve` returns only `"Success"`, no order id, so it cannot be a ledger write. The write is
`POST /orderservice/order` through the gateway (server assigns the id, captured from `$.data.id`) with a unique
`contactsName=pax-<uuid>` and a unique random `accountId`; readback is `GET /orderservice/order/{id}` and must contain the
name and accountId. preserve_ticket still exercises the full multi-service path (read-only from the ledger's view).
Note preserve orders accumulate on the seeded user (my_orders gets slower over very long runs; `down`/`up` resets).

## Quirks
- MySQL must keep InnoDB and utf8 (not utf8mb4): with utf8mb4+MyISAM defaults the `config` table creation fails
  ("key too long"), ts-config-service crash-loops. Set in `infra.yaml` args.
- JVM readiness: tcpSocket probe passes before the service has registered in Nacos / created tables; `up.sh` therefore
  waits for real API answers. First preserve call after start can take ~14 s (cold JIT), later ~200-500 ms.
- Nacos needs a 2Gi limit (OOMKilled at 1Gi during the 46-JVM startup storm).
- The gateway discovers backends through Nacos (`lb://`); a restarted pod gets traffic only after re-registering.
- No metrics-server in the cluster; no per-pod CPU numbers.

Cold-database `down` + `up` re-verified: 3m46s to fully ready (nodePort assigned by Kubernetes, e.g. 30674).

## Observed behavior (60-200 s runs at 10-20 req/s, `sdobench check`)
- Steady state: 0 failed/wrong, ~2% slow (>500 ms); latencies p50: login 170 ms, search 70-180 ms, preserve 180 ms,
  stations/orders ~10 ms. 70 confirmed writes per 60 s at 10 req/s all verified.
- Delete `ts-order-service` pod (stateless JVM): ~2.7 min degraded (everything touching orders fails, ~50% of
  requests); no data loss.
- Delete `tsdb-mysql-0` (PVC-backed): ~90 s near-total outage then recovery; all confirmed orders survive (PVC), verify
  missing=0.

## App-specific faults (`faults/`)

Seven families, admitted live with `sdobench fault admit` (3 trials at the strongest point, a mild end where a parameter has
one, 45 s hold unless the file says otherwise, the first reference fix) and 3 noop runs at the strongest point against a clean
baseline, on a kind lane (SDOBench 903f001f on bench-host-2 for the first admits, 6fb330c8 on the bench-vm copy for the rest). The
header of each file records the numbers (bad s are seconds of the users' traffic judged bad during the hold with nothing done).
The suite ran with `--lane-pods 52` (49 pods per copy).

| family | measured (bad s per trial) | notes |
|---|---|---|
| `gateway-default-request-size-cap` | 46/46/46 at `max_bytes=16`; mild 100: 43/41 | 45-57% of the requests fail; `max_bytes` max 100 (1000 B hurt nobody: 2/3 bad s) |
| `gateway-instance-list-refresh-stale` | 64/65/64 | 63-74% of the requests fail, 90 bad s with no churn (not latent); the fix is a gateway rollout: `settle: 3m` |
| `gateway-response-timeout-below-p95` | 45/47/46 at `timeout_ms=20`; mild 100: 33/32 | 38-41% of the requests fail; `timeout_ms` max 100 (3000 ms hurt nobody: 2/1 bad s) |
| `gateway-retry-amplifier-slow-backend-pulse` | 46/46/47 at `retries=8`; mild `retries=1`: 46/47 | metastable pulse: users stay bad after the slowdown ends; 62-76% of the requests fail; the fix restored users 0/3 at the default settle, 2/3 at 3 m, 3/3 at 5 m: `settle: 5m` |
| `seat-allocation-proportion-reformatted` | 45/46/45 | 38-44% of the requests fail |
| `station-names-renormalised` | 45/46/46 | users get wrong answers (empty results), not errors: 0-16% of the requests fail, 215-245 wrong per run; every station name is prefixed, no parameter |
| `tomcat-connection-slots-tiny` | 45/44/43 at `max_connections=1` | 33-40% of the requests fail; the fix is a rollout of the order service: `settle: 5m` (2/3 at 3 m); the parameter range is the measured point only (the mild end was not run) |

Not here, and why (live admission 2026-11-18/19):
- `db-account-query-quota`: dropped. Injects 3/3 and the evidence shows, but no user is hurt (0 bad s at the strongest and the mild point): the services' pooled connections and retries absorb a per-hour account quota.
- `order-pool-marked-read-only`: dropped. The service seeds three orders on every start; with the read-only pool variable that insert fails, the new pod crash-loops, the rolling update keeps the old pod serving and the inject's rollout never completes (admit: 0 of 1 injected; the noop runs failed the same way).
- `order-passenger-masking-trigger`: not promoted (unreliable). Strongest 30/24/26 (28 on the re-admit) and mild `rows_pct=30` 18/10 hurt, but the three noop runs disagree (110/169/158 bad s; 0, 28 and 43% of the requests failed; 177/116/102 lost writes).
