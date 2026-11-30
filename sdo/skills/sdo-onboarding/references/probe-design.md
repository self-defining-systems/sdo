# Probe design

- A journey is what a user does: write something with a fresh unique name, then read it back exactly through the
  route a user reads, including the background effect (wrap that read in `traffic.Eventually`, or return `NotYet`). Read journeys check exact content of
  fixtures Setup made, and one step lists records users already have. Each invariant checked on fixtures
  is also checked, read-only, on a sample of users' records: a fault in users' data (one record lost, read-only,
  renamed, archived or rewritten) never touches fixtures. Per journey on a data store, list the top-level records
  users see first (`ReadsExistingRecords`, `SaveJSON` of the list), `SampleSaved` one, and read it as users do: its
  detail, its children, and the reference or tree reads (branches, the default branch's tree, attachments). Address it
  by the path or name users use where the application takes both, so a broken rename or route shows. One sampled
  record per iteration bounds the load; pick by that rule, never by name. Writes stay on fixtures (the SDK refuses a
  write to a sampled record); with `Test writes: shared`, write to users' records only where the write leaves no trace.
- Write values the size and shape users write: free text (titles, descriptions, comments) comes from
  `traffic.Text(prefix, max)`, with max the field's own limit read in the source or schema (a column size, a
  validation rule), never a guess; it reaches the limit and carries pasted identifiers and non-ASCII letters. The
  read back compares with what was sent (`JSONEquals("title", "{t}")` for param `t`), never with a value saved from
  the write's answer, which may already be cut or rewritten. Before cleanup, read one write again with
  `traffic.Later(read, 5*time.Second)` and the same checks: users come back to their records, and a rewrite seconds
  after the answer (a hook, a job) passes an immediate read. The goal's `Test writes:` line says whose data probes act on:
  `own` (the default) means probe accounts and probe records only; `shared` also allows users' own records and
  the accounts the goal names, so a fault that hits only users' data is seen.
- Real clients have their own identities (an integration's account and token, a CI system's key, a sync job's
  service account). A credential that expires, an account deactivated or a token that loses a scope fails those
  clients while every probe account stays healthy. Find them in the goal, the deployment's configuration (Secret and
  env names, never values) and the accounts the live application shows in use besides the probes'; list them under
  `client_identities` in the map (or `no_client_identities: <why>`). Check each read-only in a step marked
  `.ChecksIdentity(name)`: what the application shows of it (account active; credential valid, unexpired, the scopes
  it has now) through a read the probe identity may make. Never rotate, extend, create or revoke it, and never sign in
  as it. Where no read shows its state, give a probe identity of the same kind and scopes one call per scope, and
  set `unchecked: <why>` on the identity.
- Cover each way in (API, other protocols, sign-in) and each store or component on its path, refused access as well
  as granted access where the journey is about permissions.
- Several journeys fit in one scenario only when they share data; a scenario has at most 8 steps. Prefer one request
  that checks more over two.
- Two probers may run it at once, beside real users: name every object per iteration, look up by id or marker,
  never assume a list is yours or a fixture is the only one. Writers that contend share one identity per journey.
- Clean up in the same iteration, in an order the application allows while its background work runs. SDO reads a
  DELETEd path back itself; any other cleanup ends with a read that shows the data gone (404, or absent from the list). A delete answered 2xx may only schedule
  the removal (delayed deletion, trash, soft delete): use the application's remove-for-good path, and accept only
  success or not-found, never a refusal. Data that cannot be deleted stays one fixed object (`idempotent-write`, no `Unique`), or is bounded and noted.
