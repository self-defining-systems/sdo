# sock-shop

Example app pack for SDOBench: Sock Shop, an online sock shop. A Node.js front-end (pages and the
JSON API users call), Go services for the catalogue (MySQL), users (MongoDB) and payment, Java
services for carts and orders (MongoDB each), shipping and queue-master around RabbitMQ, and a
Redis session store.

- Upstream: https://github.com/microservices-demo/microservices-demo, pinned to commit
  `9dff06fae4981921caec6a62393a6ebfce4b3e3f`; each service's repository under
  https://github.com/microservices-demo at the tag of its image (carts 0.4.8, catalogue 0.3.5,
  front-end 0.3.12, orders 0.4.7, payment 0.4.3, queue-master 0.3.1, shipping 0.4.8, user 0.4.7).
  License: Apache-2.0 (see NOTICE). Nothing from the upstream repositories is vendored here; the
  manifests in `manifests/` are original to this pack and the images are the public
  `weaveworksdemos/*` ones.
- Run: `sdobench app up --pack examples/sock-shop --namespace NS`, then
  `sdobench check --pack examples/sock-shop --namespace NS --duration 30s`.
- Onboarded with the `onboard-app` skill (`.agents/skills/`); the lessons are at the end.

## Deployment

- `up.sh` (from `sdobench pack init`) pulls and kind-loads the pinned images (`images.sh`), applies
  `manifests/` in file order (stores, services, front-end), waits for every Deployment and then
  for `/catalogue?size=1` to answer through the front-end. 14 pods, one replica each, no volumes
  (as upstream: a store restart loses carts, orders and sessions; the catalogue and users are
  seeded by their images). Cold up about 2.5 min on an idle cluster (the Java services start
  slowly), a second up about 20 s and changes nothing (`sdobench pack check --live`).
- Differences from the upstream manifests: no namespace and no fixed nodePort; `app=` labels;
  no CPU limits and small requests (a cold Java start under a 300m limit takes minutes);
  readiness probes on the Java services' own `/health` so `up.sh` waits for them; shorter probe
  delays; pinned store images (`mongo:3.4`: the services' drivers predate newer servers;
  `redis:5.0-alpine`); no monitoring, tracing or RabbitMQ exporter; payment's command written out
  with its decline limit (`-decline=100`, the image's default).

## Journeys (`journeys.yaml`, rate 15/s)

The front-end keeps sessions in a cookie (`md.sid`, plus `logged_in` after a login) stored in
session-db; the journeys capture cookies (`cookie:NAME`) and send them back.

| journey | weight | covers |
|---|---|---|
| browse | 30 | `/catalogue` pages: front-end -> catalogue -> catalogue-db |
| filter-by-tag | 10 | `/catalogue?tags=...` |
| item | 20 | `/catalogue/<id>` for each of the 9 socks |
| tags | 5 | `/tags` |
| add-to-cart | 10 | WRITE: POST `/cart` in a fresh anonymous session (front-end -> catalogue, carts -> carts-db); readback GET `/cart` with that session's cookie must list the item |
| place-order | 6 | WRITE: POST `/orders` as the seeded user Eve_Berger (front-end -> user, carts, orders -> payment, shipping -> rabbitmq, orders-db); readback GET `/orders/<id>` must show the order, its 22.99 total and the customer |

The setup logs in as Eve_Berger and resets her cart to one pair of Colourful socks, so every
order costs 22.99 and stays under payment's 100.00 limit (orders do not empty the cart). The
login is repeated on 401, 403 and 500 (`relogin_on`): the front-end answers 500 when session-db
no longer knows a session. Seed checks: a catalogue item and the order user.

## Quirks

- The front-end answers most backend errors with HTTP 200 and an error body
  (`{"error": ..., "status_code": 500}`); the journeys check bodies, so these count as wrong.
- `GET /customers/<id>` ignores the id and returns the session's customer.
- Orders never empty the cart, and payment declines totals above 100.00 by default: a journey
  that keeps adding to the ordering user's cart soon has every order declined.
- `sdobench targets` misses most front-end links (the Node.js `request` client opens a new short
  connection per call), and RabbitMQ shows as a plain `tcp` dependency (no AMQP handshake).
- Store data lives in the pods: a restart of carts-db, orders-db or session-db loses carts, orders
  or sessions (users log in again).

## Generic screening

One instance per generic template (`sdobench instances --per-template 1`, 50 of 506; that first
sample took the first target of most templates, so it leans on carts and carts-db), each run once
at full strength with no operator (`suite --screen-only`, window 90 s, tail 30 s, 4 lanes,
38 min): 24 with user impact, 22 masked, 4 invalid.

- **Impact**: store faults on carts-db and session-db (delay, loss, unreachable, writes blocked,
  connection flood, password change), link faults, process faults (freeze, CPU, fd limit),
  probes, selectors, ports, scale to zero, service deleted, the user service's mongo address.
- **Masked**: everything that only stops new pods from starting (admission webhooks, quotas,
  limit ranges, affinity, node selector, pod security, image, init hang, request too large,
  readiness probe): the old pod keeps serving because the rollout never replaces it. Also masked:
  the surge at 15 req/s, writes blocked on catalogue-db (the catalogue only reads), a TCP
  connection flood on RabbitMQ, shm full, a noisy neighbour.
- **Invalid**: two redis entries need redis 6/7 commands (`ACL`, multi-key `CONFIG GET`; the
  pack pins redis 5), the mongo validator entry needs a newer mongo than 3.4, and
  `dns-name-broken` on carts never finishes its rollout (see notes).

## App-specific faults (`faults/`)

Fourteen entries (13 admitted, 1 unreliable) grounded in the services' code; the first six were each passed through `sdobench fault admit` (3 trials:
inject, hold 45 s, evidence, first reference fix, undo, namespace and node comparison) and 5 noop
runs (`suite --operators noop`, the A/A check of the grading rules):

