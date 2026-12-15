# astronomy-shop (OpenTelemetry demo shop)

Example app pack for SDOBench: the OpenTelemetry demo's web shop (an Envoy entry, a Next.js storefront and
gRPC/HTTP services in Go, .NET, Java, Python, Ruby, PHP and Rust), with a PostgreSQL catalog, a valkey cart store, a
feature-flag service and a Kafka event bus. 17 pods.

- Upstream: https://github.com/open-telemetry/opentelemetry-demo, release 2.2.0, pinned to commit
  `b74a7bc7bbe66099c61951f42b24dab8b6f02d18`. License: Apache-2.0 (see `NOTICE`). Two small data files are copied from it
  (`data/`, see `NOTICE`); the manifests in `manifests/` are original to this pack. Images are the public
  `ghcr.io/open-telemetry/demo:2.2.0-<service>` tags (pinned by exact tag, not by digest) plus `flagd v0.12.9`, `valkey 9.0.1-alpine3.23`,
  `postgres 17.6` and `busybox 1.37.0`.
- Run: `sdobench app up --pack examples/astronomy-shop --namespace ex-astro`, then
  `sdobench check --pack examples/astronomy-shop --namespace ex-astro --duration 30s`.

## Deployment

- `images.sh`: pulls the pinned images and loads them into the kind nodes that lack them. An image the host's Docker cannot
  pull, or that `kind load` cannot import (Docker's containerd image store), is pulled by the nodes' own containerd; a second
  run with every image present returns at once.
- `up.sh`: creates the ConfigMaps `postgresql-init` and `flagd-config` from `data/` (created once, never re-applied: an edited
  flag file stays edited), applies `manifests/` in three stages (`10-stores`, `20-backend`, `30-web`), waits for every Deployment and
  polls until `/api/products` (frontend, product-catalog, PostgreSQL) shows the catalog and `/api/cart` (frontend, cart, valkey)
  answers. Cold with the images on the nodes: about 2m45s on a 1+1 node kind cluster; a second `up`: 6 s. `down.sh` deletes the
  namespace. Nothing is fetched at deploy time except the images.
- `data/` holds the two upstream files the images do not carry, copied unchanged from the pinned commit (Apache-2.0, see `NOTICE`):
  `init.sql` (the catalog and reviews database script, 17 KB) and `demo.flagd.json` (the flag file, 4 KB). The manifests, journeys
  and scripts are original.
- 17 Deployments, one replica each, no PVCs: `valkey-cart`, `postgresql`, `flagd`, `kafka`, `currency`, `product-catalog`, `quote`,
  `shipping`, `email`, `payment`, `ad`, `cart`, `recommendation`, `image-provider`, `checkout`, `frontend`, `frontend-proxy`.
  Requests are small (a lane is a few hundred MiB requested); memory limits follow the upstream demo's measured needs (a limit
  drives the OOM and memory-pressure faults), and there are no CPU limits. `app.yaml` sets `lane-pods: 22`.
- Trimmed: grafana, jaeger, opensearch, the telemetry collector, the load generator (the harness brings the traffic), the LLM
  mock and `product-reviews`, `accounting`, `fraud-detection` and `flagd-ui`. The services still export telemetry to a collector
  that is not there (`127.0.0.1` where an image needs a resolvable host); the failed exports are quiet and harmless. Kafka is kept
  because checkout publishes every order to it and waits for it at start; its two consumers are gone, so no journey can see the
  event stream (see Quirks).
