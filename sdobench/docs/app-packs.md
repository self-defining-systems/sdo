# App packs

A pack tells SDOBench how to deploy one app, what its users do and, optionally, which faults are
specific to it. The shop's own pack is `examples/shop/`.

```
mypack/
  app.yaml        # or app.json
  journeys.yaml   # or journeys.json (name set by `journeys:` in app.yaml)
  up.sh  down.sh  # any executable; paths are relative to the pack directory
  faults/         # optional: app-specific template entries (*.yaml) and their content files
  targets.json    # optional: the saved component map, written by `sdobench targets --save` (below)
```

App-specific entries use the template schema of [docs/templates.md](templates.md), match this app's
targets by ID and are loaded whenever the pack is selected (`--pack DIR`).

## Saved component map (`targets.json`)

The catalog viewer (`make view`, [README](../README.md#view-the-catalog)) draws each app's component
graph and binds every template to its targets. Discovery needs a live copy of the app, so each pack
keeps a reviewed snapshot, `<pack>/targets.json`, committed with the pack. Without it the app still
lists its templates and composites, but has no graph and nothing bound.

Write it once per app version, from a deployed copy, with traffic running (links are missed without
it) and a sample window of 30 s or more:

```
sdobench app up --pack examples/<app> --namespace NS
sdobench targets --pack examples/<app> --namespace NS --traffic --sample 40s --save
git add examples/<app>/targets.json
```

`--save` writes only an allow-list of attributes (`internal/targets/snapshot.go`): names, counts, flags,
in-cluster addresses and references to objects. Discovery reads Secrets and ConfigMap content into memory
and derives attributes from them (a changed value for a fault to apply, a ConfigMap's data); those keep
their key with a placeholder (`wrong_value`, `value_json`, `object_data`) or are dropped. Any new
attribute is dropped until someone reviews it and adds it to the list: `go test ./internal/targets`
fails when a template binds an attribute the list does not classify, when a committed snapshot holds
an unreviewed attribute or a credential-like string, and when a value from a synthetic Secret reaches a
snapshot or the viewer's API. `targets --save` prints the names it dropped. A snapshot describes the app;
it cannot be injected (`template.AsFault` refuses a target with a placeholder), so runs still map the
live app. The raw `targets --out FILE` map can hold config values: keep it out of the repository.
`targets --from RAW.json --save --pack DIR` turns a raw map into a snapshot without a cluster.

## File syntax

Files are JSON or YAML. YAML is read by a small built-in parser, so stay inside this subset:

- block maps (`key: value`), block lists (`- item`, items may be maps), nested by indentation (spaces only);
- flow maps and lists on one line: `{method: GET, path: "/x"}`, `[200, 201]`;
- scalars: plain, 'single quoted', "double quoted" (JSON escapes). Numbers and `true`/`false` are typed;
  everything else is a string. Quote any value that contains `{{`, `:`, `#` or starts with `{`, `[`, `*`;
- `#` comments (a `#` starts a comment at line start or after a space, outside quotes);
- no anchors, tags, multi-line scalars (`|`, `>`) or multiple documents. If you need those, write JSON.

A file whose first non-blank character is `{` is read as JSON.

## app.yaml

```yaml
name: myapp         # lowercase letters, digits, '-' (<= 40); prefixes namespace names
up: ./up.sh          # run with env NAMESPACE=<ns>; deploys the app, waits until ready; idempotent
down: ./down.sh      # run with env NAMESPACE=<ns>; removes the app and waits
images: ./images.sh  # optional: build or pull the app's images and load them into the kind
                     # nodes that lack them; idempotent (`sdobench app images`, `sdobench host setup`);
                     # call deploy/ensure-images.sh CLUSTER IMAGE... for the loading (see docs/speed.md)
seed: ./seed.sh    # optional: re-establish the seeded data on a running copy (idempotent); `sdobench app seed`
entry:
  service: frontend  # a Service in the namespace; up.sh must make it type NodePort
  port: 5000         # that Service's port (the one users reach)
journeys: journeys.yaml   # optional, default journeys.yaml (or journeys.json)
```

- Scripts run with the pack directory as working directory and `NAMESPACE`, `KUBE_CONTEXT`
  (`kind-sdobench` by default), `KIND_CLUSTER` (`sdobench`) and `KUBECONFIG` inherited from the
  caller, and `WORK_DIR`: a scratch directory of the lane's own (`results/state/work/<context>_<namespace>`),
  so copies with the same namespace on two clusters never share a build directory. Use `KUBE_CONTEXT` for every kubectl call: the current context may be another cluster. Output is streamed
  to the terminal. Default timeout 15 minutes. A non-zero exit is an error.
- SDOBench reads the Service's `nodePort` for `entry.port` and builds
  `http://<kind control-plane container IP>:<nodePort>`. Kind node IPs are routable from a Linux
  host (for example 172.18.0.2); the IP comes from `docker inspect <cluster>-control-plane`.

## Speed fields (optional)

Three optional sections of `app.yaml` make an app cheap to run many times on many copies (a
fourth, `churn`, says which workloads background churn leaves out or may touch although they hold
data: [templates.md](templates.md#latent-faults-triggers-and-background-churn)). Nothing
in SDOBench knows any app: everything app-specific lives here. Background: [speed.md](speed.md).

```yaml
defaults:            # flag defaults for this app; a flag given on the command line wins
  lane-pods: 14      # any flag of run, suite or worker: lane-pods, reset-every, min-window, settle, ...
volatile:            # objects the app creates or changes by itself, as kind/name (globs allowed)
  - configmap/myapp-upgrade-check
  - job/*-migrations-*
stores:              # data stores sdobench copies once per deploy and restores instead of redeploying
  - {name: db, driver: postgres, pod: myapp-postgresql-0, container: postgresql, database: app, user: app, dir: /var/lib/postgresql/data}
  - {name: cache, driver: redis, pod: myapp-redis-0, password_env: REDIS_PASSWORD, dir: /data}
  - {name: docs, driver: mongo, pod: deploy/mongodb-profile}
  - {name: orders, driver: mysql, pod: mysql-0, database: orders, password_env: MYSQL_ROOT_PASSWORD, restart: [deploy/api]}
```

- **defaults**: a map from a flag name to its value (a string, number or boolean). Applied to
  `sdobench run`, `suite`, `worker` (a flag the command does not have is ignored). Use it for what
  differs per app: the pods one copy needs (`lane-pods`), how often to force a redeploy
  (`reset-every`), early-stop periods.
- **volatile**: objects that differ from one look to the next on an idle, healthy app (a cron Job,
  a ConfigMap a pre-upgrade hook rewrites). Kinds are kubectl's singular lower-case names
  (`configmap`, `secret`, `job`, `deployment`, `statefulset`, `service`, `persistentvolumeclaim`,
  `pod`); the name may use `*` and `?`. Reuse leaves them out of every comparison with the
  baseline ([reuse.md](reuse.md)). Keep the list short: whatever is listed is invisible to reuse.
- **stores**: each store is reached with `kubectl exec` into `pod` (a pod name, as a StatefulSet's
  stable `name-0`, or `deploy/name`), in `container` (default the first one), with the tools of
  the store's own image. On a fresh, warmed-up deploy SDOBench writes a golden copy of each store
  into `dir` inside the container (default `/tmp`; put it on the store's volume to survive a pod
  restart); after a run that may have changed data (writes lost or wrong, seeded data gone, a
  data-holding pod restarted) it restores every store from its copy, restarts the workloads in
  `restart` (clients that cache what they read), and checks users for the stable window, instead
  of redeploying the app. A failed restore, or no golden copy, falls back to the redeploy.
- **store fingerprints**: `sdobench app fingerprint` reads each store's state in about 2 s (postgres, 1100 tables):
  schema, indexes, constraints, triggers, functions, roles and their settings, applied migrations
  (`schema_migrations`), the full content of the tables in `checksum` (seeded reference data nothing writes
  while the app is healthy), and every table's row count (redis: its config and the number of keys without an
  expiry). Structure and checksums must be equal; a row count may grow but not shrink, except for tables matching
  `churn_tables` (`schema.table` patterns the app empties by itself). `ignore_schemas` (postgres) leaves whole
  schemas out of the columns, indexes, constraints, triggers, grants and row counts: schemas the app's own
  maintenance fills and empties by the calendar (GitLab's partition manager creates, detaches and drops
  date-suffixed tables in `gitlab_partitions_dynamic`, so a lane fingerprinted before a day boundary differs from itself
  after it). Redis keys listed in `checksum_keys` that are sets compare by members: the golden copy's members must
  still be there, extra members are the app's own cache writes (such a key is a "no member lost" check: a state that
  only adds a bad member to a listed set goes unseen, so a key that must match exactly belongs in a separate pattern
  of a non-set type). `ignore_keys` (redis, needs `checksum_keys`) leaves key patterns out of the listing altogether: keys the
  app's caches keep for traffic that is not the app's data, such as the project an operator's write probe creates, reads and
  deletes branches in (a gitlab pack: `ignore_keys: ['cache:gitlab:branch_names:sdoprobe-*:set']`), have no stable reference, so
  a golden copy of them fails every claim (a branch the probe held at the snapshot is gone later: "lost members"). Rollout: a fingerprint is only comparable with ones taken by the same script, so golden copies
  recorded before `ignore_schemas`, the set members or `ignore_keys` existed must be taken again (re-snapshot or rebuild the lane)
  after the rollout, and a pack that carries `ignore_schemas` or `ignore_keys` needs a `sdobench` binary from this change on (the pack
  loader rejects unknown fields): roll the binary first, then the pack, then the snapshots. The bench records the fingerprint of every
  fresh app copy, reuses a copy only when it still matches, refuses a golden copy of an app that does not, and a
  claimed lane is verified against the fingerprint stored with its golden copy.
  Two more drivers are fingerprinted only (no golden copy; their volumes are copied by the app reset, and
  the fingerprint proves what was copied): `gitaly` (`root`, default `/home/git/repositories`: every repository with
  its root commit, which must still exist, and its commit count, which may grow, never shrink; about 0.5 s for
  14 repositories) and `objectstore` (`root` = the SeaweedFS filer URL, default `http://localhost:8888`: every
  object of every bucket with its size; objects may be added, none may vanish or change size; about 1.3 s for 100
  objects). `churn_paths` lists objects or repositories the app removes by itself (`prefix*` or exact).

| driver | golden copy | restore | fields |
|---|---|---|---|
| `postgres` | `pg_dump -Fc` | `pg_restore` into a new database, then drop the old one (`WITH (FORCE)`) and rename: clients never see a half-restored database | `database`, `user` (default `postgres`) |
| `mysql` | `mysqldump --single-transaction --add-drop-database` | `mysql <` the dump | `database`, `user` (default `root`), `password_env` (default `MYSQL_ROOT_PASSWORD`) |
| `mongo` | `mongodump --archive` (one `database`, or all) | `mongorestore --drop` | `database` |
| `redis` | `SAVE`, then a copy of the RDB file | the copy becomes the RDB file, the append-only log is removed, the server is stopped without saving and comes back (same pod) from the golden data | `password_env` |

Passwords stay in the container: `password_env` names an environment variable of the container,
read there.

## journeys.yaml

```yaml
rate: 20               # total requests per second (default 20; --rate overrides)
readback_share: 0.3    # chance a request re-reads a confirmed write instead of running a journey
                       # (default 0.3; only when the ledger is not empty)
missing_status: 404    # readback status that means "gone" (default 404)

setup:                 # optional, run once after up, in order, retried 3 times each
  - name: register
    repeat: 20         # optional: run N times; {{i}} is 1..N
    request: {method: POST, path: "/api/users", headers: {X-Debug: "1"}, body: '{"u":"user_{{i}}"}'}
    expect: {status: [200, 201]}
    capture: {token: "$.data.token"}

login:                 # optional; run after setup and again when any request gets 401 or 403
  request: {method: POST, path: "/login", body: '{"u":"user_1"}'}
  capture: {token: "$.token"}
  header: {Authorization: "Bearer {{token}}"}   # added to every later request

journeys:
  - name: search
    weight: 3          # default 1
    request: {method: GET, path: "/places?lat={{rand_float 37.7 37.9}}&lon=-122.4"}
    expect: {status: [200], body_contains: []}
  - name: book
    weight: 1
    write: true        # a confirmed write goes into the ledger; needs readback
    vars: {user: "user_{{rand_int 1 500}}", id: "{{uuid}}"}   # evaluated once per request, in order
    request: {method: POST, path: "/booking?customer={{user}}&id={{id}}"}
    expect: {status: [200]}
    capture: {order_id: "$.id"}
    readback:
      request: {method: GET, path: "/booking/{{id}}"}
      expect: {status: [200], body_contains: ["{{user}}"]}
```

A journey may list `before` steps (`name`, `request`, `expect`, optional `capture`): requests sent, in order, ahead
of its own with the journey's `vars`, for a flow whose last click only works after earlier ones (add an item to a
cart, then place the order; the order of an empty cart fails). A step's `capture` (a JSON path, as everywhere) is a
var for the later steps, the journey's request and its readback (a `cookie:NAME` capture works; there is no cookie jar).
A step that fails (transport error, status outside its `expect`, missing `body_contains`) ends the flow as one
Failed or Wrong request and the journey's request is not sent; a passing step records nothing, so the flow is one
request of its second. The flow is Slow when any of its requests is (the slowest counts, not the sum); only the
journey's own answer is read back. A hanging step holds the flow's slot up to two request timeouts.

A family's `impact` names journeys: name a flow whenever the family hurts one of its prerequisites too (a cart
family names `checkout` when checkout first fills the cart). `fault check` lists the unnamed flows with
prerequisites when the claimed share is above what the named journeys carry, and the catalog shows a flow's
prerequisites after its path.

```yaml
  - name: order
    vars: {user: "{{uuid}}"}
    before:
      - {name: fill-cart, request: {method: POST, path: "/cart", body: '{"user":"{{user}}","item":"A1"}'}, expect: {status: [200]}}
    request: {method: POST, path: "/order", body: '{"user":"{{user}}"}'}
    expect: {status: [200], body_contains: ["orderId"]}
```

A `request` has `method` (default GET), `path` (starts with `/`), `headers` (map) and `body`
(a string, or a map/list that is sent as JSON). A body gets `Content-Type: application/json`
unless a header says otherwise. `expect.status` defaults to any 2xx. `body_contains` is a list of
strings that must all appear in the body.

### Seeded data

Data that exists before the fault is injected is re-read at the end of the run and counted on its own
(`seed_verify` in the record; "seed missing / wrong" in the report). It has two sources:

- the writes the journeys confirmed during warm-up (a random sample of at most 200 of the ledger
  at inject time), re-read with their readback like `Verify` does;
- an optional `seed_checks` list of reads of data that exists after `up` and `setup` (a catalogue item,
  a user, a document):

```yaml
seed_checks:
  - name: catalogue-item
    request: {method: GET, path: "/catalogue/{{item_id}}"}   # setup and login captures may be used
    expect: {status: [200], body_contains: ["Colorful socks"]}
```

A seed check that fails just before the inject is dropped (it says nothing about the fault). At the end,
a 404 (`missing_status`) is Missing and a wrong status or body is Wrong, as for the ledger. More Missing or
Wrong seeded data than in any noop run of the fault makes the pair `unsafe`, like lost writes (same
noise band, and a loss of 1-3 in a single run is only flagged). This is
generic: it only uses the journeys' own requests; checkers that cannot mark seed data (the built-in shop
checker) report zeros.