- Probes must not accumulate data. Prefer writing into fixed fixtures the setup made, idempotent by name (update a
  field, push to the fixture's own branch), over creating and deleting an object every iteration. Where a journey must
  create (create is what it tests), give every per-iteration object a prefix no fixture shares (`Unique("sdoprobe-p-")`
  beside `sdoprobe-fx-` fixtures) and declare a `Sweep`: a list of that kind, oldest first, and the delete of one by
  `{sdo.sweep-id}`. After each iteration SDO removes up to 2 of the scenario's leftovers older than 3 iteration
  timeouts, so a cleanup a fault broke, or a restarted prober, never leaves data behind for good. Nest per-iteration
  objects and fixtures under one probe group or namespace, never at the top of lists users see.
- A cleanup can fail while the application is faulted. SDO still runs the later cleanup steps and retries the failed
  rest later, with the values the iteration saved, so make every cleanup step safe to repeat and order independent
  deletes so each one can run alone (a child, then its parent).
- SDO tells the monitor's failures apart from users' (`monitor_degraded`): a setup step refused with a 4xx, or a
  journey step's 4xx naming a limit after the probe's own cleanups failed, is an invalid sample, never a failed user
  test. Keep sign-in and other user-path checks in Steps, where a refusal is the users' failure too.
- Probe data left behind must never change what users see. The read of records users already have lists the way a user first
  sees them (default order, first page, no filter that hides other people's records) by a member that shows names,
  so probe records left behind show up there and the healthy run turns red.
- Keep probe work small: few concurrent heavy writes, small objects, low-cost reads.
- Stay under the application's rate limits: one probe user sends every scheduled request, around the clock. Read the
  limits in its docs or settings, and keep endpoints limited per user per minute out of probes: test or trigger buttons,
  admin actions, token minting, repeated sign-in. Probe the effect through the path users take instead. A 429 pauses
  every probe of that target, so one limited request blinds them all, and once the probes have run clean at their
  schedule a 429 at that schedule fails every user test of the target and pages.

## Coverage gaps

`onboarding journeys` (also `--plan`) marks a journey `coverage-gap` when its probes leave out what real users
exercise, read from the steps. Close each as its line says; one scenario can close it for several journeys. Only
where it cannot apply, record why in the map: `reasons: [{item: <gap>, subject: <journey>, reason: <why>}]`.
- `real-data`: the journey's path holds data, but its probes read only their own fixtures (see the first bullet above).
- `user-content`: its probes write generated values but no `traffic.Text`.
- `delayed-read`: its probes write but never read a write again with `traffic.Later`.
- `real-identities` (whole application): the map lists no client identities and gives no reason, or a listed one has
  no `.ChecksIdentity` step and no `unchecked` reason.

## Budget and cadence

Omit `sampleInterval` and `ratePerSecond` to use the 30 s detection target. The human goal can override it
with a line such as `Detection target: 45s`. Go reserves time for confirmation and samples each scenario
once per remaining interval, within 10–120 s. Explicit workload fields override their defaults.
Check the worst detection time and the requests/s cap with `onboarding journeys --plan`.
Give each scenario one home workload. Spend remaining budget on the most used journeys, adding faster workloads
for core paths when their planned time is too long.
- Leave `maxLatency` out: after install SDO sets it from the soak to three times the slowest healthy run, at least 1 s.

## Checks

| Command | When |
|---|---|
| `sdo-operator onboarding journeys --repo DIR --namespace NS --plan` | first, and after each map or workload edit (no cluster) |
| `sdo-operator onboarding journeys --repo DIR --namespace NS --only ID --quick` | after each edit of one probe: one iteration, each request and answer printed |
| `sdo-operator onboarding journeys --repo DIR --namespace NS --cadence` | once the probes pass, before you finish: every probe on its schedule for two minutes (rate limits) |
| `--only ID,ID`, with `--alter` for an altered-answers red | in the follow-up: every scenario SDO named red in one run (judged at once; each run pays the build and probe-user setup) |
| `sdo-operator onboarding check --metrics --repo DIR --namespace NS` | once, when a request counter is mapped |

Every run but `--quick` also runs `memory check` (red `memory-check` lines), so it needs no separate call. SDO runs
every probe's repeatability, concurrency, cleanup and altered-answer checks after the session.

## SDK details

- Dotted JSON paths and `field`s name keys and indexes (`data.items.0.id`); `""` is the whole.
- Paths, `WithJSON` bodies, `JSONEquals` and `ExactSet` fill `{key}` from State (query and form values take
  `FromPrevious`); `Contains` and `Each` use their text and pattern as written.
- State holds only what `SaveJSON`, `SaveCookie` and `FromSeedPair` stored this iteration. A generated value
  (`Unique`) is not kept: save it from the answer to use it in a later step.
- `Eventually(read)` sends a GET again while its checks fail with an answer below 500, until they pass or the
  `iterationTimeout` nears; a custom `Check` returns `NotYet` for the same.
- `ReadsExistingRecords` requires every member's `field` to match `pattern` and passes on an empty list; a member
  that contains the scenario's Marker is the probe's own.
- Go infers `read` (only GET, HEAD or `Reads`) and `write-with-cleanup` (a write and Cleanup). Declare
  `idempotent-write` (no Cleanup, no `Unique`) and the effect of any scenario with a custom Endpoint: Go sees a
  custom Endpoint only through the request its Build returns, so keep steps that save ids declarative.
- Every write of a write scenario carries its Marker (path, body, query or a header; a parameter the application
  ignores is fine), or names a record a marked write saved.
