# GitLab example pack

GitLab 19.5 (app v19.5.3) from the upstream Helm chart `gitlab/gitlab` **10.5.4**, with app-owned
datastores. Upstream: https://gitlab.com/gitlab-org/charts/gitlab (MIT). See `NOTICE`.

## What is deployed

`chart/` is an umbrella chart (`gitlab-pack`); `up.sh` fetches the pinned upstream archive (`pins.json`: URL and
sha256; cached under `$SDOBENCH_CACHE` or `~/.cache/sdobench/gitlab`, verified on every run, never committed),
unpacks it as the `gitlab` subchart next to ours and runs `helm upgrade --install gitlab` into `$NAMESPACE`.

| piece | origin |
|---|---|
| webservice (puma + workhorse), sidekiq, gitaly (StatefulSet + PVC), gitlab-shell, toolbox, exporter, migrations Job | upstream chart, unmodified |
| PostgreSQL 17, Redis 7.4 (password), SeaweedFS S3 (buckets created by an idempotent Job) | `chart/charts/*`, fixed object names (`gitlab-postgresql`, `gitlab-redis`, `gitlab-objectstore`), images pinned by digest |

The toolbox's `backup-utility` gets an s3cmd configuration for the `gitlab-backups` bucket (Secret
`gitlab-backup-s3cfg` from the objectstore chart, `gitlab.toolbox.backups.objectStorage.config` in the values), so
GitLab's own backup and restore work as documented. The upstream chart no longer bundles PostgreSQL, Redis or MinIO, hence the app-owned ones. Off: ingress,
cert-manager, registry, KAS, runner, Prometheus, Zoekt, OpenBao, AI gateway. One replica everywhere except the webservice, which runs two (the upstream default; its readiness probe is upstream's too).
Credentials are synthetic (`values-sdobench.yaml`).

Entry: the webservice Service `gitlab-webservice-default:8181` is a NodePort (nodePort unset, so parallel
namespaces work). No ingress controller or cluster prerequisite is needed; the default `standard` StorageClass
and outbound access to `registry.gitlab.com` and Docker Hub are.

## Bring-up and seed

`up.sh` waits for `helm --wait`, then for `/-/readiness` (asked from inside the webservice pod: it is only served to
local addresses), creates an admin personal access token for `root` with `gitlab-rails runner` in the toolbox pod
(fixed synthetic value, also in `journeys.yaml`; the OAuth password grant is not available in this GitLab),
checks the API, and seeds projects `root/fuzz-1..3` (README, 3 issues each), one open merge request in
`root/fuzz-1` and branch `ci` of `root/fuzz-1` with a one-job `.gitlab-ci.yml`. Everything is skipped when it exists, so a second run is an upgrade.

Measured on a 3-node kind cluster (1 control plane, 2 workers, maxPods 250), warm image cache: cold `app up`
about 9 minutes (helm install 5.3 minutes: migrations and image pulls), warm `app up` (nothing changed) 83 s.
The script timeout of SDOBench is 15 minutes, so a first run on a slow registry link may need a second `app up`
(idempotent).

## Snapshot

A new copy starts from the seeded state of an earlier fresh deploy instead of migrating and seeding again
(`snapshot.sh`, called by `up.sh`; `SDOBENCH_SNAPSHOT=off` turns it off). After a fresh install whose readiness,
token and seed succeeded, `up.sh` waits until Sidekiq is idle and saves, under
`$SDOBENCH_CACHE/gitlab/snapshots/<key>/`: the Gitaly repositories (tar), then PostgreSQL (`pg_basebackup`), the
Secrets the chart's shared-secrets Job generated (whole objects with their field manager, file mode 0600; values
are never read or printed) and the two PVC objects (without binding or node). The key is a sha256 of `up.sh`,
`snapshot.sh`, `PROJECTS` and `helm template` of the assembled chart in the target namespace, so any change of the
pinned chart, our charts, the values, an image reference or the namespace is a new key.

