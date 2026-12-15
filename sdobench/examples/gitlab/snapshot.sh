#!/usr/bin/env bash
# Save or restore the seeded state of a fresh GitLab deploy (README.md, "Snapshot"). Called by up.sh only.
#
#   snapshot.sh save DIR      after a fresh, seeded deploy: copy its data and generated Secrets into DIR
#   snapshot.sh usable DIR    exit 0 when DIR is complete, younger than SNAPSHOT_MAX_AGE_MIN and every file
#                             matches its sha256
#   snapshot.sh restore DIR   into a namespace with no release and no PVC: Secrets, PVCs and their data
#   snapshot.sh drop DIR      delete DIR (waits for restores that read it)
#
# Saved: the Gitaly repositories (tar, once Sidekiq is idle), then PostgreSQL (pg_basebackup: an online,
# consistent copy with its WAL), the Secrets the chart's shared-secrets Job generated and the two PVC objects.
# Secret values are never read or printed here: the objects go from kubectl to a 0600 file and back. Not
# saved: Redis (caches and queues; a fresh deploy's is minutes old, an empty one is closer to it than an old
# copy) and the object store (a seeded GitLab keeps nothing in it; save checks, and the chart's bucket Job
# makes the buckets again). Environment: NAMESPACE, KUBE_CONTEXT (as up.sh); BASE and TOKEN for save.
set -euo pipefail
cd "$(dirname "$0")"
NAMESPACE="${NAMESPACE:-gitlab}"
CTX="${KUBE_CONTEXT:-kind-${KIND_CLUSTER:-${SDOBENCH_KIND_CLUSTER:-sdobench}}}"
k() { kubectl --context "$CTX" -n "$NAMESPACE" "$@"; }
log() { echo "snapshot: $*"; }
FILES="gitaly.tar postgresql.tar secrets.json pvcs.json"
PVC_PG=data-gitlab-postgresql-0
PVC_GITALY=repo-data-gitlab-gitaly-0
IDLE_TIMEOUT="${SNAPSHOT_IDLE_TIMEOUT:-180}"
IDLE_INTERVAL="${SNAPSHOT_IDLE_INTERVAL:-5}"
MAX_AGE_MIN="${SNAPSHOT_MAX_AGE_MIN:-1440}"   # seeded objects carry the snapshot's dates: keep them recent

lock() { # shared|exclusive DIR: hold the snapshot root's lock until this process exits
  mkdir -p "$(dirname "$2")"
  exec 9>"$(dirname "$2")/.lock"
  flock "--$1" 9
}

sha() { sha256sum "$1" | cut -d' ' -f1; }

usable() {
  local dir=$1
  [ -f "$dir/manifest.json" ] || { log "$(basename "$dir"): no manifest"; return 1; }
  if [ -n "$(find "$dir/manifest.json" -mmin +"$MAX_AGE_MIN")" ]; then
    log "$(basename "$dir"): older than $MAX_AGE_MIN min"; return 1
  fi
  python3 - "$dir" $FILES <<'PY'
import hashlib, json, os, sys
d, want = sys.argv[1], sys.argv[2:]
m = json.load(open(os.path.join(d, "manifest.json")))
if m.get("format") != 2 or sorted(m.get("files", {})) != sorted(want):
    sys.exit("snapshot: manifest format or file list differs")
for name, digest in m["files"].items():
    h = hashlib.sha256()
    with open(os.path.join(d, name), "rb") as f:
        for b in iter(lambda: f.read(1 << 20), b""):
            h.update(b)
    if h.hexdigest() != digest:
        sys.exit("snapshot: %s does not match its sha256" % name)
PY
}

sidekiq_idle() { # nothing enqueued and no job running, per the admin API
  curl -sf --max-time 20 -H "PRIVATE-TOKEN: $TOKEN" "$BASE/api/v4/sidekiq/compound_metrics" | python3 -c '
import json, sys
m = json.load(sys.stdin)
sys.exit(0 if m["jobs"]["enqueued"] == 0 and sum(p.get("busy", 0) for p in m["processes"]) == 0 else 1)'
}

