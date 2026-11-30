# Application map format (version 1)

The map is one YAML block at the end of the architecture file (`.sdo/arch.md`), between these marker lines.
Go writes everything else in that file; leave it byte-identical. Use logical names only, never memory paths.

````markdown
<!-- sdo:application-map:begin -->
```yaml
version: 1
components:
  - name: orders-db                 # unique; use the workload name
    workload: Deployment/orders-db  # Kind/name from the manifest inventory
    services: [orders-db]           # Services from the inventory that select this workload
    holds_data: true                # losing its contents loses user-visible data
    data: {engine: postgres, role: authoritative}   # every data store; omit for stateless workloads
  - name: orders-cache
    workload: Deployment/orders-cache
    services: [orders-cache]
    holds_data: false               # refills from orders-db on a miss
    data: {engine: redis, role: derived, derived_from: [orders-db]}
  - name: web
    workload: Deployment/web
    services: [web]
    holds_data: false
  - name: orders
    workload: Deployment/orders
    services: [orders]
    holds_data: false
  - name: metrics
    workload: Deployment/metrics
    services: [metrics]
    holds_data: false
    unprobed: fire-and-forget push; no response reaches the user
edges:
  - {from: web, to: orders, evidence: [config, observed], source: web/config.yaml}
  - {from: orders, to: orders-db, evidence: [config], source: orders/db.go}
  - {from: orders, to: orders-cache, evidence: [config], source: orders/cache.go}
  - {from: web, to: metrics, evidence: [config], source: web/config.yaml}
operations:
  - id: place-order                 # writes: POST, PUT, PATCH, DELETE write unless `writes: false`
    entry: {service: web, port: 8080, method: POST, path: /orders}
    path: [web, orders, orders-db]   # entry component first
  - id: list-orders                 # a GET that writes says `writes: true`
    entry: {service: web, port: 8080, method: GET, path: /orders}
    path: [web, orders, orders-cache, orders-db]
probes:
  - {scenario: call-list-orders, kind: call, operations: [list-orders]}
  - {scenario: call-place-order, kind: call, operations: [place-order]}
  - {scenario: write-place-order, kind: write-read, operations: [place-order, list-orders]}
  - {scenario: later-orders, kind: read-later, operations: [list-orders]}
```
<!-- sdo:application-map:end -->
````

Rules the memory check enforces:

- Names are unique; components, workloads and Services exist in the inventory; edge ends and path entries are
  component names; `entry.service` is a Service of the first path component; `entry.method` is an HTTP method with
  an absolute `path`, or `EXEC` for an operation users run over SSH, whose `path` is the command name; every path component is reachable
  from the first through edges inside the path.
- `data.engine` is one of postgres, mysql, mongodb, redis, memcached, consul, other. `data.role` is
  `authoritative` (no `derived_from`) or `derived`: `derived_from` lists authoritative components, and a derived
  component has `holds_data: false`. For an engine SDO can read (all but other), Go installs a
  `store-state-<component>` health detector on the component's workload, unless a health detector already reads
  that store; do not author another.
- `evidence` is a non-empty subset of `[config, manifest, observed]`: `config` is the application source or its
  config files, `manifest` the rendered manifests (an env value, a ConfigMap entry, an image, a volume), `observed`
  the live application. `source` cites the file for config evidence, the object and field for manifest evidence,
  or says how you observed the call. A component may carry the same `evidence` list for what grounds its
  `holds_data` and `data`; omit it when the source declares them.
- Map the dependency edges of every workload, even to components no operation path lists (a registry, discovery or
  config service its Pods resolve peers or read settings from), and list in each `path` every component the
  operation reaches, stores included. A component on no path that a probed path's component reaches over edges
  counts as probed, so Go reads its store and dials its links as often as the path's. Paths that list only services
  therefore make everything behind them count, and Go can no longer favor what operations use.
- A probe's path is the union of its operations' paths. Go fills an empty scenario `DependsOn` from it (one
  Service per component); a `DependsOn` you set names at least one Service of every component on that path and no
  other Service.
- Go runs `call` scenarios in workload `probe-call`, `write-read` scenarios (a write side effect, at least one
  writing operation) in `probe-write`, `read-later` scenarios (read side effect, a data-holding component on the
  path) in `probe-read-later`. List a scenario in a workload file only to give it settings (`knownBroken`, an
  `slo`), and then only in the workload of its kind. Each scenario has one probe entry.
- Coverage: every component reachable from a user entry Service (exposed outside the cluster; else the entry
  Services of your operations) lies on the path of a probed operation that enters at a user entry Service, or the
  component carries `unprobed`, one line saying why no synthetic request can reach it (needing a login is not a
  reason: a scenario signs in as a probe user); every operation, writing ones too, is in a `call` probe (a
  write-read probe does not count). Write-read and read-later coverage is advice (a note). An operation broken
  in the application as deployed is covered by a probe whose workload scenario is declared `knownBroken`
  (`knownBroken: {reason: <one line>, failsWith: ["404"]}`); at most half of the operations may be.