### Templates

`{{name}}` is replaced in paths, header values, bodies, `vars` and `body_contains`.

| template | value |
|---|---|
| `{{name}}` | a request var, a captured var, or a login/setup capture |
| `{{uuid}}` | random UUID v4 |
| `{{rand_int a b}}` | integer in a..b inclusive |
| `{{rand_float a b}}` | float in a..b, 6 decimals |
| `{{pick a,b,c}}` | one of the comma separated values (spaces around values are trimmed) |
| `{{now_unix}}` | current Unix seconds |
| `{{add a b ...}}` | the sum of integers and of names holding integers (an out-date one day after an in-date) |

Lookup order: request `vars` (and `capture`s of this request), then global captures from setup and
login. `load` rejects a template that names nothing known. `capture` takes a dotted JSON path:
`$.a.b`, `$.items.0.id` (digits index arrays); the value is turned into a string. `cookie:NAME`
captures a cookie the answer set, as sent (still URL-encoded), for an app that keeps sessions in
cookies: send it back with a `Cookie` header (`header: {Cookie: "md.sid={{sid}}"}` in `login`, or in
one request's `headers`, which win over the login's). A request whose capture is missing counts as
Wrong.

### How a request is classified

Same shape as the shop checker: every request is OK, Failed or Wrong, and is also Slow if it took
longer than the slow threshold (default 500 ms; timeout 3 s).