save() {
  local dir=$1 tmp idle=0 start b pgowner
  : "${BASE:?BASE}" "${TOKEN:?TOKEN}"
  if [ -e "$dir" ]; then log "$(basename "$dir") exists"; return 0; fi
  for b in $(sed -n 's/^    - \(gitlab-[a-z-]*\)$/\1/p' values-sdobench.yaml); do # every bucket still empty
    if ! k exec gitlab-objectstore-0 -- wget -qO- --header='Accept: application/json' "http://localhost:8888/buckets/$b/" |
      grep -q '"EmptyFolder":true'; then
      log "bucket $b is not empty (or unreadable): not saved (the snapshot does not copy the object store)"; return 1
    fi
  done
  start=$(date +%s)
  while [ "$idle" -lt 2 ]; do # twice in a row, IDLE_INTERVAL apart
    if sidekiq_idle; then idle=$((idle + 1)); else idle=0; fi
    if [ $(($(date +%s) - start)) -gt "$IDLE_TIMEOUT" ]; then log "sidekiq not idle within ${IDLE_TIMEOUT}s: not saved"; return 1; fi
    if [ "$idle" -lt 2 ]; then sleep "$IDLE_INTERVAL"; fi
  done
  mkdir -p "$(dirname "$dir")"
  tmp=$(mktemp -d "$(dirname "$dir")/.tmp-XXXXXX")
  chmod 0700 "$tmp"
  trap 'rm -rf "$tmp"' RETURN
  # repositories first: the database never names a commit the copy lacks
  k exec gitlab-gitaly-0 -c gitaly -- tar -cf - -C /home/git/repositories . > "$tmp/gitaly.tar"
  k exec gitlab-postgresql-0 -c postgresql -- sh -c \
    'pg_basebackup -U "$POSTGRES_USER" -D - -Ft -X fetch --checkpoint=fast' > "$tmp/postgresql.tar"
  pgowner=$(k exec gitlab-postgresql-0 -c postgresql -- sh -c 'stat -c %u:%g "$PGDATA"')
  # Secrets the shared-secrets Job made (no Helm ownership, not the release record, not a token): the whole
  # object minus server fields, with the field manager that created it, so a restore makes the same object.
  k get secrets -o json --show-managed-fields | python3 -c '
import json, sys
keep = []
for s in json.load(sys.stdin)["items"]:
    m = s["metadata"]
    if (m.get("annotations") or {}).get("meta.helm.sh/release-name") or m.get("ownerReferences") \
       or s.get("type") in ("helm.sh/release.v1", "kubernetes.io/service-account-token"):
        continue
    updates = [f for f in m.get("managedFields") or [] if f.get("operation") == "Update"]
    labels = m.get("labels") or {}
    if updates and "fieldsV1" in updates[0]: # only the labels of the creating manager: the Job relabels as on a fresh deploy
        owned = updates[0]["fieldsV1"].get("f:metadata", {}).get("f:labels", {})
        labels = {k: v for k, v in labels.items() if "f:" + k in owned}
    meta = {"name": m["name"], "labels": labels, "annotations": m.get("annotations") or {}}
    keep.append({"manager": updates[0]["manager"] if updates else "kubectl-create",
                 "object": {"apiVersion": "v1", "kind": "Secret", "type": s.get("type", "Opaque"),
                            "data": s.get("data", {}), "metadata": meta}})
if not any(s["object"]["metadata"]["name"].endswith("-rails-secret") for s in keep):
    sys.exit("snapshot: no generated rails secret found")
json.dump(keep, sys.stdout)' > "$tmp/secrets.json"
  chmod 0600 "$tmp/secrets.json"
  k get pvc "$PVC_PG" "$PVC_GITALY" -o json | python3 -c '
import json, sys
items = []
for p in json.load(sys.stdin)["items"]:
    s = p["spec"]   # no volumeName and no annotations: the new lane binds and places the claim itself
    items.append({"apiVersion": "v1", "kind": "PersistentVolumeClaim",
                  "metadata": {"name": p["metadata"]["name"], "labels": p["metadata"].get("labels") or {}},
                  "spec": {k: s[k] for k in ("accessModes", "resources", "storageClassName", "volumeMode") if k in s}})
json.dump({"apiVersion": "v1", "kind": "List", "items": items}, sys.stdout)' > "$tmp/pvcs.json"
  python3 - "$tmp" "$pgowner" $FILES <<'PY'
import hashlib, json, os, sys, time
d, owner, names = sys.argv[1], sys.argv[2], sys.argv[3:]
files = {}
for n in names:
    h = hashlib.sha256()
    with open(os.path.join(d, n), "rb") as f:
        for b in iter(lambda: f.read(1 << 20), b""):
            h.update(b)
    files[n] = h.hexdigest()
json.dump({"format": 2, "created": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "pgdata_owner": owner,
           "files": files}, open(os.path.join(d, "manifest.json"), "w"), indent=1)
PY
  if mv -T "$tmp" "$dir" 2>/dev/null; then
    log "saved $(du -sh "$dir" | cut -f1) in $(($(date +%s) - start))s"
  else
    log "another lane saved $(basename "$dir") first"
  fi
}