- Client identities: `client_identities: [{name, kind, evidence, unchecked?}]` lists the accounts, API tokens and keys
  the application's real clients use, by name, never a credential (`evidence`: goal, config, manifest or observed);
  `no_client_identities: <why>` when there are none. Each is checked by a probe step marked `.ChecksIdentity(name)`.

Entries, observe pointers and reasons for a component that counts no requests:
[worked example](request-metrics.md). A journey's coverage gap from `onboarding journeys` (`real-data`, `user-content`, `delayed-read`) takes a
reason whose subject is the journey ID: `reasons: [{item: real-data, subject: <journey>, reason: <why>}]`.

## Seeded map

When the architecture has no map, Go seeds one from the rendered manifests, all with evidence `manifest`: one
component per workload, store roles by well-known image (`holds_data` from the engine or persistent volumes), edges
from env values and ConfigMap entries that name a Service address, and no operations or probes. A call whose
address only a Secret holds is listed above the map as a possible edge (from the env var, Secret and key names,
never the value): confirm it live and map it. The entry
candidates above the map list exposed or uncalled Services with the workload's health endpoints. Start from the seed:
drop components that are not part of the app, fix roles and edges, add the operations and probes. With source,
confirm each entry against it. Without source, use the manifests, what you know of well-known software and the live
application (routes, connections, logs): keep `manifest` or `observed` evidence and never claim `config`.

## Procedures

`procedures` (optional, after `probes`) lists the operations procedures the application itself ships: admin CLI
tasks, self-checks, maintenance commands and Jobs its docs or source describe. Responders and playbooks reach for
them before hand-made changes, and run a `check` one as diagnosis evidence.

```yaml
procedures:
  - id: orders-check                  # unique logical ID
    component: orders                 # runs in this component's workload
    container: app                    # container of its Pods
    command: [orders-admin, check, "--scope={{scope}}"]   # argv; {{name}} is a declared parameter
    params:
      - {name: scope, type: string, pattern: "[a-z]+", default: all}   # type string|int|bool; required: true
    effect: check                     # check (read-only) | repair (idempotent) | data (changes records) | long
    verify: exits 0 and prints no errors   # optional: how to tell it worked
    timeout: 2m                       # optional, at most 5m
    source: docs/operations.md        # file, doc or manifest object that declares it
  - {id: orders-migrate, job: Job/orders-migrate, effect: data, source: "manifest Job/orders-migrate"}
```

A procedure runs in a component (`component`, `container`, `command`) or re-creates a Job of the inventory from its
template (`job`, no command or params). Every placeholder names a declared parameter and every parameter appears in
the command; a string value without `pattern` is one plain word. Go seeds each Job of the manifests with effect
`long`: correct the class, and add the procedures only source and docs reveal.

### Probe identity

When probes must sign in and the application has no self-service sign-up that yields a usable account (an
operator creates accounts, or sign-up waits for admin approval), mark one procedure `probe_identity: true`: a
command the application ships that makes sure a **non-admin** user exists, can sign in and has the password it
reads from stdin (one line). SDO derives a password per user name itself, runs the procedure once per user when
a probe first needs it, and gives the password to the probe; it never reads an application Secret.

```yaml
  - id: probe-user
    component: admin-tools            # a component whose container has the admin CLI
    container: tools
    command: [app-admin, users, ensure, "--username={{username}}", --password-from-stdin]
    params:
      - {name: username, type: string, pattern: "sdoprobe-[a-z0-9-]+", required: true}   # the only parameter
    effect: data
    timeout: 3m                       # default 2m; an admin CLI may boot slowly
    probe_identity: true
    source: docs/admin.md
```

- For token APIs, set `returns_token: true` and print only the user's API token on stdout (one line).
  Return the same valid token on repeated calls, including after a prober restart. In the scenario use
  `traffic.ProbeUser{Name: "sdoprobe-reader", Token: "token"}` and send `{token}` directly in a header.
- Create the user through the application's own user-creation path (its admin CLI, service or API), never by
  writing its records directly: a raw write skips links the application maintains (memberships, tenancy) and the
  user signs in but its own resources can be missing from list and feed answers, differently per release.
- Exactly one parameter, a required string `username`; never a password parameter (argv reaches audit logs).
- Idempotent: create the user when absent, approve or unblock it, set the password, never grant admin. Leave a
  user whose password already matches untouched (some frameworks end every session on a password reset), and
  exit nonzero on failure. A command that takes code inline must read stdin itself (for example
  `STDIN.gets` / `input()`); confirm it live once with a throwaway name.