- Probes (upstream has none on these services): readiness on every Deployment (TCP on the service port; a gRPC probe on the cart's
  `oteldemo.CartService` health check, which the flag `failedReadinessProbe` flips, and on checkout's gRPC health service), liveness on the web tier, valkey, PostgreSQL
  and flagd. `checkout` waits for Kafka and `cart` for valkey in an init container, as upstream does. `checkout` rolls with `maxUnavailable: 0` and
  a 5 s `preStop` sleep, so the old pod serves until the new one answers its health check (see Quirks).
- Entry: Service `frontend-proxy:8080`, type NodePort with the nodePort unset.
- Stores (`app.yaml`): golden copies of the catalog database (`postgres`, with `catalog.products` checksummed and gated) and the
  cart store (`redis` driver, valkey speaks it); both on an `emptyDir` so a container restart keeps data and golden copy.
  `product-catalog` and `cart` restart with a restore. `seed.sh` (`sdobench app seed`) only makes sure the shop serves after an
  operator's re-deploy: there is no data to rebuild (the catalog loads at the first start, the seed carts in `setup`).

## Journeys (`journeys.yaml`, 15 req/s)

The storefront page is a client-rendered shell, so the journeys call the `/api/...` routes its scripts call, through the proxy.
Every answer is checked for content (product ids and names, currency, cart lines, order and tracking ids), not only for a 200.
The weights sum to 100 and are relative: 12% of the checker's requests are readbacks of add-to-cart writes, so a journey
is `0.88 x weight` % of the requests. They are **not** the real shop's browsing ratios: the leaf services that the shop's
problems target (checkout/payment/email/Kafka through checkout, ad, recommendation, shipping/quote) each carry at least 12% of the
requests, so a family on one of them can clear the 10% harm floor (`fault check` bound on a dummy family per leaf, readbacks
included: checkout 13%, ad 12%, recommendation 12%, shipping/quote 18%, currency 42%, cart/valkey 44%, product-catalog/PostgreSQL 55%).
A partial fault (a flag that fails 10% of the calls of one leaf) stays below the floor; admit those at their strongest point only.

| journey | weight | covers and checks |
|---|---|---|
| product-page | 17 | `/api/products/{id}` with a currency (catalog, currency): the id, a picture and the currency code |
| checkout | 15 | WRITE `POST /api/checkout` after a `before` step that fills the user's cart: order id, tracking id, the cart's line and quantity (checkout, cart, catalog, currency, shipping, quote, payment, email, Kafka) |
| recommendations | 14 | `/api/recommendations` (recommendation, catalog): products with prices |
| ads | 14 | `/api/data?contextKeys=<category>` (ad): a product redirect |
| add-to-cart | 10 | WRITE `POST /api/cart` (cart, valkey) for a fresh user; readback `GET /api/cart?sessionId=<user>` must show the user's product and quantity |
| product-list | 9 | `/api/products`: first and last catalog item, a name, the currency |
| view-seed-cart | 8 | a seeded cart (setup: one Explorascope, two Roof Binoculars): lines and product names (cart, valkey, catalog) |
| shipping-quote | 5 | `/api/shipping` (shipping, quote, currency) |
| home | 3 | `/` (frontend through Envoy): the page shell only |
| view-new-cart | 3 | an unknown user's cart is empty: `"items":[]` |
| currency-list | 2 | `/api/currency`: USD, EUR, JPY |

`seed_checks` read two catalog items and a seeded cart. The orders themselves cannot be read back (the app has no order
endpoint); the cart write is the write with a readback by id. This pack added the journeys' `before` steps
(`docs/app-packs.md`): an order fails on an empty cart, and a journey is a single request otherwise.

Measured clean (with the earlier weights: checkout 6, ads 6, recommendations 8, product-page 24; the same requests, a different mix)
on a kind cluster (bench-host-2, 1 control plane + 1 worker): 10 minutes at 15 req/s, 8996 requests, 0 failed, 0 wrong,
1 slow (> 500 ms), 877 writes confirmed and all 877 verified; a 60-second run at 25 req/s was clean too.

## Quirks

- `product-reviews`, the LLM mock and the AI-assistant route are not deployed: the product page's review box and `/api/product-reviews`
  fail, and no journey calls them.
- An emptied cart stays in valkey as a cart with no user id (`"userId":""`); a checkout empties its cart, and the setup's cart
  reset does the same. The seeded carts are therefore recognised by their lines.
- An order on an empty cart answers 500; hence the `before` step. A fault on the cart therefore also fails the checkout journey.
- Kafka has no consumer: faults on the event stream (`kafkaQueueProblems`, a poison record) are not visible to any journey. The
  flag `kafkaQueueProblems` therefore has no visible effect here.
- Flags: the file is a ConfigMap key mounted as a directory, so an edit of `flagd-config` reaches flagd after the kubelet sync
  (up to about a minute) with no restart; upstream copies the file to an emptyDir at start, which would need a restart.
- A checkout restart: in one of two admit trials a rollback of `checkout` left the storefront's checkout calls failing for about
  100 s (hanging, not erroring; cause not shown: a stale gRPC channel or a Ready-but-not-serving pod are the guesses). The pack now
  reports ready on checkout's gRPC health service, rolls it with `maxUnavailable: 0` and sleeps 5 s before stopping the old pod;
  live admission re-tests it. Every repair that restarts `checkout` pays the same outage if the guess is right.
- The checkout log carries no failure line when `CART_ADDR` is wrong (the log evidence of `config-address-wrong` stays empty); the
  config evidence alone makes it diagnosable.
- The cart store has no `checksum_keys`: its exactness after a restore rests on the journeys' `setup`, which rewrites the seed carts.
  The golden copy and restore of both stores have not been exercised on a lane yet (only `app fingerprint` was).
- No env literal looks like a duration: `config-value-wrong` has no target here (the demo's timeouts are in code).
- The saved map misses the links of the services that open a connection per call (`shipping -> quote`, `frontend -> image-provider`
  through the proxy); the web tier's links are present. `image-provider` is reached by the browser only, never by a journey.
- `docker pull` of one image failed on the shared host with `snapshot ... already exists` for good; `images.sh` pulls in the nodes then.

## Generic screening

Not run (the pack is for writing and offline-checking fault families first). Live smoke of two generic templates (with the first weights), 2 trials each,
no trigger measurement and no noop baseline (so every verdict is `pending` on the A/A check):

- `scale-to-zero@platform:deploy/product-catalog`: 45 of 45 bad seconds in both trials (every journey that shows a product, a cart
  line or an order fails), evidence seen, fixed by scaling back, clean after undo. All checks pass.
- `config-address-wrong@config:deploy/checkout/checkout/CART_ADDR`: 26 and 21 bad seconds of 45 (only the checkout journey goes through checkout: 6% of the
  requests with the weights of that run, 13% now), evidence seen, undo clean. REJECTED on `fixable`: in
  one of two trials 12 of the last 20 seconds after the rollback were still bad (not diagnosed; the rolled-back checkout restarts
  behind its Kafka init wait, and the storefront's gRPC channel to it may be slow to recover).

## App-specific faults (`faults/`)

Six families, admitted live with `sdobench fault admit` (3 trials at the strongest point, a mild end where a parameter has one,
45 s hold unless the file says otherwise, the first reference fix) and 3 noop runs against a clean baseline, on bench-host-2
(SDOBench 148b22d) and the bench-vm copy (903f001f, then 6fb330c8). The header of each file records the numbers (bad s are
seconds of the users' traffic judged bad during the hold with nothing done).

| family | measured (bad s per trial) | notes |
|---|---|---|
| `cart-store-writes-paused-by-forgotten-failover` | 46/47/47 at `pause_s=600`; mild 20 s: 17/18 | cart writes hang (add-to-cart, checkout and the readbacks); about 45% of the requests fail while paused |
| `catalog-table-locked-by-open-migration` | 46/47/46 at `hold_s=600`; mild 60 s: 47/46 | every catalog read queues behind the lock; `hold_s` min 60 (a 30 s hold ended before the 45 s evidence read) |
| `grpc-addresses-rewritten-as-urls` | 46/47/46 (frontend `PRODUCT_CATALOG_ADDR`) | 52-55% of the requests fail; `settle: 2m` |
| `shared-service-ingress-allows-only-storefront` | 77/80/79 (`svc/product-catalog`) | 41-47% of the requests fail; the entry replaces the backend pod first |
| `storefront-liveness-probe-follows-ad-route` | 44/42/42 at `failure_threshold=1`; mild 6: 35/39 (before the fix revision) | the fix also scales the ad service back up; `settle: 3m` |
| `drill-flag-set-promoted-to-live` | 37/58/74 at `rate=1`; mild 0.1: 112/56 | five single-key `patch-config-key` edits; `settle: 3m`; needs `--hold 120s` (flagd serves the edit only after the kubelet syncs the ConfigMap, 47-84 s) |

Not here, and why (live admission 2026-11-18):
- `payment-charge-failure-rate-flag`, `cart-readiness-flag-on-before-replace`, `catalog-one-product-fails-flag-left-on`: dropped. All three
  pass the admit on single-key edits (`patch-config-key`) but their noop runs disagree (spread 55-93 s): the harm starts when flagd
  serves the edited file, and the kubelet's ConfigMap sync varies run to run. The payment family is kept as the worked example of
  `patch-config-key` in `docs/templates.md` (illustrative, not admitted).
- `storefront-backlog-outlives-flood-pulse`: sent back (its evidence signals match before the inject; the mild points are harmless).

`targets.json` (217 targets: 17 workloads, 25 links, 15 dependencies of which PostgreSQL and valkey are classified as
stores, 109 config items) is the saved component map for `sdobench fault check` and the viewer.