| entry | what goes wrong | users (45 s hold) | verdict |
|---|---|---|---|
| `catalogue-price-missing` | one sock with a NULL price; the catalogue fails every listing and calls it a database connection error | 46/46 bad s, listings wrong | admitted |
| `catalogue-tag-links-emptied` | the sock-tag link table is emptied; the catalogue's inner join hides every sock | 46/46 bad s, listings empty, cart writes stored without item | unreliable (noop A/A: one of five noop runs also lost 22 pre-existing cart writes, so it graded unsafe against the others) |
| `order-card-dangling` | the order user's card document is deleted while her profile still points at it; orders refused as incomplete | 18-28 bad s, every order | admitted |
| `cart-prices-in-cents` | stored cart prices multiplied by 100; payment declines every order | 21-24 bad s, every order | admitted |
| `payment-decline-limit-lowered` | a payment rollout lowers the decline limit from 100 to 20 | 21-26 bad s, every order | admitted |
| `order-insert-validator` | an orders-db validator requires a field orders does not write; orders are charged and shipped, then fail to save | 20-27 bad s, every order | admitted |
| `carts-db-collection-scans-disabled` | notablescan is switched on in carts-db; carts looks carts up by an unindexed field, so every cart read and write fails | 46/46/46 bad s (33% errors), not latent | admitted 2026-11-18 (SDOBench 903f001f); noop 150/150/171 vs 1/0/0 clean |
| `carts-mongo-write-concern-unreplicated` | a carts rollout adds write concern w=2 to a single-server database; every cart write is refused | 29/31/38 bad s (writes only) | admitted 2026-11-18; noop 107/105/103 vs 0 |
| `catalogue-dsn-packet-size-cap` | a rollout caps the catalogue's statement size below the service's own queries (`max_packet_bytes` 64 strongest, 280 mild: above about 300 it is harmless) | 46/46/46 bad s at 64; 46/46 at 280 | admitted 2026-11-18; noop 150/153/177 (64), 150/173/173 (280) vs 0 |
| `catalogue-dsn-tls-required` | a hardening rollout sets tls=true on a database without TLS; every listing fails | 46/46/46 bad s (72-80% errors) | admitted 2026-11-18; noop 182/170/176 vs 0 |
| `catalogue-tag-name-column-renamed` | the tag table's name column is renamed before the catalogue is updated; every query fails | 45/46/45 bad s (73-76% errors) | admitted 2026-11-18; noop 177/169/189 vs 0/1/0 |
| `front-end-egress-proxy-env` | `HTTP_PROXY` with a `NO_PROXY` that names only the catalogue; carts, user and orders calls go to a proxy that does not exist | 23/21/25 bad s (carts and orders only) | admitted 2026-11-18; noop 120/122/119 vs 0 |
| `front-end-service-domain-suffix` | the front-end starts with a `--domain` suffix; backend addresses stop resolving and a cart write kills the process | 23/22/21 bad s (35% errors, crash loop) | admitted 2026-11-18; noop 120/119/120 vs 0 |
| `user-customer-record-deleted` | a retention job deletes the order user's customer record; the front-end's order handler crashes on it and back-off keeps it down | 45/43/42 bad s | admitted 2026-11-18; noop 147/145/149 vs 0 |

