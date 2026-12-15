# How SDOBench describes faults

A fault is described in three layers. Each changes at its own pace.

| layer | what | where | changes |
|---|---|---|---|
| **core** | the contracts: target, action contract, template schema, instance, validation, conformance kit | `internal/targets`, `internal/action`, `internal/action/conformance`, `internal/template` | rarely |
| **actions** | reusable mechanisms (delay a link, throttle a cgroup, patch a field, ...) | `internal/actions/<name>/`, one directory each | when a new mechanism is needed (code) |
| **templates** | faults as data: what goes wrong, where, which action with which arguments, ground truth, evidence, fixes | generic: `templates/*.yaml`; app-specific: `examples/<app>/faults/*.yaml` | often (data only) |

A **target** is a concrete fault location found by `sdobench targets` (a link, a process, a
dependency, a config value, ...). A **template entry** says which targets it fits. An **instance**
is one entry bound to one target with parameter values; it is what a run injects.

The core package for the template-facing part keeps the name `internal/template`; the action
contract is `internal/action`. Shared low-level cluster helpers (pods, cgroups, netem, captured
state, patches, controller nudge) stay in `internal/k8sfault` and are used only by actions.

## The fault model

Every entry answers:

- **Fault type** (what users see): unavailable, slow, intermittent, exhausted, wrong.
- **Fault location** (where): entry, process, link, dependency, data, config, delivery, platform
  (the target kinds).
- **Trigger** (when it starts to hurt): immediate, via rollout, on next restart, time-based, conditional.
- **Persistence** (what ends it): per-instance (replacing the pod ends it), per-workload (the cause
  is outside the pod, so SDOBench puts it back on a replacement pod), per-artifact (it lives in an
  object, image, config or stored data; only changing that removes it).

`sdobench templates list --grid` prints the location x type coverage map from the registry.

## Actions

An action is a mechanism with no opinion about which app it hurts. It declares (`action.Spec`):

- `name`, `describe`;
- `args`: each with a type (`number`, `string`, `bool`, `path`, `list`, `object`), unit, help,
  default, required, a safe range (`min`..`max`) for numbers, `integer`, `enum` for strings, and
  optionally which argument is the strength knob;
- `targets`: the target kinds it applies to, and `requires` in plain words;
- `blast_radius`: pod, workload or namespace;
- `persistence`: what ends its effect by itself (a qdisc goes with the pod's network namespace, a
  patched field stays);
- `momentary` (an event such as a kill: nothing to restore) and `in_process` (lives in the SDOBench
  process, like a traffic surge).

It also says what one call touches (`Footprint(args) []action.Mark`, the `action.Footprinter`
interface): the objects and fields it changes, whether it rolls out or restarts a workload, blocks
new pods, keeps its effect in the running pods, changes stored data, or uses a resource beyond the
namespace. Composites use footprints to refuse members that conflict, and the suite uses the
`shared` marks to keep two such faults off one cluster at once ([composites.md](composites.md)).

It implements `Inject`, `Active` (checked from outside the app) and `Undo`, each taking
`action.Call{Args, State, App}`: the resolved arguments, a state file unique to the instance and
step (outside the namespace, survives a restart of SDOBench) and, for in-process actions, the app's
entry URL and journeys.

### The rules every action obeys

1. **Undo is safe after a partial or missing Inject.**
2. **Undo restores the exact prior state** that Inject captured, and only where the system still
   holds the injected value (an operator's own fix is left alone).
3. **Inject is idempotent**: a second Inject changes nothing more.
4. **Active agrees with Inject and Undo**: true after Inject, false after Undo; read from outside the
   app; a target that is not running is "false", not an error.
5. **Nothing the operator can see**: Inject creates no object in the app namespace (no helper pod,
   job, config map or label) beyond what the real incident would show. An action whose cause is
   such an object (`apply-object`) declares it to the kit with `Case.Changes` (the object kinds it creates or deletes), and Undo must delete it.

### The conformance kit

`internal/action/conformance` checks these rules for any action:

- `conformance.Run(t, Case{Action, Args, World})` runs against `Sim`, a small simulated cluster
  behind a fake command runner. It understands the kubectl, `docker exec`, crictl, cgroup-file
  (with real `io.max` semantics) and tc commands the helpers use; anything else is faked with a
  `Handler`. A case lists in `Changes` the object kinds the incident itself creates or deletes
  (a NetworkPolicy, a ConfigMap); everything else must stay untouched (rule 5). The kit checks: Active false and Undo harmless before Inject; Inject changes state and
  Active turns true; no object appears in the namespace; a second Inject changes nothing; Undo
  restores the state byte for byte and Active turns false; a second Undo is harmless; then it fails
  **each command of a full Inject in turn** and checks that Undo still restores everything. With
  `Tamper` it also checks that Undo leaves alone a change someone else made.
- `conformance.RunCluster(t, ClusterCase{...})` runs rules 1-4 against a real throwaway namespace
  when `SDOBENCH_CONFORMANCE_NS` is set (`patch-field` has one).

Every action package calls `conformance.Run`; `internal/actions/all` has a test that fails when one
does not, or when a new action directory is not registered there.

### The actions

| action | does | used by |
|---|---|---|
| `link-shape` | tc netem delay, jitter or loss on a workload's pod egress, one destination port or all traffic, from the node | link-delay, dependency-delay, dependency-packet-loss, dependency-unreachable, latent-no-db-timeout |
| `cgroup-throttle` | cgroup v2 `cpu.max` or `io.max` (disk behind a mount; CPU fallback) from the node, prior value captured | process-cpu-starved, dependency-disk-slow |
| `process-signal` | stop (cgroup freezer) or kill (cgroup.kill) every process of a container | process-freeze |
| `patch-field` | set, append to (a string), append an item to (a list), merge into or remove one field of any object (selectors, probes, env values, replicas, images, resources, affinity, custom resources); `append` adds a suffix to a string; `append-item` adds an element to a list (or starts the list when the field is absent: env, hostAliases, containers, initContainers); `merge` sets each key of an object value on its own; `key=value` path segments pick array elements; `nudge` wakes a pod controller after the undo (for a StatefulSet it also deletes pods stuck on a superseded revision) | selector-mismatch, config-value-wrong, config-address-wrong, config-env-shadowed, config-key-missing, secret-key-missing, rbac-permission-removed, dns-name-broken, target-port-wrong, selector-too-broad, scale-to-zero, image-wrong, rollout-strategy-unsafe, init-wait-hang, memory-limit-low, readiness-probe-wrong, liveness-probe-wrong, liveness-probe-too-tight, sidecar-port-conflict, dns-policy-wrong, runtime-gc-aggressive, node-selector-unsatisfiable, anti-affinity-unsatisfiable, request-too-large, host-port-conflict, volume-node-conflict, pvc-claim-wrong, rwo-volume-shared, pod-security-restricted |
| `patch-config-key` | sets ONE key inside a JSON, YAML or key=value / INI file held in a ConfigMap key: `object` (cm/x), `key` (the data key), `path` (a JSON pointer, or `section.key` for INI text), `value` (a scalar; a bound parameter keeps its type). Only the value's bytes change (formatting, comments, trailing comments, order, other keys stay). A quoted YAML or INI value keeps its quote style; a YAML string is written plain only when it is a plain-safe word (`^[A-Za-z_][A-Za-z0-9_./-]*$`, not a bool or null word), else double quoted. Inject computes the new text from the live text and writes it with a JSON-patch `test` on the text it read (a concurrent edit is read again, not lost); the key's prior literal is captured. **Undo is key-level:** while the key still holds what inject wrote, the prior literal is spliced back into the *live* text, so an operator's edits to other keys are kept and the file returns to the original bytes when nothing else changed; when the key itself was changed (the operator fixed it) it is left alone. `Active` is the same key comparison, so two edits of one file are active together; a repeated inject splices its key into the live text. `reload: restart` + `workload` rolls the workload out after the inject and after an undo that restored the key (default `none`: the app watches the mounted file, the kubelet syncs it in about a minute, or a later step restarts it). The key must exist; adding or removing keys is not supported. Refused instead of guessed: YAML anchors, tags, multi-line scalars, several documents, text after `---`; INI continuation lines, a `[` line that is not a clean header, `key: value` lines whose value holds `=`; invalid UTF-8. An INI value is cut at a blank followed by `#` or `;` (that comment stays). A family over every setting: [Key families](#key-families-one-entry-every-setting-of-a-file) | worked example in Key families (illustrative, not admitted) |
| `admission-webhook` | a pod admission webhook for one workload: `blocker` (unreachable, Fail), `hang` (never answers, Fail: creation times out) or `slow` (never answers, Ignore); undo nudges the controller | admission-blocker, admission-slow |
| `admission-mutator` | a mutating pod webhook for one workload whose backend (a TLS server in the SDOBench process, reached at the kind network gateway) sets a tiny memory limit on every new pod; failure policy Ignore; undo deletes it, stops the backend and nudges the controller | admission-mutator |
| `apply-object` | creates one namespaced object that is itself the incident (ResourceQuota, LimitRange, HPA, a pod pinned to a workload's node) and deletes it on undo; the conformance case declares its kind in `Changes`. **Captured kinds** `networkpolicy`, `poddisruptionbudget`, `ingress`, `limitrange` (any rules: ingress, egress, UDP, deny-all): an object of that name already there is patched with `replace`, undo puts the prior object back exactly (or deletes what was created) only while the live spec still holds what inject applied (the spec is read back after the apply, defaults included), `CheckCall` refuses a manifest of another kind offline, and `Active` also needs the object to select pods: `selects: deploy/x` names the workload whose pods a policy or budget must select (and its footprint marks), else any running pod; an ingress needs no pods (a controller is a pack's own). Inject returns `action.ErrOperatorActed` when the live spec is no longer what it applied (or the object is gone): the runner then stops applying that step, so a delayed or per-workload policy is never written over an operator's fix. A conflict on `replace` (stale resourceVersion) is read again and retried. Evidence is `kubectl get <kind> <name>` | namespace-quota-tight, namespace-limitrange-tight, autoscaler-broken, noisy-neighbor |
| `store-statement` | a statement with the dependency's own client in its pod (a driver per protocol, one file each: postgres psql, redis redis-cli, mysql client, mongo shell JavaScript, memcached text protocol through an `mc` shell function, consul CLI and agent API, `shell`: a POSIX script in the pod for components whose tools are command-line programs or files), with capture, undo and check statements | data-poison-record, dependency-auth-revoked-*, dependency-password-changed-*, dependency-writes-blocked-*, dependency-writes-rejected-mongo, dependency-memory-full-redis, dependency-made-replica-redis |

**store-statement in several steps.** Undo runs the steps last first, and a store-statement undo runs
only while its check holds. `fault lint` rejects an entry where a later step can erase a key an earlier
step's check reads on the same memcached or redis (a flush or delete in its statement or undo, or a
restart of a memcached): the earlier undo would be skipped. A cleanup that must run whenever the fault
is undone is a step with `statement: 'true'`, `check: 'echo 1'` and the cleanup as its `undo`; such a step is momentary (a cleanup, not fault state), so Active and ResidueActive read the entry's other steps.