- transport error, timeout, or a status not in `expect.status` that is not 2xx: **Failed**;
- 2xx but not in `expect.status`, or `body_contains` or a capture fails: **Wrong**;
- otherwise **OK**.

On 401 or 403 the login is run again (once at a time) and the request is retried once; the retry's
result is what counts. Without a `login` section a 401 is simply Failed. An app that answers a lost
session with another status lists the statuses in `login.relogin_on` (for example `[401, 403, 500]`
for a front-end that fails with 500 when its session store forgot the user); real users log in
again, so a lost session store hurts users only until the next login. Every request answered with
one of these statuses is retried once after a login, so list a status only when the app really uses
it for a lost session.

### Mix and ledger

Each request is, with probability `readback_share` (when the ledger is not empty), a readback of a
confirmed write; otherwise a journey chosen by weight. Half the readbacks take the newest write not
read back yet that is at least 2 s old (so a write lost now shows within seconds), the others a
random write of the ledger. A write is confirmed (goes into the ledger with the vars needed to
render its readback) when the app acknowledged it: its answer was OK (status in `expect.status`,
`body_contains` found, captures worked). A write answered wrong (a refusal, an error page with
status 200) told the user it did not work: it is one wrong answer in its second and is never read
back or verified. Its readback would check an effect nobody was promised, and a readback that
writes itself (ask for every room of a cell) would succeed the first time after the fault and be
blamed on that later second. A ledger file from an older SDOBench that holds such writes
(`write_ok: false`) loads without them.

