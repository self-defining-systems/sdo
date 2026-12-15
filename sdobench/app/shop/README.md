# shop

Separate Go module (`app/shop/go.mod`, may use a Postgres driver and Redis client).
One binary or two (api + worker); a later agent builds it. Follow this spec exactly.

## API

- `POST /orders` with JSON `{"item": string, "qty": int}` returns 201
  `{"id": string, "item", "qty", "status": "new"}`. 201 means the order is stored
  durably in Postgres.
- `GET /orders/{id}` returns 200 `{"id","item","qty","status"}`. Status goes
  `new` -> `shipped` (set by the worker), never backwards. Reads try Redis first.
  Redis is a soft dependency: if Redis fails, fall back to Postgres.
- `GET /healthz`: the process is alive.
- `GET /readyz`: the process can reach Postgres.

## Deployment shape

- api: 2 replicas, label `app=api`. Service is NodePort, default 30080.
- worker: 1 replica, label `app=worker`; polls for `new` orders and marks them `shipped`.
- Postgres: StatefulSet with a PVC, label `app=postgres`.
- Redis: Deployment, label `app=redis`.
- Namespace defaults to `shop`. The kind cluster maps host ports 30080-30089 to the
  same NodePorts on 127.0.0.1.