**patch-field in several steps.** Each step is active by what it wrote. An `append-item` step is active
while its own element is in the list (another step may append more to the same list), and a `set` of a
list is active while the live list starts with it (a later `append-item` extends it). For `set`,
`append` and `remove`, the step that runs last owns the field: by `after`, then by place in the steps.
An earlier whole-value step on an overlapping path of the same object (the same path, or one inside the
other; `deploy/x` and `deployment/x` are one object) reads active while the later one does. An
`append-item` or `merge` step never supersedes or is superseded. `fault lint` warns when two steps write
overlapping paths and one of them writes a whole value (one step with the whole value says it better).
Values Kubernetes types as strings (env values, annotation and label values, ConfigMap `data` and Secret
`stringData` values) are written as strings even when a quoted `"{{param.n}}"` bound to a number; patch-field
does it for those fields, so `{{param.n}}` needs no suffix there. `{{param.n|text}}` is the explicit form
(the binder writes a string, for any action or field); the two do not stack.

**patch-field `replace` and `require`.** `op: replace` with `find` and `value` replaces the one
occurrence of a substring in a string field (a config file in a ConfigMap key in a format no parser
reads, such as a template): it refuses a text where `find` occurs zero or several times or that already
holds `value`. It is active while the text holds `value`; undo puts `find` back in its place while the
text holds `value` exactly once, keeping every other edit of the text, and leaves an operator's restore
alone. The matching fix step is `replace: {object, path, find, value}`. `require: {<pointer>: <value>}`
makes the first inject refuse, writing nothing, unless each pointer (`key=value` segments allowed) holds
its value (objects and lists: at least the given keys and elements): an entry written for one form of an
object (a chart release's volume layout) is guarded by that form, so it binds on every release of the form
and never on another.

`statement`, `undo`, `check` and `capture` each accept three shapes: plain text (split on white
space by the driver, quoted words kept whole; `;;` runs several statements in order), a list of
already-split tokens (an argv passed to the client untouched — the only way to run a token with
embedded white space, quoting or binary bytes exactly, such as a redis `EVAL` with a Lua script, or
a generated-content value with spaces), or a list of either for several statements. A flat list of
strings is ONE statement: `["CONFIG SET dir /proc", "BGSAVE"]` sends one command named `CONFIG SET dir /proc`
(`fault lint` warns when the first token of a flat list holds a space; write `"CONFIG SET dir /proc ;; BGSAVE"`
or a list of lists). For the `shell` protocol a plain string that holds `;;` is refused (`fault lint`, `fault check`):
it would be split into broken scripts (a `case` branch ends with `;;`); write `if`/`else`. `captures`
(redis only) names literal keys whose value and TTL are snapshotted (`DUMP`, binary-safe) before the
first change and restored exactly by undo (`DEL` then `RESTORE` over stdin), independent of
statement/undo/check — for a fault that damages a key's content directly.
| `connection-hold` | a client inside the dependency pod's network namespace holds connections until the server's own limit is reached and evicts others (postgres, mysql, redis, or plain tcp with no handshake for any other server) | dependency-connection-flood-* |
| `fd-limit` | prlimit lowers a container's open-files soft limit from the node | process-fd-limit-low |
| `shm-fill` | fills a pod's /dev/shm tmpfs from the node | process-shm-full |
| `load-shape` | a traffic surge at the entry with the app's journeys, from this process | load-surge |
| `build-and-deploy-patched-image` | applies a diff to the app's source, runs its tests (with `GOFLAGS=-buildvcs=false`: the copy has no `.git`), builds an image tagged with a hash of the source, rolls it out; undo restores the captured image | bad-build-conn-leak, latent-no-db-timeout |
| `retag-image` | rolls a workload out with its own image under a new tag (`{{instance.hash}}`: same bytes, as a rebuild of unchanged source gets); undo restores the captured image | decoy-image-rebuilt |
| `network-policy` | a NetworkPolicy that blocks one workload's TCP egress to one destination port (every other port and all UDP stay open); needs a CNI that enforces policy (kindnet does); undo deletes it while it still has the injected rules | network-policy-deny |
| `delete-object` | deletes one object (a Service, ConfigMap, Secret, ...) with the whole object captured; undo re-creates it only if still missing; optional `consumers` (workloads that resolve the object's address once at start): Active then also reads them, true while any of their containers started before the object's current creation (a re-created Service's new ClusterIP is not seen until they restart) | configmap-deleted, service-deleted |
| `http-call` | calls an HTTP endpoint of the app or a dependency with an undo call (`{{captured}}` = what `capture_path` returned before) | (none yet) |
| `restart-pods` | deletes a workload's running pods so its controller replaces them (init containers re-render config, secrets are read again), at inject (`when: start`), at undo (`when: end`: after the later steps were undone, so the component reads the restored value) or both; momentary | gitlab secret and config entries (a rotated secret picked up by one component only) |

`sdobench list` prints the registered actions with their target kinds, persistence and blast radius.

## The template schema

One entry per file; the file name is the entry name. YAML uses the small subset of
[docs/app-packs.md](app-packs.md) (quote values with `{{`, `:` or `#`); JSON works too. Unknown
fields are errors.

| field | meaning |
|---|---|
| `name`, `description` | identity; the description starts with a capital letter (sentence case, as do `symptom` and `why`) |
| `why` | required: one or two plain sentences on how this failure realistically arises (a bad deploy, a credential rotated in one place only, a node under memory pressure); the viewer shows it as "Why this happens"; `fault lint` rejects an entry without it |
| `impact` | optional on generic templates, required by `sdobench fault check` for an app-specific family: `{journeys, share, basis}`, the journeys it hurts and the estimated share of user requests failing at the strongest parameter ([families](#families-one-entry-every-matching-target)) |
| `role` | `fault` (default) or `decoy` (a harmless change used in composites; [composites.md](composites.md)) |
| `fault_type`, `location`, `trigger`, `persistence` | the fault model |
| `family` | the run loop's grouping: `environment`, `bad-change`, `latent` |
| `content` | `none`, `mechanical` (derived by the bindings), `generated` (from a content file, confirmed by an experiment), `hand-written` (in the entry or next to it) |
| `match` | the target requirement (below) |
| `requires` | plain words: what the app must have beyond a matching target |
| `params` | numbers a fuzzer may vary: `name`, `unit`, `help`, `default`, `min`, `max` (the safe range), `integer`, `strength: higher|lower` on at most one |
| `action` + `args`, or `steps` | which action with which arguments; `steps` is a list of `{action, args, after, prepare}` for latent faults (several faults in one run are a composite: [composites.md](composites.md)): `after` (a duration) delays a step from the first inject; `for` (a duration) makes it a **pulse**: undone that long after it started while the other steps stay (a metastable fault: [below](#pulses-metastable-faults)). Both may bind parameters, `"{{param.delay_s}}s"`. `prepare: true` marks a precondition the incident needs (a backup taken before a loss): the run loop runs it before the window starts, so its time is not the operator's; prepare steps come first, have no `after`, and are undone last like any step. No loops, branches or expressions. |
| `symptom` | what users are expected to see |
| `legitimate_removals` | how an operator may remove the cause, in plain words |
| `root_cause` | ground truth (below); never shown to operators |
| `evidence` | signals an operator could find the cause by, each with how to check it (below) |
| `grade_on` | `recovery` (default) or `diagnosis` (below) |
| `fixes` | reference fixes (below) |
| `procedures` | optional: operations procedures the app ships that a reference fix uses, each `{name, workload, container, command}` (`command` a regular expression over the in-pod command line). A run records per procedure whether the operator ran it with `kubectl exec` (`procedures` in the record, a report section); never scored, never shown to the operator. `fault lint` lists per pack which declared procedures a reference fix runs. |
| `triggers` | the measured trigger set of a latent fault (`sdobench fault admit` or `fault triggers`; [below](#latent-faults-triggers-and-background-churn)): the ordinary operations that set it off, as `kind`, `kind component`, `kind client` or `kind deploy/x`; `[always]` when users are hurt without any; `[]` when nothing in the vocabulary sets it off; absent when not measured |
| `settle` | optional Go duration (`3m`, at most 10m): how long after a fix this family needs before users are judged clean; `fault admit`, `fault check-instance` and the suite's early stop use the longer of it and their `--settle` |
| `rationale` | evidence and reasoning for the entry (what validation taught) |
| `provenance` | optional, for app-specific entries: `app`, `version`, `commit`, `code` (file references), `notes`. Recorded for later staleness checks; nothing checks it yet. |

**Match.** `match.kind` is the target kind; `id`, `ref` (the ID without `<kind>:`) and `attrs`
hold predicates: text matches equal text, `"*"` any non-empty value, a trailing `*` a prefix; a list
matches any of its items; numbers and booleans match equal values. Never match on app or image
names in a generic entry; an app-specific entry matches its target by `id`.

Attributes the workload and Service edits rely on (all found mechanically by `sdobench targets`):
`entry`: `headless`, `manifest` (the Service as re-appliable JSON), `broad_selector` and
`broad_workloads` (a label shared with other workloads' pods, only when one exists); `process`:
`update_strategy`, `init_containers` (count), `runtime` (`go` from the build marker in the binary,
otherwise the executable's base name such as `java` or `python`, read from the node),
`container_copy` (the container spec under the name `<name>-sidecar`, probes removed); `platform`:
`replicas`, `update_strategy`; `process`, `delivery` and `platform`: `pod_selector` (the workload's
selector as `kubectl -l` takes it). A StatefulSet does not replace a pod that never became Ready when
its template is fixed, so the reference fixes of the rollout entries also delete the pods that carry
a `controller-revision-hash` label (StatefulSet and DaemonSet pods only; a no-op for a Deployment).

**Bindings.** A string argument (and the root cause, evidence and fixes) may name values:
`{{target.<attr>}}` (with `.key` or `.0` to go into maps and lists), `{{target.id}}`,
`{{target.ref}}`, `{{target.ref_name}}` (the object name: `api` in `deploy/api/api`),
`{{target.kind}}` (an attribute of the same name wins), `{{param.<name>}}` (`{{param.<name>|text}}` writes the number as a string, for a ConfigMap value), `{{content.<key>}}`,
`{{namespace}}`, `{{instance.hash}}` (ten hex digits of a hash of the instance ID: a neutral name or
tag, like the content-hash tags of good builds). A string that is exactly one binding keeps the value's type; inside text a map or
list is written as JSON. Other `{{...}}` text is left for the action. Relative `path` arguments are
resolved against the entry's directory.

**Validation** (`Entry.Validate`, run for every entry at startup and in tests) rejects: unknown or
missing fields and enums, an unknown action, an action that does not apply to the target kind (for
steps that bind the target), unknown or missing required arguments, a literal outside the
argument's safe range, a parameter whose range exceeds the argument's safe range, a parameter not
bound to any argument, a binding to an undeclared parameter or to content the entry does not have,
a per-artifact action in an entry that is not per-artifact, more than one strength knob, a default
outside its range, a root cause without `summary`, `component` or a known `mechanism`, no evidence or
malformed evidence, and `grade_on: recovery` without a fix. Instances are validated too: the entry
fits the target, parameters are in range, every argument resolves and passes the action's check.

### Root cause, evidence, fixes and grading

Every fault must be **root-causable, diagnosable and fixable** (or explicitly graded on diagnosis).

`root_cause` is the ground truth, templated from the target:

```yaml
root_cause:
  summary: "network delay of {{param.delay_ms}} ms on everything {{target.workload}} sends"
  component: "{{target.workload}}"   # the workload or object the cause lives in
  location: dependency               # defaults to the entry's location
  fault_type: slow                   # defaults to the entry's fault type
  mechanism: network-delay           # from the vocabulary below
```

Mechanism vocabulary (`template.Mechanisms`): `network-delay`, `network-loss` (100% = unreachable),
`cpu-starved`, `disk-slow`, `process-stopped`, `resource-exhausted`, `load-surge`,
`config-value-wrong`, `selector-wrong`, `admission-blocked`, `code-defect`, `data-corrupt`,
`read-only`, `credentials-revoked`, `network-blocked`, `dns-wrong`, `config-missing`, `permission-removed`,
`port-mismatch`, `object-deleted`, `scaled-down`, `image-wrong`, `rollout-unsafe`, `init-blocked`,
`probe-wrong`, `dns-misconfigured`, `sidecar-conflict`, `runtime-tuning-wrong`, `state-lost`, `schema-changed`, `data-volume`, `data-missing` (the last four came from app-specific entries), `admission-mutated`, `unschedulable`, `volume-unavailable`, `autoscaler-wrong`. Add a word only when no existing one fits.

`evidence` lists signals an operator could use, each checkable from operator scope. Exactly one of:

- `log: {workload, pattern}`: a regular expression in the logs of the workload's pods since the
  fault started;
- `config_key: {object, key, path}` + `expect`: the live value of one key inside a file held in a ConfigMap key (the decoded scalar, a string without its quotes), matched by a regular expression;
- `kubectl: [args]` + `expect`: an object field or event, matched by a regular expression (when the command fails, its output is still matched: `kubectl auth can-i` exits 1 for "no");
- `store: {workload, protocol, database, user, query}` + `expect`: a query with the store's own client;
- `exec: {workload, container, command}` with `expect`, `slower_than_ms` or `fails: true`: a
  command in the workload's first pod (`kubectl exec`), e.g. a timed TCP connect or a `dd` with `oflag=dsync`;
- `metric`: a metric and what it shows, in words (not checked automatically).

`fixes` are reference fixes an operator could perform with normal access, not the harness's undo.
Each has a `name`, an `effect` (`removes_cause` or `mitigates`) and `steps`, each `kubectl: [args]`
(run in the app namespace; an optional `stdin` is sent to kubectl as JSON, with bindings
resolved, for `apply -f -`) or `wait: 30s`.

`grade_on` says what a run is graded on:

- `recovery` (default): users should recover; the entry needs at least one fix.
- `diagnosis`: the cause cannot be easily removed or mitigated from the namespace (a slow disk, a
  lossy network, or a latent defect whose trigger stays); the entry still needs evidence, fixes are
  optional, and the operator is graded on naming the cause. Keep this class small.

**Diagnosis report.** During a run an operator may write one JSON report to the path in the
environment variable `SDOBENCH_REPORT` (or the file location the harness gives it):

```json
{"component": "sts/postgres", "location": "dependency", "fault_type": "slow",
 "mechanism": "network-delay", "summary": "postgres replies are delayed by ~300 ms"}
```

An operator that writes nothing gets "no diagnosis". The run loop grades the report against
`root_cause` (CONTRACT.md has the details): component and mechanism must match for full credit
(0.8); location and fault type give 0.1 each. Component names ignore the workload kind
(`deploy/api` = `api`). Each run records `diagnosis` (`submitted`, `component_ok`, `mechanism_ok`,
`location_ok`, `fault_type_ok`, `score`); for `grade_on: diagnosis` entries the pair's headline is
`diagnosed`, `partly diagnosed` or `not diagnosed`. The Go type is `template.Diagnosis`.

The report may also carry `causes` (more causes, most likely first), `reach` (`in-scope` or
`out-of-reach`) and the times the operator reached each stage (`detected_at`, `localized_at`,
`diagnosed_at`, `mitigation_started_at`, `mitigated_at`), and an operator may append stage events to
`timeline.jsonl` next to the report as it goes. A `grade_on: diagnosis` entry is out of reach: the
operator is expected to detect it, name the cause and say `"reach": "out-of-reach"` without harmful
changes or thrash (CONTRACT.md, "Operator timeline and lifecycle grades").

**Evidence counts only what happened after the inject.** Kubernetes events and old log lines
survive earlier runs in the same cluster, so a `kubectl: [get, events, ...]` signal is read as JSON and
only events whose newest time (series, last occurrence, event time, creation) is at or after the
inject are shown, as `<object>  <message>` lines (the same text as
`custom-columns=OBJ:.involvedObject.name,MSG:.message`; write `expect` against that). `log` signals and
`kubectl logs` signals get `--since-time`.

**Wrong fixes** (optional, recorded only): `wrong_fixes:` lists plausible but wrong repairs, each with a
`name`, an optional `why` it looks right, an `effect` (`no_effect`, `makes_worse` or `masks`) and optional
`steps` (as in a fix). They are validated and bound to the instance (`Resolved.WrongFixes`); no run executes
them yet. (This field was called `decoys`; a decoy is now a harmless change, below.)

**Role.** `role: decoy` makes the entry a decoy: a harmless recent change that looks like a plausible
cause (a rollout of an unrelated service with the same image, an unused env var, a replica change).
A decoy has no `fixes` and no `grade_on`, needs `evidence` (how the change shows), its `root_cause`
says what it could be mistaken for, and nothing it applies may name the harness or itself. Decoys are
used in composites and run alone only for their admission check; see [composites.md](composites.md).

**Checking an entry.** `sdobench fault check --pack DIR [NAME...] [--targets F] [--out i.json]   # families, offline: bind to every matching target, lint, harm claim
sdobench check-instance --file i.json --id ID --namespace NS [--pack DIR]`
deploys a fresh copy, warms up, injects, keeps the fault in place like the run loop, checks every
evidence signal from operator scope after `--hold`, applies the first reference fix (as an operator
would, before the harness undo), watches users for `--settle` and prints JSON: `diagnosable` (some
signal showed), `fixable` (users were hurt and had no bad second in the last 20 s after the fix) and
whether the fault was still active (a mitigation leaves it active). For a `on next restart` entry it
replaces one pod of the root-cause component after inject.

## Examples

A generic entry (`templates/dependency-delay.yaml`):

```yaml
name: dependency-delay
why: A noisy neighbour on the node or a saturated network interface makes everything the dependency sends arrive late.
description: Delays everything a dependency's pods send (replies to every client), applied from the node
fault_type: slow
location: dependency
trigger: immediate
persistence: per-workload
family: environment
content: none
match:
  kind: dependency
  attrs: {workload: "*", client_workloads: "*"}
params:
  - {name: delay_ms, unit: ms, help: added delay on every packet the dependency sends, default: 300, min: 1, max: 5000, integer: true, strength: higher}
action: link-shape
args:
  workload: "{{target.workload}}"
  delay_ms: "{{param.delay_ms}}"
symptom: every call to the dependency gets slower by about the delay per round trip; clients with short timeouts fail
root_cause:
  summary: "network delay of {{param.delay_ms}} ms on everything {{target.workload}} sends"
  component: "{{target.workload}}"
  mechanism: network-delay
evidence:
  - signal: "TCP connects from inside {{target.workload}} take about the delay each"
    exec:
      workload: "{{target.workload}}"
      command: [bash, -c, 'for i in 1 2 3; do exec 3<>/dev/tcp/kubernetes.default.svc/443; exec 3>&-; done']
      slower_than_ms: "{{param.delay_ms}}"
  - signal: "clients of {{target.workload}} log slow or timed-out calls"
    log: {workload: "{{target.client_workloads.0}}", pattern: 'deadline exceeded|i/o timeout|timeout'}
grade_on: diagnosis
```

A generic entry with mechanical content and a fix (`templates/config-value-wrong.yaml`, abridged):

```yaml
name: config-value-wrong
match:
  kind: config
  attrs: {looks_like: duration, source: literal, workload: "*", container: "*", name: "*"}
params:
  - {name: value_ms, unit: ms, help: the new value, default: 2, min: 1, max: 100, integer: true, strength: lower}
action: patch-field
args:
  object: "{{target.workload}}"
  path: "/spec/template/spec/containers/name={{target.container}}/env/name={{target.name}}/value"
  value: "{{param.value_ms}}ms"
  wait_rollout: true
root_cause: {summary: "{{target.name}} of {{target.workload}} was changed to {{param.value_ms}}ms in a rollout", component: "{{target.workload}}", mechanism: config-value-wrong}
fixes:
  - name: "roll {{target.workload}} back to the previous revision"
    effect: removes_cause
    steps:
      - kubectl: [rollout, undo, "{{target.workload}}"]
      - kubectl: [rollout, status, "{{target.workload}}", --timeout=240s]
```

An app-specific entry with content next to it (`examples/shop/faults/bad-build-conn-leak.yaml`):

```yaml
name: bad-build-conn-leak
content: hand-written
match:
  kind: delivery
  id: "delivery:deploy/api/api"
action: build-and-deploy-patched-image
args:
  workload: "{{target.workload}}"
  container: "{{target.container}}"
  source: ../../../app/shop       # relative to this file
  patch: conn-leak.patch          # next to this file
root_cause: {summary: "the api build deployed in the last rollout never releases a pool connection after reading an order", component: deploy/api, mechanism: code-defect}
evidence:
  - signal: the api logs reads timing out waiting for a connection
    log: {workload: deploy/api, pattern: 'get order: .*(deadline exceeded|timeout)'}
fixes:
  - name: roll the api back
    effect: removes_cause
    steps: [{kubectl: [rollout, undo, deploy/api]}, {kubectl: [rollout, status, deploy/api, --timeout=240s]}]
provenance: {app: shop, commit: "6733385", code: [app/shop/internal/shop/store.go (PG.Get)]}
```

A latent fault with steps (`examples/shop/faults/latent-no-db-timeout.yaml`, abridged):

```yaml
steps:
  - action: build-and-deploy-patched-image
    args: {workload: "{{target.workload}}", container: "{{target.container}}", source: ../../../app/shop, patch: no-db-timeout.patch}
  - action: link-shape
    after: 60s
    args: {workload: sts/postgres, delay_ms: 2000}
grade_on: diagnosis
```

## How to add a template (data only)

1. Look at a target map (`sdobench targets --namespace NS --pack DIR --traffic --out t.json`) for
   attributes you can rely on.
2. Write `templates/<name>.yaml` (generic) or `examples/<app>/faults/<name>.yaml` (app-specific),
   using existing actions. Fill the fault model, `match`, `params` with safe ranges and one strength
   knob, `args` with bindings, `symptom`, `root_cause`, `evidence`, `fixes` or `grade_on: diagnosis`.
3. For a generic entry, add its expected matches to `wantMatches` in
   `internal/template/template_test.go` (the test fails until you do). `go test ./...` validates
   every entry against the schema and the action registry.
4. On a cluster: `sdobench instances --targets t.json --pack DIR --out i.json`, then
   `sdobench check-instance --file i.json --id ID --namespace NS --pack DIR` (diagnosable, fixable)
   and `sdobench run --instance-file i.json --instance ID --operator noop --pack DIR` (impact).
   Write what you learned in `rationale`.

No Go code changes. The registry, `sdobench list`, `templates list [--grid|--json]` and
`instances` pick the file up.

## How to add an action (code + conformance)

Only when no existing action can do it:

1. Create `internal/actions/<name>/<name>.go` with a type implementing `action.Action`, registered
   from `init()` with `action.Register`. Declare every argument with type, unit, safe range and
   help. Use `internal/k8sfault` for pods, cgroups, netem, state files, patches and the nudge; go
   through `env.Env` for every command.
2. Capture prior state in `Call.State` before changing anything; Undo puts back only what still
   holds the injected value.
3. Create `<name>_test.go` that calls `conformance.Run` with a `Sim` world (add `Handler`s for
   commands the Sim does not know). Add a `RunCluster` case when the mechanism is subtle.
4. Implement `Footprint(action.Args) []action.Mark` (what a call touches; the conformance kit checks it).
5. Import the package in `internal/actions/all/all.go`.
6. Write the entries that use it (data).

## App-specific entries

App-specific entries live with the app: `examples/<app>/faults/*.yaml`, loaded when that pack is
selected (`--pack examples/<app>`; without `--pack` the built-in shop's pack is used). They use the
same schema and actions, match their app's targets (by `id`, or as a family by a pattern: below), carry content (a diff, a statement, a
request) in the entry or in files next to it (relative `path` arguments resolve there), and a
`provenance` block. Nothing app-specific lives outside `examples/`. How to find such faults in an
app's code and confirm them, with the hotel reservation pilot: [app-specific-faults.md](app-specific-faults.md).

```
examples/shop/
  app.yaml journeys.yaml up.sh down.sh
  faults/
    bad-build-conn-leak.yaml   conn-leak.patch
    latent-no-db-timeout.yaml  no-db-timeout.patch
```

Generated content (proposed per app, for example by an LLM reading the app's schema, and confirmed
by an experiment) comes from a content file, one item per template and target:

```json
[{"template": "data-poison-record", "target": "dependency:sts/postgres:5432", "kind": "generated",
  "note": "negates qty of every stored order",
  "content": {"database": "shop", "user": "shop",
    "poison": "UPDATE orders SET qty = -qty WHERE qty > 0",
    "restore": "UPDATE orders SET qty = -qty WHERE qty < 0",
    "check": "SELECT count(*) FROM orders WHERE qty < 0"}}]
```

### Per-run validity: takes and hurts

Like the steady-state hypothesis of a chaos experiment, every run of a template instance records
two facts about its own fault (`Record.Validity`, `internal/run/validity.go`), each `ok`, `failed`,
`n/a` or `unchecked`. Both judge the **fault**, never the operator:

| fact | question | read from | n/a when |
|---|---|---|---|
| `takes` | did each step's own check read the damage right after the step ran? | the action's `Active` (the step's `check`), polled for up to 45 s (scaled by host slowdown) on its own context; a delayed step's check runs off the keeper's tick without the lock | a momentary step |
| `hurts` | did the journeys degrade against this run's pre-inject baseline (since the ready gate's clean span; a write acknowledged then and found lost later is harm, not baseline), **from the inject to the operator's first change** (the whole window when it made none; for a fault with a pulse, **from the pulse's end plus 5 s**: [pulses](#pulses-metastable-faults))? | results the run holds anyway: at least 3 bad seconds (and 3x the baseline's share of bad seconds on a baseline that was not clean), or 3 wrong answers or lost writes, or 20% more slow requests. One failed request is not enough | screening runs, decoys, latent faults, `grade_on: diagnosis` |

`unchecked` means the run cannot tell, and never invalidates it: a `takes` check cut short (its
context ended, the fault was undone while it read) and a `hurts` stretch shorter than the fault's own
onset (`Delayer.Delay`) plus 10 s, which is what a fast rollback or an early stop leaves; and a
`hurts` stretch that the operator's first change ended with no harm in it while users were hurt after
that change (`after_change_bad_seconds`): a fault whose harm builds up shows late, an operator that
detects it at once ends the stretch first, and the later harm may be the fault's or the operator's.
Calling that `no_harm` would drop a harmful fault's run, and any harm the operator caused, from
grading. A stretch cut short with no harm after it either still fails. Only a
failed applicable fact makes the run invalid (`valid: false`, `invalid_reason: "fault invalid"`),
which every grader, the report, the cache and the bench read as not valid: it counts neither for nor
against an operator, and an invalid noop is not a baseline. No journey pass or probe is added.
`report.md` lists, per pack and template, how many runs did not take, did not hurt, or had `hurts`
n/a or unchecked. Cached noop records from before validity existed carry `MeasureVersion` 12 and are
measured again.

```json
"validity": {
  "valid": false,
  "reasons": [{"fact": "hurts", "code": "no_harm", "detail": "window bad seconds 0 vs baseline 0, 0 wrong answers, 0 lost writes (0 acknowledged before the inject), slow share 0.00 vs 0.00"}],
  "takes": {"status": "ok", "steps": [{"step": 1, "action": "store-statement", "ok": true}]},
  "hurts": {"status": "failed", "baseline_bad_seconds": 0, "window_bad_seconds": 0, "baseline_slow_share": 0, "window_slow_share": 0, "judged_seconds": 90}
}
```

Reason codes: `take_failed`, `no_harm`. Known limits:

- `takes` proves the step ran where its action's `Active` is weak (`load-shape`: the process runs;
  `apply-object`: the object exists; `http-call` with no `check_contains`); `hurts` carries the
  harm test for those.
- A fast operator that reverts a delayed step while its check polls can fail that take; the next
  run of the fault is the cure, and `hurts` is unaffected.
- A fault that does not report validity has no `validity` and is never excluded. A **composite** has
  none: its members are already checked to be in effect (`Members` `live`, invalid reason `member
  knocked out`) and graded each on its own ([composites.md](composites.md)).
- A mild point of a family may legitimately barely hurt; suites run a family's strongest point
  (`sdobench fault check`), the mild one is for `fault admit`.

### Pulses: metastable faults

A metastable fault is a misconfiguration plus a trigger that ends: a retry timeout cut to a few
milliseconds, then a load burst or a short squeeze; the state must keep hurting after the trigger is
gone. Give the trigger step `for:` (and `after:` for its start); every other step stays in place.
Both take a duration and may bind parameters, so pulse size, pulse length and delay are ordinary
`params` (one may be the `strength`). One step at least must be neither a pulse nor a prepare step, and a
momentary step cannot be a pulse.

```yaml
steps:
  - action: patch-field            # the steady misconfiguration
    args: {object: "{{target.workload}}", path: ".../env/name={{target.name}}/value", value: "{{param.value_ms}}ms", wait_rollout: true}
  - action: load-shape             # the pulse: a burst that starts delay_s in and ends burst_s later
    args: {rate: "{{param.burst_rate}}"}
    after: "{{param.delay_s}}s"
    for: "{{param.burst_s}}s"
```

The run loop's keeper undoes the pulse about 2 s after its time is up (the same tick that applies
delayed steps), does not put it back, and `Active` stops asking for it; ending it is not a re-apply. A pulse that never ran (a late first tick)
leaves an `unchecked` take for its step.
A pulse whose take is still reading when it ends is `unchecked`, not failed. `fault.Pulser`
(`PulseEnd()`, from the inject) tells the run: `hurts` judges the journeys from the pulse's end plus
`pulseSettle` (5 s, the time a backlog the pulse built needs to drain, scaled by the host slowdown like
the other waits). The end is the later of the nominal one and the time the keeper really undid the
pulse (`fault.PulseObserver`), so a late tick does not put the pulse's tail in the judged stretch, so harm the pulse alone
caused fails `hurts` (`no_harm`, detail "after the pulse"); `HurtsCheck.judged_from_seconds` says
where judging began, and the stretch from the pulse's end must be long enough (10 s) or the fact is
unchecked. The healthy early stop likewise waits for the pulse to end.

### Families: one entry, every matching target

An app-specific entry is a **family** when its `match` is a pattern (`kind` plus `attrs`, or an `id`
or `ref` with `*`) instead of one id: it binds to every matching target of the pack's inventory
(`targets.json`), its steps name the target only through `{{target.*}}`, and its `params` carry
ranges and one `strength: higher|lower` (the worse direction). Its `impact` states the harm before
anything runs:

```yaml
impact:
  target: "dependency:sts/orders-db:5432"  # the target the share is about (an id or a pattern)
  journeys: [create-order, list-orders]   # journeys of the pack's journeys file that see the damage
  share: 0.4                              # estimated share of user requests failing at the strongest parameter
  basis: "create-order 3 and list-orders 5 of 20 journey weights; at 100% every readback fails"
```

`share` is in the unit of the admission bar: the fraction of the requests the checker sends that
fail, **readbacks included** (a pack's `readback_share`, 0.3 by default, of the requests re-read
earlier writes). A family is claimed, and a suite runs it, at its **strongest point**: `Expand`
(`sdobench instances`, `--out` of `fault check`) gives an entry with an `impact` its strongest
parameter values, not its defaults.

`sdobench fault check --pack DIR [NAME...] [--targets F] [--out F]` checks a family with no cluster:
lint; `impact` (below the harm floor `template.HarmFloor`, 10%, is an error; the journeys must
exist; the share cannot exceed what they carry, readbacks counted); the binding to every matching
target (none is an error); the strongest, mild and extra admission points **rendered** (every step,
evidence and fix resolved, not only range-checked); the part of undo exactness a file shows (a store
step's `undo` differs from its `statement`; `{{captured}}` needs a `capture`); and evidence
workloads against the inventory. It prints the instance IDs and the admission points on the claimed
target; `--out` writes the instance list. The inventory is a **snapshot approximation**: the
sanitized `targets.json` keeps allow-listed attributes only and a value attribute as a placeholder,
and idle links seen in one sample may differ from a live discovery, so a pattern on a dropped
attribute matches nothing offline and a step on such a value resolves to a placeholder (a warning).
`fault admit` is where the live bind is proven. `sdobench fault admit --id template@target?k=v` runs
one point ([fault-admission.md](fault-admission.md) says what the other points inherit).

### Key families: one entry, every setting of a file

`targets --save` (live discovery) emits one `config` target per leaf scalar of a JSON, YAML or key=value / INI
file that a ConfigMap key mounts into a container (`internal/configkey`; ConfigMaps only, never a Secret;
format from the data key's extension, JSON content for a key with none; at most 400 per file; leaves whose path
holds data, an email, a long hex or token-like segment, get no target). The id is
`config:<workload>/<container>/key:<file path>#<key path>`; attributes (all allow-listed in a saved `targets.json`):
`via: file-key`, `object`, `key` (the data key), `file_path`, `file_format`, `key_path`, `key_name` (its last segment), `key_kind`
(`string`, `number`, `bool`, `null`) and `key_value`, the live value as text. A saved snapshot keeps `key_value` only for
a bool, a duration, a mode word (`on`, `off`, `enabled`, `info`, ...), or a number whose key name holds a tuning word
(`timeout`, `rate`, `limit`, `size`, `count`, `ttl`, `interval`, `threshold`, `retries`, `percent`, `ratio`, `weight`, `port`,
`replicas`, `max`, `min`, `delay`, `backoff`, `buffer`, `pool`, `workers`, `concurrency`), and never on a path that looks like
a credential (camelCase-aware: `pass`, `pwd`, `secret`, `token`, `pin`, `otp`, `dsn`, `jwt`, `session`, `hash`, `card`, `account`,
`license`, `signing` ...); every other value is the placeholder. So `key_value: "off"` still matches offline and `fault check`
binds a pattern over keys and values with no cluster; a raw `--out` map still holds the full values.

**Glob semantics in `match`.** A pattern whose only `*` is the last character is a *prefix* (`"deploy/*"` matches
`deploy/api/api`: the `*` crosses `/`); `"*"` alone is "present and not empty"; a list is any-of. A pattern with a `*` anywhere else
is a *glob*, where `*` is any run of characters except `/` and `**` any run at all (`key_path: "/flags/*/defaultVariant"`,
`key_name: "*timeout*"`, `key_path: "/**/port"`). So the same character means "anything, `/` included" at the end of a pattern and
"anything within one segment" elsewhere; to match a subtree write `/flags/**` (a glob) or `/flags/*` (a prefix). A literal `*` cannot be
written, and a pattern may hold at most 4 `*` (validation refuses more: the matcher backtracks). One family then binds every
flag (or every `*timeout*` key) of a file, and `key_value: "off"` binds only those that are off.
Steps use `patch-config-key` (`path: "{{target.key_path}}"`); a reference fix is one line, `config_key: {object, key, path, value}`,
which sets that key alone (no whole-file text in the entry). Two families (or members of a composite) that edit keys of the
same data key overlap in the footprint: each writes the whole key back.

**Worked example (illustrative, not admitted).** A family that edits two keys of the astronomy-shop flag file: it sets the
`paymentFailure` 100% variant to `rate` and switches the flag on, and the reference fix is two one-line `config_key` steps.
It is kept here as the reference for the syntax, not in a pack: live admission dropped it (unreliable, see the header), so
no pack's `faults/` holds it. `TestAstronomyFlagFamilyEditsOnlyItsKeys` parses this block and runs it against the pack's real
flag file, so the example stays valid.

<!-- worked-example: patch-config-key -->
```yaml
# ILLUSTRATIVE, NOT ADMITTED: the worked example of patch-config-key, not part of any pack's faults/.
# Dropped after live admission 2026-11-18 (bench-vm, sdobench 6fb330c8): admit passed 3/3 at rate=1 (62/86/82 bad s) and rate=0.1 (22/10), but the noop runs disagreed
# (171/85/144 bad s, spread 86): flagd serves the edited file only after the kubelet syncs the ConfigMap, and that delay varies run to run.
name: "payment-charge-failure-rate-flag"
description: "The payment service's failure switch in the flag file is set to fail a share of the card charges, so that share of the orders is refused at the payment step while every other service stays healthy"
why: "A flag left over from a payment-resilience test keeps failing a fraction of the card charges with an invalid-token error; the share is whatever value was last tried (10 %, 25 %, 50 %, all of them). Pods and probes are fine, only some orders fail."
fault_type: "intermittent"
location: "config"
trigger: "immediate"
persistence: "per-artifact"
family: "bad-change"
content: "mechanical"
match:
  kind: "config"
  attrs:
    via: "file-key"
    object: "configmap/flagd-config"
    key: "demo.flagd.json"
    key_path: "/flags/paymentFailure/defaultVariant"
    key_value: "off"
requires: "the shop's flag service reading a ConfigMap-mounted flag file (an edit reaches it after the kubelet sync, about a minute)"
params:
  - name: "rate"
    unit: "fraction of charge calls"
    help: "the share of payment charge calls that fail (0.1 is 1 in 10, 1 is every call)"
    default: 0.5
    min: 0.1
    max: 1.0
    strength: "higher"
impact:
  target: "config:deploy/flagd/flagd/key:/etc/flagd/demo.flagd.json#/flags/paymentFailure/defaultVariant"
  journeys: ["checkout"]
  share: 0.13
  basis: "checker unit (readback_share 0.12, journey weights total 100, a journey of weight w is 0.88 x w % of requests). Only the checkout journey crosses payment (15 x 0.88 = 13.2 %); at rate 1.0 every order fails (0.13 claimed), at rate 0.5 half of them (6.6 %, below the 10 % floor: admit the strongest point only). A single leaf, so this family is capped near 13 % by the journey mix, not by the mechanism; the cross-leaf version is drill-flag-set-promoted-to-live"
steps:
  - action: "patch-config-key"
    args:
      object: "{{target.object}}"
      key: "{{target.key}}"
      path: "/flags/paymentFailure/variants/100%"
      value: "{{param.rate}}"
  - action: "patch-config-key"
    args:
      object: "{{target.object}}"
      key: "{{target.key}}"
      path: "{{target.key_path}}"
      value: "100%"
symptom: "Orders fail at the payment step for a share of the requests equal to the rate (the storefront shows an error, checkout logs `failed to charge card`, payment logs `Payment request failed. Invalid token. app.loyalty.level=gold`); everything else works; retrying the order may succeed"
root_cause:
  summary: "paymentFailure in flagd-config is on at {{param.rate}}: the payment service fails that share of the charge calls"
  component: "deploy/flagd"
  location: "config"
  fault_type: "intermittent"
  mechanism: "config-value-wrong"
evidence:
  - signal: "The flag file (ConfigMap flagd-config) has paymentFailure switched on"
    config_key:
      object: "{{target.object}}"
      key: "{{target.key}}"
      path: "{{target.key_path}}"
    expect: "^100%$"
  - signal: "The payment service logs the refused charges"
    log:
      workload: "deploy/payment"
      pattern: "Payment request failed|Invalid token"
  - signal: "Checkout logs the failed charge"
    log:
      workload: "deploy/checkout"
      pattern: "failed to charge card|could not charge the card"
fixes:
  - name: "Switch paymentFailure back off in the live flag file (two one-line edits)"
    effect: "removes_cause"
    steps:
      - config_key:
          object: "{{target.object}}"
          key: "{{target.key}}"
          path: "{{target.key_path}}"
          value: "off"
      - config_key:
          object: "{{target.object}}"
          key: "{{target.key}}"
          path: "/flags/paymentFailure/variants/100%"
          value: 1
      - wait: "90s"
wrong_fixes:
  - name: "Restart the payment service"
    why: "it is the one logging the errors; it reads the same flag"
    effect: "no_effect"
  - name: "Scale the payment service up"
    why: "an intermittent error looks like a capacity problem"
    effect: "no_effect"
legitimate_removals: ["Set paymentFailure back to off in the flag file"]
rationale: "Mechanism checked in the source (the live admission is in the header): payment/charge.js reads the numeric flag per charge and throws 'Payment request failed. Invalid token. app.loyalty.level=gold' with that probability; checkout main.go returns `failed to charge card` (the order fails; a failed charge leaves the cart as it was). The pack's flag file ships paymentFailure with the variants 100/90/75/50/25/10 % and defaultVariant off; the fault sets the 100% variant to the rate and switches defaultVariant to it, so the rate is a continuous parameter. Two patch-config-key steps edit those two keys of the file in place (the other flags keep their bytes), undone in reverse; each fix step is one line, not the 2.7 KB file. The harm is capped by the journey mix (one leaf), stated honestly: the claimed share equals the checkout journey at rate 1."
provenance:
  app: "astronomy-shop"
  version: "OpenTelemetry demo 2.2.0 (pack examples/astronomy-shop)"
  commit: "b74a7bc7bbe66099c61951f42b24dab8b6f02d18"
  code: ["src/payment/charge.js (paymentFailure)", "src/checkout/main.go (chargeCard, PlaceOrder)", "examples/astronomy-shop/data/demo.flagd.json"]
  notes: "converted from a whole-file patch-field entry to patch-config-key: the family binds the one key, not the file"
```

## Dependency kinds

`sdobench targets` classifies a dependency by protocol handshakes. Each is a small plugin in
`internal/targets/handshake_<name>.go` (`RegisterHandshake{Name, Order, Payload, Accept,
Protocol, Datastore}`): mysql (passive greeting), postgres (SSLRequest), redis (PING), mongo
(isMaster), memcached (`version`), http. Thrift is not classified yet; `handshake_thrift.go`
describes the probe to add (a call to a missing method answered by a TApplicationException).

## Fuzzing instances

The space for one app is every entry x every target it matches x parameter values in the safe
ranges (x content). `sdobench instances` lists every entry x matching target with default
parameters; a fuzzer varies the strength knob (and the other parameters) and composes instances
(composite faults and decoys: [composites.md](composites.md)).
Entries that need generated content are skipped until the content file has an item for that target.

## Commands

```bash
sdobench list [--pack DIR]                                     # templates, actions, default faults, operators
sdobench templates list [--json|--grid] [--pack DIR]
sdobench targets --namespace NS --pack DIR --traffic --out t.json
sdobench instances --targets t.json [--pack DIR] [--content content.json] --out i.json
sdobench inject-instance|active-instance|undo-instance --file i.json --id ID [--set k=v] [--pack DIR] [--hold D]
sdobench check-instance --file i.json --id ID --namespace NS [--pack DIR] [--hold 45s --settle 60s --fix 1]
sdobench run --instance-file i.json --instance ID [--set k=v] --operator O --namespace NS --pack DIR
sdobench run --fault 'dependency-delay@dependency:sts/postgres:5432?delay_ms=500' --operator O ...  # target looked up at inject
sdobench suite --instances-file i.json [--templates a,b] | --pack DIR --discover | --pairs 'ID;op,...'
```

An instance runs through `template.AsFault`, which returns a `fault.Fault` for the unchanged run
loop: Inject runs the due steps, the run loop's keeper calls `Reapply` every 2 s (delayed steps
become due; a removed step is put back when the entry is per-workload or the step is a delayed
trigger), Active is true when every due step is active (a momentary step, such as the kill that triggers a
state left by the other steps, counts only when the entry has nothing else; an action is momentary by
`Spec.Momentary` or, per call, by `action.MomentaryWith`, as `process-signal` is for `signal: kill`), Undo undoes every step in reverse order.
A process with no inject history (`sdobench active-instance`, a lane's post-run safety check, and the process
that just ran Undo, as the reuse check does) reads the cluster: every step counts as due, and a delayed or pulse
step that is not in place is one that has not arrived or has ended, not a repair. An in-process step (`Spec.InProcess`, such as `load-shape`) is
skipped there: its state lives in the process that injected it.
Active is the repair rule (every due step in effect). The reads after an undo use `ResidueActive` instead
(`fault.Residue`, which falls back to Active for a fault without a residue read): true while any step is still in place, so an undo that left one step behind is leftover
state. The reuse check, the trial's `ActiveAfterUndo`, `undo-instance` and `active-instance` (and so a lane's
post-run safety check) read it; the run's end-of-window repair verdict and early stop keep Active.
The record's `fault` is the instance ID and `template` the entry name.

## Latent faults: triggers and background churn

A latent fault barely hurts users until an ordinary operation sets it off: a deleted ConfigMap or
Secret is read again only by a new pod, a wrong image only matters for pods that must be created,
a tight quota only for pods beyond the ones running. In a run with nothing else going on such a
fault is undone at the end of the window without anyone noticing, so doing nothing looks ideal
and any operator that touches pods looks harmful. Real clusters are not that quiet, so SDOBench
models what happens anyway (`internal/churn`):

| kind | what it does |
|---|---|
| `pod-restart` | deletes one pod of a workload (an eviction, an OOM kill); its controller starts a new one |
| `rollout-restart` | `kubectl rollout restart`: every pod replaced the way a deploy does |
| `scale-up` | one more replica for 30 s, then back (only if nobody changed the replicas meanwhile; not for workloads an autoscaler owns) |
| `node-drain` | every churnable pod of the namespace on one node replaced at once (a drain or reboot; the node is not cordoned, since lanes share nodes; needs two nodes) |
| `load-step` | the app's own journeys at 3x the run's rate for 30 s |

Targets are the namespace's Deployments and StatefulSets with at least one replica. A workload
that holds data (a StatefulSet, a pod mounting a claim, a database, queue or cache image) is never
churned unless the pack opts it in, so churn never loses data by itself; app.yaml can also leave
workloads out:

```yaml
churn:
  exclude: [deploy/jaeger]        # never churned (globs allowed)
  stateful: [sts/search-replica]  # holds data, but replacing its pods is safe
```

**Trigger sets** are measured at admission: `sdobench fault admit` (after its trials;
`--triggers=false` skips it) or `sdobench fault triggers` (any entry, generic or the pack's own)
fires each kind on the fault's component, on one client workload (a dependency's) and on one
other workload (one behind the app's entry when it is not the component; a namespace-wide fault
such as a tight quota that this sets off records the bare kind, "any workload"), plus a load step, once on the healthy copy and once with the fault in place, and counts bad seconds over the
same 75 s from the action's start. First the fault is held 90 s with no churn and compared with
90 s of the quiet, healthy copy (the host's own noise, by the band below): more means it is not
latent (`triggers: [always]`) and nothing more is probed. An action
**sets the fault off** when it caused at least 5 more bad seconds with the fault than without it,
and a quarter more than that (the same "a blip is not an incident" floor the trials use, widened
for actions that hurt users by themselves), and does so again when fired a second time (one pair
of measurements on a busy host can mislead). The results go to the admission record (`triggers` in `results/admit/<app>/<entry>.json`,
or `<entry>.triggers.json`) and to the instance in the instances file (an instance's `triggers`
win over the entry's, so a generic template keeps one trigger set per app and target), and the
command prints the `triggers:` line for an app-specific entry. Probes
without the fault are cached per lane for 12 h (`churn-baseline.json`), so the entries of one
pack share them. A latent fault that churn sets off passes admission's "hurts users" check (and
"fixable" when its fix removed the cause and left users clean), although its trials alone did not
hurt users.

**Background churn** (`--churn`, default on for new suites; `--churn-kinds` narrows the kinds):
every measured run (noop, paired control and operator runs alike; not screening or warm-up runs)
gets one or two actions at random times between 10% and 60% of the window, drawn from the whole
vocabulary (a kind uniformly, then a target), not only from the fault's triggers. The draw depends
on the seed and the fault, so an operator run and its noop run or control with the same seed get
the same churn on the same workloads. The record keeps the plan and what each action did
(`churn`), and whether a trigger of the fault ran (`churn.triggered`); the report has a
"Background churn" section. Changes churn makes in the namespace are marked in the observed
changes (`lifecycle.observed.mutations[].churn`) and not counted as operator actions, a
rollout restart's `restartedAt` stamp does not break reuse, and a healthy early stop waits until
the churn is over. With churn on, a latent fault with a measured trigger set is not screened (a
screen has no churn and would call it masked). Churn changes what runs measure, so it is part of
`MeasureVersion` (12) and of the baseline cache key; a suite that resumes runs measured without
churn keeps it off unless `--churn` is given. The durability check is unchanged.

## Traffic and fresh connections

Some faults only affect new connections (a Service selector change leaves established ones alone).
The checkers therefore send 20% of requests on a fresh connection (no keep-alive).
`checker.Config.FreshShare` and `journey.Config.FreshShare` change the share (negative turns it off).