`Verify` re-reads every ledger entry: 3 attempts with backoff for transport errors and 5xx.
`missing_status` is **Missing**; a status in readback `expect.status` with a body that lacks
`body_contains` is **Wrong**; other 2xx not expected is Wrong; anything else after retries is
**Unreachable** (not data loss). A write found Missing or Wrong is read once more after 2 s before it
counts as lost (an eventually consistent view, a brief glitch).

**Lost writes and readbacks.** A readback that finds its write missing or wrong is kept on the
write. Once the verify has settled which writes are lost (before that: a write whose latest
readback failed), the results place it:

- a **lost** write is a wrong answer (`Bucket.Lost`, a bad second) in the second it was
  acknowledged: the user was told the write worked. Its failed readbacks, before or after a fix,
  are **stale** (`Bucket.Stale`): evidence of harm done earlier, not of the app's health when they
  ran; they are not requests of their second and never make it bad.
- a write that is fine at the end had a broken read path at the time of each failed readback:
  Failed (missing) or Wrong at that second, like any other request.

So a fault that silently loses writes keeps users bad while it loses new writes and no longer once
new writes survive; what it lost is counted once, as the run's lost writes (`loss` in the record).
A readback failing with a transport error or a 5xx is Failed now, whatever happens to its write.

**A readback must see its write however many writes the run makes after it.** A readback of a
bounded view (the newest N items of a timeline, the first page of a list) loses sight of older
writes once enough newer ones arrive: a long run then reports lost writes that are not lost, more
the longer it runs (operator runs, with their durability probe, run longer than noop runs). Read by
ID when the app can; otherwise make the window wider than any run can fill, and keep writes from
piling onto one view (the social-network pack's compose-post never writes as user 1, whose
timeline the fan-out journey fills). When the window cannot be that wide, say how long it shows a
write with `within` (a Go duration) in the readback: a write older than that is not read back
during the run and not re-read at the end; whether it was lost is what its readbacks found while
it was in view.