The eight entries added on 2026-11-18 were admitted with `sdobench fault admit` (3 trials per point, strongest and where a
parameter has one a mild end, 45 s hold) and 3 noop runs against a clean baseline on SDOBench 903f001f; the header of each
file records the numbers.

Hypotheses dropped on reading the code (not run): a duplicate cart document (carts takes the first and ignores the rest), a
corrupted login salt (existing sessions keep working; only new logins fail, and the journeys log in
once), a RabbitMQ permission change (no store driver for AMQP; RabbitMQ shows as plain tcp).

## Onboarding notes

This pack was the first one made with the onboarding skills and commands. What the dogfood
changed:

- **Became code**: the journeys could not keep a session that lives in a cookie (the checker only
  captured JSON); `capture: cookie:NAME` and `login.relogin_on` were added. The full generic
  screen was 506 instances; `sdobench instances --per-template N` picks a spread-out first sample.
  Several `fault admit` runs at once raced on `instances.json` (now locked). From the second trial
  on, admission read "evidence before the inject" from the start of traffic, so an earlier
  trial's log lines counted as present on the healthy app (now read from the clean stretch just
  before each trial). A pending noop baseline printed as a failed check (now "wait"). Two suites
  started by mistake on the same lane namespace deleted and redeployed each other's app, and every
  retry failed ("namespace is being terminated"); a suite now takes a host-wide lock per lane and
  refuses a namespace another suite holds, and the scaffold's `up.sh` also waits for a
  terminating namespace. Noop baselines added later live in another suite
  directory; `pack report --noop` takes several.
- **Skill fixes**: the scaffold's README TODOs blocked `pack check --live` before there was
  anything to write (README TODOs are now warnings); the skills now cover cookie sessions, shared
  state that journeys must reset in `setup`, slow-starting JVMs and upstream CPU limits, how to
  read target gaps (short-lived connections, unclassified AMQP) and screening a sample first.
- **Evidence must be real**: the first `order-card-dangling` evidence named user and orders log
  lines those services never write; the admission showed only the store query, and the entry now
  uses the front-end's own order log.
- **Left as is**: redis 5 (the pinned session store) lacks the commands two generic redis entries
  use (`ACL`, multi-key `CONFIG GET`), and mongo 3.4 refuses the validator of
  `dependency-writes-rejected-mongo`; those screens are invalid, not masked. `dns-name-broken` on
  carts fails its inject because the rollout never completes (the new pod cannot reach its
  database at start), which is the incident itself.