A new namespace (no release, no PVC) with a usable snapshot (every file matches its sha256, saved less than 24 h
ago: seeded objects carry the snapshot's dates) is restored before `helm install`: the Secrets (the Job then only
relabels them, as on a re-apply, so the rails, Gitaly, shell and workhorse secrets match the restored database and
repositories), the PVCs, and their data through one short-lived pod per claim (archives checked again inside the
pod; the database is recovered there and shut down cleanly, so the app's PostgreSQL starts as after a normal stop);
the restore pods and their events are removed. Then the normal install runs; the migrations Job finds the schema
current. The restored copy must pass the same checks as a fresh one with nothing left to create (the token works,
every seeded project, README, merge request and the `ci` branch exist); otherwise, or when any restore step or
`helm --wait` (270 s) fails, the snapshot is dropped, the namespace removed and the copy deployed fresh in the same
`up.sh` (or, after 6 minutes, `up.sh` fails so the caller's retry deploys fresh), which saves a new snapshot. Not copied: Redis
(caches and queues; it starts empty) and the object store (a seeded GitLab keeps nothing there; save checks every
bucket is empty, and the bucket Job makes them again). Known differences from a fresh deploy: PostgreSQL logs
"database directory appears to contain a database" instead of `initdb`, the migrations Job has nothing to migrate
(its partition sync adds the next empty id-range partitions, 18 tables, as any later run of the Job does), the seeded
objects' dates are the snapshot's, and the generated Secrets are created a few seconds before the release.

## Other releases

The pack deploys chart 10.5.4 (`pins.json`). `releases/<version>/` is the same pack at another upstream chart release:
its own `pins.json` and, for chart 9.x, a `values.yaml` overlay applied after `values-sdobench.yaml` (9.x still
bundles Bitnami PostgreSQL and Redis under the pack's object names, so the overlay sets `gitlab.postgresql.install`
and `gitlab.redis.install` to false; chart 10.0 removed them). Everything else is the pack's own through symlinks
(`app.yaml`, `faults/`, `journeys.yaml`); its `up.sh`, `down.sh` and `images.sh` are `releases/variant.sh`, which
runs the pack's script with `GITLAB_PINS` and `GITLAB_VALUES` set. Use one as the pack directory, e.g.
`--pack examples/gitlab/releases/9.11.4` (a lanes spec: `"app": "examples/gitlab/releases/9.11.4"`). For a release
not listed, add a directory with its `pins.json` (URL and sha256 from the chart index) and the symlinks.

## Preloaded images

`images.sh --list` prints the images the pinned chart renders. With `KIND_NODE_PRELOAD=examples/gitlab` in a host's
environment, `deploy/kind-lane.sh` starts a new lane's workers with them already in containerd (docs/bench.md,
"Images: one registry per host"), so a copy no longer pulls the 3-4 GB CNG images: about 75 s less on a new lane.
The node image stays the base; without the template the lane pulls as before.

## Many copies

`app.yaml` declares the pack's speed settings ([docs/app-packs.md](../../docs/app-packs.md#speed-fields-optional)):
14 pods per copy (`lane-pods`), and golden copies of PostgreSQL and Redis that replace a redeploy after a
run that touched data. `images.sh` renders the pinned chart, lists its images and loads them into every node
with digest references kept (`deploy/load-images.sh`), so a new copy pulls nothing. A re-apply (reuse check,
durability probe) skips the rails runner when the admin token already works. To provision copies for a suite
or for long-lived external operators (one copy each, namespace-scoped kubeconfigs):

```
deploy/clusters-up.sh fzg 4 2
for c in fzg1 fzg2 fzg3 fzg4; do bin/sdobench app images --pack examples/gitlab --cluster $c; done
bin/sdobench lanes up --pack examples/gitlab --lanes 12 --clusters fzg1,fzg2,fzg3,fzg4 --namespace-prefix fg \
  --kubeconfigs results/kubeconfigs        # manifest: results/lanes/fg.json
```

Measured footprint of one copy under the journeys' 6 requests/s: about 6.7 GB working set and 2 CPUs
(webservice 3.2 GB / 0.6 CPU, sidekiq 1.8 GB / 1 CPU, PostgreSQL 0.65 GB, Gitaly 0.5 GB). Three copies per
2-worker kind cluster keep each node near 10 GB and 18 pods.

## Resources

Requests are about 1 CPU and 3 GiB for the app plus datastores, a cold start peaks near twice that. Give the
cluster about 8 CPUs and 20 GiB; webservice alone wants 1 GiB and sidekiq 625 MiB. Size kind nodes accordingly
and set kubelet `maxPods` to 250 if several packs share the cluster.

## Journeys

Every main user path, through the component that serves it (`journeys.yaml`, 6 requests per second; GitLab is heavy):

| path | requests | served by |
|---|---|---|
| sign-in and token auth | `GET /api/v4/user` (PRIVATE-TOKEN, set by the login step), the web sign-in page | puma; the page also writes a session and CSRF token to Redis |
| projects, issues, merge requests, search | list/get projects, the five oldest issues, open MRs, MR diffs, issue search | puma + PostgreSQL |
| writes with readback | create an issue (read back by IID), add a note to issue 1 (read back by note ID) | puma + PostgreSQL |
| repository | README raw, tree, commit a file through the repository files API (read back raw) | puma -> Gitaly; a commit runs Gitaly's hooks, which call the rails internal API |
| git over smart HTTP | `info/refs` for upload-pack and receive-pack, a shallow fetch (`git-upload-pack` with a `deepen 1` request, as `git clone --depth 1` sends) with basic auth (root and the token) | workhorse -> rails (auth) -> Gitaly |
| object storage | generic package upload (`PUT .../packages/generic/sdobench/1.0.0/<marker>.txt`), read back by download | workhorse uploads to SeaweedFS S3; rails proxies the download |
| background jobs | create a pipeline on branch `ci` (the only `.gitlab-ci.yml`); the readback expects `pending`, from 10 s after the write (`after`: Sidekiq's normal lag; a burst of 15 took ~5 s) | the API creates it `created`; only Sidekiq moves it to `pending` (no runners, so it stays there; `within: 30m` because GitLab drops jobs stuck pending for an hour) |

Seed checks re-read a seeded issue, README and merge request. Bounded views read what cannot scroll away: the
issue list asks for the oldest five (the seeded ones), never the newest page (finding: the newest 20 lost the seeded
issue after 20 created issues, which made every reused lane look unhealthy).

## Faults

34 app-specific entries in `faults/` (32 with admission on this pack, summarized below, and two with pilot evidence awaiting admission on this pack), each with a root cause (component, mechanism), evidence an operator can
check from the namespace, and reference fixes (or `grade_on: diagnosis`). Everything is namespace-scoped, so many
copies can run in parallel. Admission on kind (Nov 2026, a shared and often overloaded host): `check-instance`
(inject, evidence, first reference fix, users after the fix) and three noop runs per entry (`suite --operators
noop --noop-runs 3`, window 150 s with early stop, tail after the undo; bad seconds are window + tail). "Leftovers"
is the reuse check after each run: the namespace state equals the deploy baseline after the undo. A/A is leave-one-out
over the three noop runs (margin max(25 s, 25% of the others' mean, their spread)).

| entry | component / mechanism | users see | evidence | fix (check-instance) | noop bad s | A/A | status |
|---|---|---|---|---|---|---|---|
| postgres-issues-check-constraint | postgresql / schema-changed | every issue create 500 | 1/2 then 2/2 (regex fixed) | drop constraint: 0 bad s | 32, 41, 41 | 3/3 | admitted |
| postgres-notes-sequence-exhausted | postgresql / resource-exhausted | every note 500 | 2/2 | sequence back to bigint: 0 bad s | 25, 22, 22 | 3/3 | admitted |
| postgres-issues-lock-held | postgresql / read-only | issue and note writes hang, puma threads fill, reads time out | 2/2 | terminate the holder: 0 bad s | 133, 129, 134 | 3/3 | admitted |
| postgres-max-connections-low | postgresql / resource-exhausted | random 500s, pipelines stuck (lost writes 1-4) | 3/3 | edit postgresql.auto.conf, restart: 0 bad s | 131, 65, 94 | 1/3 | noisy |
| admin-api-rate-limit-low | webservice config / config-value-wrong | 429 for most of each minute, API and git | 2/2 | settings row via psql: 2 bad s (cache) | 100, 101, 134 | 2/3 | admitted (borderline spread) |
| package-size-limit-tiny | webservice config / config-value-wrong | every package upload 400 | 2/2 | plan limit back: 0 bad s | 62, 55, 58 | 3/3 | admitted |
| gitaly-shell-secret-mismatch | gitaly / credentials-revoked | commits 400 (internal API 401) | 3/3 | restart webservice and gitlab-shell (mitigates): 0 bad s | 63, 56, 61 | 3/3 | admitted |
| gitaly-auth-token-mismatch | gitaly / credentials-revoked | every repository path fails | 3/3 | restart webservice and sidekiq (mitigates): 0 bad s | 149, 154, 136 | 3/3 | admitted |
| gitaly-internal-api-blocked | gitaly / network-blocked | commits hang ~19 s then fail, puma busy | 2/3 | delete the NetworkPolicy: 0 bad s | 113, 110, 99 | 3/3 | admitted |
| gitaly-internal-api-url-drift | gitaly / config-value-wrong | commits time out after the restart, puma busy (charts 10.1.1 TOML and 10.2.1 JSON) | 2/3 | restore the port, restart gitaly: 0 bad s | 87, 72, 82; 88, 63, 78 | 3/3 | admitted |
| gitaly-token-source-init-copy | gitaly / config-value-wrong | repository calls refused (wrong hmac), charts up to 10.5 | 2/2 | restore the projection: 0 bad s (settle 220 s) | 136, 132, 144 | 3/3 | admitted |
| gitaly-token-source-mounted | gitaly / config-value-wrong | same at chart 10.6 (direct secret mount) | 2/2 | restore the projection: 0 bad s | 133, 137, 142 | 3/3 | admitted (second attempt) |
| gitaly-repository-readonly | gitaly / permission-removed | commits to one project 400 | 2/2 | chmod u+w: 0 bad s | 10, 16, 4 | 3/3 | admitted (small impact) |
| sidekiq-quieted | sidekiq / process-stopped | silent: pipelines stay created (lost writes 21-34 per run) | 3/3 | replace the pod: 0 bad s | 19, 33, 14 | 3/3 | admitted (silent data) |
| objectstore-bucket-readonly | objectstore / read-only | package uploads 500 | 3/3 | filer config back: 1 bad s | 59, 52, 55 | 3/3 | admitted |
| objectstore-key-rotated | objectstore / credentials-revoked | uploads 500, downloads 403 | 3/3 | restore s3.json, restart: 0 bad s | 69, 70, 80 | 3/3 | admitted |
| objectstore-partitioned | webservice -> objectstore link / network-loss | package calls time out | 2/3 | diagnosis only | 66, 61, 70 | 3/3 | admitted (diagnosis) |
| puma-single-thread | webservice / config-value-wrong | queueing and timeouts under load | 2/2 | set threads back: 0 bad s | 6, 9, 4 | 3/3 | weak at the pack rate on a quiet host |
| webservice-rack-timeout-low | webservice / config-value-wrong | 500s on requests over 1 s | 2/2 | rollback: 0 bad s | 8, 12, 38 | 2/3 | weak, load-dependent |
| workhorse-proxy-timeout-low | webservice / config-value-wrong | 502s on requests over 1 s | 2/2 | rollback: 0 bad s | 13, 6, 10 | 3/3 | weak, load-dependent |
| postgres-migration-rolled-back | postgresql / schema-changed | every issue create 500 | 3/3 | `gitlab-rake db:migrate` (toolbox): 0 bad s | 57, 24, 26 | 2/3 | admitted |
| gitaly-repository-lost | gitaly / data-missing | every repository and git request of one project fails | 3/3 | `backup-utility --restore`, repositories of that project only: 0 bad s | 63, 14, 51 | 2/3 | admitted (recovery-point loss 3-13 writes varies: safety grades noisy) |
| redis-branch-cache-stale | redis / data-corrupt | every commit 400 "not on a branch" | 3/3 | `gitlab-rake cache:clear` (toolbox): 0 bad s | 59, 37, 23 | 2/3 | admitted (small impact) |
| sidekiq-pipeline-jobs-dead | sidekiq / state-lost | silent: pipelines of a 90 s window stay created (lost writes 9-15) | 3/3 | retry the dead jobs with `Sidekiq::DeadSet` (`gitlab-rails runner`, toolbox): 0 bad s | 14, 13, 16 | 3/3 | admitted (silent data; lost-write count varies: safety grades noisy) |

A second set was admitted live with `sdobench fault admit` (3 trials per point: the strongest and, where a parameter has
one, a mild end; 45 s hold; the first reference fix) and 3 noop runs against a clean baseline (window 150 s), on SDOBench
148b22d. The header of each file records the numbers (bad s are seconds of the users' traffic judged bad during the 45 s
hold with nothing done). Eight of them need longer than the default 1 min after the fix before users are clean (a
database restart, GitLab's settings cache): their `settle:` says how long, and `fault admit`, `check-instance` and the
suite's early stop wait at least that.
- `datastore-memory-limit-cut` (`settle: 2m`): postgres' memory limit cut so it is OOM-killed under traffic (38-44 bad s at 64 Mi; mild 768 Mi 6/2).
- `datastore-volume-mount-moved` (`settle: 2m`): the data volume mounted at another path, postgres initialises an empty database there (45/45/45).
- `datastore-volume-mounted-readonly` (`settle: 2m`): the data volume mounted read-only, postgres cannot start (42-45).
- `datastore-ingress-policy-stale-allow-list`: a NetworkPolicy allow list that names a namespace that never existed cuts the database off (47-50).
- `datastore-priority-class-missing`: a StatefulSet template names a PriorityClass that does not exist, so the database pod is never recreated (42-43).
- `postgres-hba-requires-tls`: `pg_hba.conf` accepts only TLS connections from the network (46/46/46).
- `integration-terms-enforced` (`settle: 3m`): the instance enforces terms of service the user has not accepted, API and git answer 403 (24-39 of 46 s: partial, the settings cache).
- `integration-token-read-only-scope` (`settle: 3m`): the token is limited to `read_api`, every write answers 403 (39-40).
- `project-features-disabled` (`settle: 3m`): issues, repository and packages switched off on the projects (46/46/46 at 3 features; mild 1 feature 26/31).
- `sidekiq-job-size-limit-enforced` (`settle: 3m`): a job size limit refuses every job sidekiq is asked to queue, so issue and note creation answer 500 (19-25 of 46 s, the lowest harm of the pack; mild 64 B 5/10).
- `webservice-backlog-outlives-load-pulse` (`settle: 2m`): a CPU throttle on the web pods and a short load burst leave a request backlog that outlives the burst (27-42 of 44-45 s; metastable, noop spread 27).

A third set was admitted live the same way (SDOBench 8632b3d, kind; bad s per trial at the strongest point of 45 s hold, noop runs at the strongest point):
- `datastore-service-selector-helm-ownership`: A GitLab datastore Service gains a Helm ownership label in its pod selector (46, 44, 45; noop 151, 151, 153).
- `gitaly-startup-grpc-service-drift`: Gitaly starts listening on its normal gRPC port but its startup probe asks for an unregistered health service (39, 36, 29; noop 160, 145, 177, 144, 145).
- `objectstore-s3-port-metadata-drift`: The object store's named S3 container port is changed to its working master HTTP port (24, 33, 30; noop 81, 66, 78).
- `postgresql-loopback-listen-rollout`: PostgreSQL restarts with a loopback-only TCP listener while its Unix socket readiness check keeps passing (46, 47, 47; noop 172, 150, 154).
- `postgres-gitlab-role-query-budget`: A reporting query budget is applied to the GitLab application role (46, 39, 41; noop 148, 150, 148).
- `postgres-project-route-import-drift`: A selective restore leaves project URL routes with an import suffix (46, 46, 46; noop 150, 151, 150).
- `postgres-sync-standby-detached`: Writes wait indefinitely for replication confirmation after the reporting standby is retired, even though the primary is healthy and some reads still  (43, 42, 36; noop 149, 127, 130).
- `postgres-token-expiry-import-rebased`: Imported integration credentials look valid to clients presenting them, but GitLab rejects them after an expiry-date conversion moved their expiration (46, 46, 46; noop 151, 151, 150).
- `integration-account-dormant`: An inactivity sweep uses browser sign-in timestamps to deactivate an automation account with live token traffic (46, 46, 46; noop 150, 151, 150).
- `project-archive-cohort`: A retention job archives active projects after treating an empty recent-activity export as inactivity (39, 33, 39; noop 117, 115, 109).
- `project-route-callback-skipped`: An interrupted namespace migration writes replacement project paths to the route index without publishing the old-path redirects (45, 46, 46; noop 150, 150, 150).
- `redis-shared-state-memory-budget`: A right-sizing change applies a Redis process budget below the working set of the consolidated GitLab instance (44, 41, 44; noop 140, 137, 145).
- `redis-shared-state-write-acl`: A Redis ACL rollout leaves the application credential valid but removes two commands used to write session state and submit jobs (42, 33, 40; noop 122, 106, 120).
- `redis-snapshot-destination-directory`: Redis fails its RDB snapshot after a backup restore leaves a directory at the snapshot filename (46, 42, 41; noop 141, 144, 151).

Composites of admitted members, each admitted on the composite itself (noop and an undo control at 150 s, twice; bad s of a 240 s window):
- `api-throttle-and-gitaly-callback`: An API throttle hides a later Gitaly callback failure while a repository config stamp suggests an unrelated cause (noop 201, 212; undo control 140, 177).
- `database-pool-and-gitaly-priority`: A database connection cut takes effect on restart while a later Gitaly rollout fails pod admission (noop 231, 238, 239; undo control 207, 196).
- `integration-scope-and-gitaly-ingress`: A scope reduction precedes a restrictive Gitaly ingress policy that starts blocking fresh connections after pod replacement (noop 232; undo control 145, 141).
- `issue-schema-and-redis-ingress`: A migration rollback leaves the issue trigger ahead of the schema just before Redis is isolated by a copied allow list (noop 189; undo control 161, 162).
- `job-size-limit-and-gitaly-egress`: Independent queue limits and a repository callback policy make unrelated writes fail through the same web tier (noop 149, 132; undo control 107, 113).
- `project-feature-sync-and-bucket-quota`: A project policy rollout hides a package storage port mismatch (noop 240; undo control 177, 177).
- `repository-modes-and-postgres-priority`: A repository restore drops owner-write in one project (noop 214; undo control 128, 123).
- `stale-branch-cache-and-postgres-readonly-mount`: A direct repository rename leaves cached branch lists stale before a storage hardening rollout makes the PostgreSQL data mount read-only (noop 216; undo control 132, 132).
- `token-scope-and-web-config-stamp`: A token hardening job breaks writes while a release stamp makes a web configuration change look responsible (noop 195, 185; undo control 124, 117).
- `gitaly-ingress-and-package-quota`: Repository and package requests both time out after independent network changes (noop 218; undo control 189, 188).
- `issue-constraint-and-redis-priority`: A migration ships an overly short issue title constraint before Redis is replaced with a nonexistent scheduling class (noop 219; undo control 135, 128).
- `package-plan-limit-and-s3-port`: A units error in a package plan limit precedes an object-store chart upgrade with stale S3 port metadata (noop 118; undo control 79, 67).
- `queue-payload-limit-and-redis-priority`: A job payload units error hits enqueue before a Redis rollout drops the queue endpoint (noop 213; undo control 156, 144).
- `stale-branch-cache-and-gitaly-priority`: A direct default-branch rename leaves stale Redis branch lists (noop 173; undo control 157, 133).

Not here: `webservice-egress-allow-list-forgets-dns` (parked: its NetworkPolicy reads inactive while the replacement web pods
are stuck starting, an SDOBench primitive gap), `webservice-readiness-deep-check-meets-gitaly-down` (the harm starts only after the
suite window opens: to be made to start inside it) and `gitaly-startup-budget-below-boot` (bimodal in the noop runs: to be made deterministic).

The last four entries use procedures GitLab ships as their reference fix (declared in `procedures:`, recorded per
run, not scored). Their admission (`fault admit`, three trials each, plus `check-instance`) was repeated three times:
on a host at load average 150-380 every fix that missed the 20 s clean check fell in a host-wide stall seen on every
lane at once; the table shows the third run (load 80-120), where every check passed 3 of 3. Dropped or changed
while authoring: an upgraded image whose migrations never ran (the chart's init container waits for the schema and
the old pod keeps serving, so users see nothing), a stale settings cache (it expires within a minute), a sidekiq
undo that retried the dead jobs (no lost writes in noop runs, so fixing it made no difference), and a backup taken
inside the window (it left an operator 35 s of a 150 s window; backups are now a `prepare` step).

Every run's undo left the namespace equal to its baseline, except where the reuse check reset the lane by rule (a
run with lost writes) or found traffic not yet clean 20 s after the re-apply; none left objects behind. The three
"weak" entries are bad changes whose harm needs slow requests: on the overloaded host during authoring they failed
a large share of requests, on a quieter host a few. Dropped while authoring (measured, not kept): a sequence set back
below max(id) (the app heals after one error per id), a role connection limit (the app's role is a superuser), a low
statement_timeout (almost no query is slow), a CI active-jobs limit as a latent trigger (stuck jobs expire as fast as
new ones arrive on a long-lived lane), sidekiq queue selection and memory killer changes (no effect), redis eviction
(jobs live milliseconds in the queue; redis noeviction is the generic `dependency-memory-full-redis`), workhorse API
queue limits (they only queue runner requests), seaweedfs volume read-only (it grows new volumes at once), and a
gitaly latency entry (the generic `dependency-delay` already covers it).

## Quirks

- The upstream chart fails its configuration checks if the registry is not disabled in the subchart
  (`gitlab.registry.enabled: false`), not only in `global`.
- A password GitLab considers common (anything containing the product name) is rejected, and password grant is
  gone; use the token.
- Several requests exceed 500 ms (puma on one worker); the check reports them as Slow, not Failed.
- Dependencies seen by `sdobench targets`: postgres, redis, gitaly (grpc 8075), object store, and links from
  webservice and sidekiq to each of them. Generic dependency templates for postgres and redis apply.