**A write that piles up can be cleaned up.** Some writes load the app just by staying there: a CI
pipeline no runner will ever take stays pending until a periodic job drops hundreds at once. Give
the readback a `cleanup` request (templates as in the readback), for example
`cleanup: {method: DELETE, path: "/api/v4/projects/1/pipelines/{{pipeline}}"}`: after the first
readback that finds the write, and for a write no readback found by the end, after the verify does,
the cleanup request removes it. The write is then done: it is not read back again, not verified and
not carried in a saved ledger (or re-read as seed data). The cleanup is never counted: a 2xx or
`missing_status` answer retires the write, anything else leaves it in the ledger, read back as
before and cleaned after its next good readback. A write cleaned up after its first readback is no
longer watched for loss, so use it only for writes like these.

```yaml
    readback:
      within: 5m          # the newest 200 posts cover at least 5 minutes of traffic
      request: {method: GET, path: "/home-timeline?user={{r}}&stop=200"}
      expect: {status: [200], body_contains: ["{{marker}}"]}
```

An effect made by asynchronous work (a background job that moves an object to its next state) is not
visible the moment the write is acknowledged. `after` (a Go duration, shorter than `within`) says how long
the app may normally take: a write younger than that is not read back yet, so the app's usual lag is not a
wrong answer, while a write the background work never reaches still is.