unpack() { # POD ARCHIVE SUBDIR: copy into the pod, check its sha256 there, unpack with owners and modes kept
  local pod=$1 archive=$2 sub=$3 want got
  want=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["files"][sys.argv[2]])' "$DIR/manifest.json" "$archive")
  got=$(k exec -i "$pod" -- sh -ec 'cat > /tmp/in.tar; sha256sum /tmp/in.tar' < "$DIR/$archive" | cut -d' ' -f1)
  [ "$got" = "$want" ] || { log "$archive arrived in $pod with a different sha256"; return 1; }
  k exec "$pod" -- sh -ec "mkdir -p '/data/$sub'; tar -x -p --numeric-owner -f /tmp/in.tar -C '/data/$sub'; rm /tmp/in.tar"
}

restore() {
  DIR=$1
  local image pgowner pod
  lock shared "$DIR"
  usable "$DIR"
  image=$(sed -n 's/^image:[[:space:]]*//p' chart/charts/postgresql/values.yaml | tr -d '"')
  pgowner=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["pgdata_owner"])' "$DIR/manifest.json")
  kubectl --context "$CTX" get ns "$NAMESPACE" >/dev/null 2>&1 || kubectl --context "$CTX" create ns "$NAMESPACE" >/dev/null
  # one Secret at a time, each with its original field manager; files stay 0600 and are removed
  local sdir
  sdir=$(mktemp -d)
  python3 - "$DIR/secrets.json" "$sdir" <<'PY'
import json, os, sys
for i, s in enumerate(json.load(open(sys.argv[1]))):
    p = os.path.join(sys.argv[2], "%03d" % i)
    with open(os.open(p + ".json", os.O_WRONLY | os.O_CREAT, 0o600), "w") as f:
        json.dump(s["object"], f)
    open(p + ".manager", "w").write(s["manager"])
PY
  for f in "$sdir"/*.json; do
    k create --field-manager="$(cat "${f%.json}.manager")" -f "$f" >/dev/null
  done
  rm -rf "$sdir"
  k create -f "$DIR/pvcs.json" >/dev/null
  for pod in pg:$PVC_PG gitaly:$PVC_GITALY; do # one pod per claim: each lands where the scheduler puts it
    k apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: snapshot-restore-${pod%%:*}}
spec:
  restartPolicy: Never
  terminationGracePeriodSeconds: 0
  securityContext: {runAsUser: 0}
  containers:
  - {name: restore, image: "$image", command: [sleep, "900"], volumeMounts: [{name: data, mountPath: /data}]}
  volumes:
  - {name: data, persistentVolumeClaim: {claimName: ${pod#*:}}}
YAML
  done
  trap 'k delete pod snapshot-restore-pg snapshot-restore-gitaly --ignore-not-found --wait=true >/dev/null 2>&1 || true' RETURN
  k wait --for=condition=Ready --timeout=180s pod/snapshot-restore-pg pod/snapshot-restore-gitaly >/dev/null
  unpack snapshot-restore-gitaly gitaly.tar .
  unpack snapshot-restore-pg postgresql.tar pgdata
  # Recover the base backup here and shut down cleanly: the app's postgres starts as after a normal stop.
  k exec snapshot-restore-pg -- sh -ec "chown $pgowner /data/pgdata; chmod 0700 /data/pgdata
    gosu postgres pg_ctl -D /data/pgdata -w -t 300 -l /tmp/pg.log start -o \"-c listen_addresses='' -c max_locks_per_transaction=256\" >/dev/null
    gosu postgres pg_ctl -D /data/pgdata -w -t 300 -m fast stop >/dev/null; sync"
  k delete pod snapshot-restore-pg snapshot-restore-gitaly --wait=true >/dev/null
  for pod in snapshot-restore-pg snapshot-restore-gitaly; do
    k delete events --field-selector "involvedObject.name=$pod" >/dev/null 2>&1 || true
  done
  touch "$DIR"
  log "restored $NAMESPACE from $(basename "$DIR" | cut -c1-12)"
}

drop() {
  lock exclusive "$1"
  rm -rf "$1"
}

case "${1:-}" in
save) save "${2:?DIR}" ;;
usable) usable "${2:?DIR}" ;;
restore) restore "${2:?DIR}" ;;
drop) drop "${2:?DIR}" ;;
*) echo "usage: snapshot.sh save|usable|restore|drop DIR" >&2; exit 2 ;;
esac
