# Example app catalog

Each directory is an app pack (format: `docs/app-packs.md`) that `sdobench app up|down`, `check`, `run`
and `suite` can drive with `--pack examples/<app>`. Each README gives the upstream source, license and
pinned version, how the app is deployed, its journeys and known quirks. Every pack also runs the 69
generic templates and 8 decoy templates in `templates/` and the generic composites in `composites/`;
the counts below are the pack's own app-specific fault families (`faults/*.yaml`) and composites
(`composites/*.yaml`).

| pack | families | composites |
|---|---|---|
| `shop/` | 2 | 1 |
| `hotel-reservation/` | 26 | 2 |
| `blueprint-hotel/` | 1 | 0 |
| `social-network/` | 22 | 2 |
| `gitlab/` | 52 | 20 |
| `train-ticket/` | 8 | 0 |
| `sock-shop/` | 14 | 0 |
| `astronomy-shop/` | 6 | 0 |
| **total** | **131** | **25** |

- `shop/` - a tiny Go shop (source in `app/shop`): an api with 2 replicas, a worker, Postgres and Redis; the built-in default pack, with a bad build and a latent missing-timeout bug as its app-specific faults.
- `hotel-reservation/` - DeathStarBench hotelReservation: Go/gRPC, 24 pods, MongoDB with PVCs and memcached (about 1 GiB).
- `blueprint-hotel/` - Blueprint's hotel reservation (same domain as `hotel-reservation`, a different build): Go/gRPC services that all read one shared `rpc` ConfigMap (timeouts, retries), HTTP frontend, MongoDB and memcached, 17 pods; the testbed for metastable retry-storm families (pulse steps).
- `social-network/` - DeathStarBench socialNetwork: Thrift services, nginx gateway, 27 pods, no persistent storage.
- `gitlab/` - GitLab (upstream Helm chart 10.5.4, pinned) with PostgreSQL, Redis, Gitaly and an S3 store; REST API journeys with issue and commit readback (about 8 CPUs / 20 GiB, about 9 minutes cold). `releases/` holds the same pack at 8 other chart releases, `9.11.4` to `10.6.1` (`--pack examples/gitlab/releases/<version>`).
- `train-ticket/` - Train Ticket: 46 Java services plus Nacos, RabbitMQ and MySQL, 49 pods (about 16 GiB, bring up alone).
- `sock-shop/` - Sock Shop: Go, Java and Node.js services, MongoDB, MySQL, Redis and RabbitMQ, 14 pods; onboarded with the `onboard-app` skill (public images, original manifests).
- `astronomy-shop/` - OpenTelemetry demo shop: Go, .NET, Java, Python, Ruby, PHP services behind an Envoy entry, PostgreSQL catalog, valkey cart, flagd, Kafka; 17 pods, public images by tag, original manifests, saved `targets.json`.