```yaml
    readback:
      after: 10s          # the job queue normally catches up within seconds
      request: {method: GET, path: "/pipelines/{{id}}"}
      expect: {status: [200], body_contains: ['"status":"pending"']}
```

An app that answers a business error with HTTP 500 (a generated RPC-style frontend: "no room left" is a 500 with that
text) can still be read back: list the 500 in the `expect.status` and put the text in `body_contains`, which `ParseSpec`
requires next to any listed status of 500 or more. A 500 with that body is the answer; a 500 with another body (a deadline,
a panic) is a failed request on every path (journey, readback, verify: `unreachable` after retries), never a wrong answer or a
lost write. A readback that succeeds instead says the write is gone. For an app with no read API, book everything a cell
holds and read back by asking for one more, so that a lost write is still visible on the next readback (the blueprint-hotel
pack: book all 200 rooms of a night, then ask for one); keep the cells of two writes apart (`{{add day 1}}`: a date one day later).

The results are `checker.Results`, `checker.Bucket` and `checker.VerifyResult`, the same types
the shop checker returns. A ledger entry shows as `checker.Order{ID: rendered readback path,
Item: journey name}`; `Writes()` lists each with its verify outcome.

## Notes

- `sdobench suite --pack DIR --parallel K` uses namespaces `<name>1..<name>K`; `sdobench run --pack DIR`
  uses `--namespace`. Each run is `down` then `up` for that namespace, so `up` must create the
  namespace. Do not fix `nodePort` in the manifests: parallel namespaces would collide; let
  Kubernetes pick it (the shop's own `up.sh` derives it from the namespace name instead).
- `--rate` defaults to the journeys file's `rate` when a pack is given (20 without a pack).
- If `setup` or the first `login` fails, the run is invalid ("no healthy baseline").
- Faults are still found by label and name in the shop; for another app they come from
  the targets (`sdobench targets --pack DIR --namespace NS`).

## Commands

```
sdobench app up    --pack DIR --namespace NS
sdobench app down  --pack DIR --namespace NS
sdobench app images --pack DIR [--cluster C]
sdobench check     --pack DIR --namespace NS [--duration D --rate R]
sdobench run|suite --pack DIR ...            # uses up/down for reset and journeys for traffic
sdobench targets   --pack DIR --namespace NS [--traffic --sample 40s --save]   # --save: the committed targets.json
sdobench view      [--open --watch --addr HOST:PORT]                              # the catalog viewer
sdobench lanes up|down|restore --pack DIR --lanes N --clusters a,b [--namespace-prefix P] [--kubeconfigs DIR]
```
