#!/usr/bin/env bash
# Deploy GitLab (pinned upstream Helm chart + app-owned PostgreSQL/Redis/object store, see README.md) into
# $NAMESPACE, expose the webservice as a NodePort, wait until the app really works, seed projects and a
# root password for the journeys. Idempotent: a second run upgrades the release and skips seeding that exists.
set -euo pipefail
cd "$(dirname "$0")"
export PATH=$HOME/.local/go/bin:$HOME/.local/bin:$PATH
NAMESPACE="${NAMESPACE:-gitlab}"
CLUSTER="${KIND_CLUSTER:-${SDOBENCH_KIND_CLUSTER:-sdobench}}"  # the lane sdobench passes wins over the shell default
CTX="${KUBE_CONTEXT:-kind-$CLUSTER}"
RELEASE=gitlab
SVC=gitlab-webservice-default
# Synthetic, throwaway; also in journeys.yaml (plain and in the Basic auth header) and faults/*.yaml. set_token
# accepts any string; the suffix is kept under 20 characters so the literal does not look like a real GitLab token.
TOKEN="glpat-bench-synthetic"
PROJECTS="${PROJECTS:-3}"
CACHE="${SDOBENCH_CACHE:-$HOME/.cache/sdobench}/gitlab"
k() { kubectl --context "$CTX" -n "$NAMESPACE" "$@"; }
t0=$(date +%s)
log() { echo "[$(( $(date +%s) - t0 ))s] $*"; }

# --- fetch and verify the pinned upstream chart (cached) ---
# A release variant (releases/<version>/, README.md "Other releases") sets GITLAB_PINS and GITLAB_VALUES.
PINS="${GITLAB_PINS:-pins.json}"
VALUES=(-f values-sdobench.yaml)
if [ -n "${GITLAB_VALUES:-}" ]; then VALUES+=(-f "$GITLAB_VALUES"); fi
pin() { python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["gitlab_chart"][sys.argv[2]])' "$PINS" "$1"; }
CHART_NAME=$(pin name)
CHART_VER=$(pin version)
CHART_URL=$(pin url)
CHART_SHA=$(pin sha256)
mkdir -p "$CACHE"
ARCHIVE="$CACHE/$CHART_NAME-$CHART_VER.tgz"
verify() { [ -f "$ARCHIVE" ] && [ "$(sha256sum "$ARCHIVE" | cut -d' ' -f1)" = "$CHART_SHA" ]; }
if ! verify; then
  log "fetching $CHART_URL"
  curl -fsSL --retry 3 -o "$ARCHIVE.part.$$" "$CHART_URL"   # per process: lanes on one host share the cache
  mv "$ARCHIVE.part.$$" "$ARCHIVE"
  verify || { echo "sha256 of $ARCHIVE does not match the pin $CHART_SHA" >&2; rm -f "$ARCHIVE"; exit 1; }
fi

# --- assemble the umbrella chart: our chart + the unmodified upstream chart as a subchart (the lane's own dir) ---
# Scratch is per lane and per process: lanes on a host share $CACHE and the namespace name, so never key a
# path under $CACHE by the namespace alone. Only the archive and the snapshots there are shared (written atomically).
LANE_ID=$(printf '%s' "$CTX" | tr -c 'A-Za-z0-9._-' '_')
BUILD="${WORK_DIR:-$CACHE/build-$LANE_ID-$NAMESPACE-$$}/chart-build"
find "$CACHE" -mindepth 1 -maxdepth 1 -type d -name 'build-*' -mmin +2880 -exec rm -rf {} + 2>/dev/null || true   # left by failed runs
rm -rf "$BUILD"
mkdir -p "$BUILD"
cp -r chart "$BUILD/chart"
tar -xzf "$ARCHIVE" -C "$BUILD/chart/charts"
[ -f "$BUILD/chart/charts/$CHART_NAME/Chart.yaml" ] || { echo "archive does not unpack to $CHART_NAME" >&2; exit 1; }

# --- snapshot (README.md, "Snapshot"): a new namespace starts from the seeded state a fresh deploy saved ---
# The key covers this script, snapshot.sh, the seed size and the full render in this namespace (charts, values,
# every image reference). A restore that fails anywhere below drops the snapshot and deploys fresh (EXIT trap).
SNAPSHOT="${SDOBENCH_SNAPSHOT:-on}"   # on | off | save (deploy fresh, then save: the fallback after a failed restore)
FRESH_NS=0
if ! helm --kube-context "$CTX" -n "$NAMESPACE" status "$RELEASE" >/dev/null 2>&1 &&
  [ -z "$(kubectl --context "$CTX" -n "$NAMESPACE" get pvc -o name 2>/dev/null)" ]; then
  FRESH_NS=1
fi
SNAP=""
RESTORING=0
if [ "$SNAPSHOT" != off ] && [ "$FRESH_NS" = 1 ]; then
  SNAP_ROOT="$CACHE/snapshots"
  SNAP="$SNAP_ROOT/$({ echo "gitlab-snapshot-v2 PROJECTS=$PROJECTS"; cat up.sh snapshot.sh
    helm template "$RELEASE" "$BUILD/chart" -n "$NAMESPACE" "${VALUES[@]}"; } | sha256sum | cut -c1-64)"
  mkdir -p "$SNAP_ROOT"
  for old in $(find "$SNAP_ROOT" -mindepth 1 -maxdepth 1 -type d -mmin +2880); do ./snapshot.sh drop "$old"; done
  if [ "$SNAPSHOT" = on ] && [ -d "$SNAP" ]; then
    if ./snapshot.sh usable "$SNAP"; then
      RESTORING=1
    else
      log "snapshot $(basename "$SNAP" | cut -c1-12) not usable: dropped, deploying fresh"
      ./snapshot.sh drop "$SNAP"
    fi
  fi
fi
if [ "$RESTORING" = 1 ]; then
  fallback() {
    local rc=$?
    if [ "$RESTORING" != 1 ] || [ "$rc" = 0 ]; then exit "$rc"; fi
    trap - EXIT
    log "restore from snapshot failed (exit $rc): dropping it"
    rm -rf "${BUILD:-}"
    ./snapshot.sh drop "$SNAP" || true
    ./down.sh || true
    # a fresh deploy needs up to ~9 of the 15 minutes sdobench gives this script; later, fail and let the
    # caller retry (the snapshot is gone and the namespace removed, so the retry is fresh)
    if [ $(($(date +%s) - t0)) -gt 360 ]; then log "no time left for a fresh deploy in this run"; exit "$rc"; fi
    log "deploying fresh"
    exec env SDOBENCH_SNAPSHOT=save ./up.sh
  }
  trap fallback EXIT
  log "restoring the seeded state from snapshot $(basename "$SNAP" | cut -c1-12)"
  ./snapshot.sh restore "$SNAP"
fi

# --- deploy ---
kubectl --context "$CTX" get ns "$NAMESPACE" >/dev/null 2>&1 || kubectl --context "$CTX" create ns "$NAMESPACE"
log "helm upgrade --install $RELEASE (cold start pulls about 11 images and runs database migrations)"
helm --kube-context "$CTX" upgrade --install "$RELEASE" "$BUILD/chart" -n "$NAMESPACE" "${VALUES[@]}" \
  --wait --timeout "$([ "$RESTORING" = 1 ] && echo 270s || echo 14m)"   # a restored copy needs 2-4 min
log "helm release ready"
rm -rf "$BUILD"

# --- entry: the webservice Service is a NodePort (values); wait for the app itself ---
# SDOBENCH_ENTRY_HOST: the lane's entry address when its cluster is not a kind cluster (provider vcluster)
NODEIP=${SDOBENCH_ENTRY_HOST:-$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$CLUSTER-control-plane")}
NODEPORT=$(k get svc "$SVC" -o jsonpath='{.spec.ports[?(@.port==8181)].nodePort}')
BASE="http://$NODEIP:$NODEPORT"
log "entry $BASE"
# /-/readiness is only served to the pod's own address, so ask from inside the webservice pod.
TRIES=$([ "$RESTORING" = 1 ] && echo 24 || echo 90)
for i in $(seq 1 "$TRIES"); do
  if k exec "deploy/$SVC" -c webservice -- sh -c 'curl -sf localhost:8181/-/readiness 2>/dev/null || wget -qO- localhost:8181/-/readiness 2>/dev/null' | grep '"status":"ok"' >/dev/null; then break; fi
  [ "$i" = "$TRIES" ] && { echo "webservice /-/readiness never reported ok" >&2; exit 1; }
  sleep 5
done
log "webservice /-/readiness ok"

# --- admin personal access token (non-interactive, fixed synthetic value) for the journeys and seeding ---
# A re-apply (reuse check, durability probe) finds the token working and skips the slow rails runner.
# A restored copy must already have everything: `need` fails it (and the EXIT trap deploys fresh) instead of seeding.
need() { if [ "$RESTORING" = 1 ]; then echo "restored snapshot lacks $1" >&2; exit 1; fi; }
if [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 30 -H "PRIVATE-TOKEN: $TOKEN" "$BASE/api/v4/user")" = 200 ]; then
  log "admin token works"
else
need "the admin token"
k exec deploy/gitlab-toolbox -c toolbox -- gitlab-rails runner "
u = User.find_by_username('root')
PersonalAccessToken.where(user: u, name: 'sdobench').destroy_all
t = u.personal_access_tokens.build(name: 'sdobench', scopes: [:api], expires_at: 300.days.from_now)
t.set_token('$TOKEN')
t.save!
puts 'admin token created'" 2>&1 | grep -v -i "warning"
fi

api() { # method path [json]; prints body, fails on non-2xx
  local m=$1 p=$2 d=${3:-}
  curl -sf --max-time 60 -X "$m" -H "PRIVATE-TOKEN: $TOKEN" -H 'Content-Type: application/json' ${d:+-d "$d"} "$BASE/api/v4$p"
}
api GET /version >/dev/null
log "API works (authenticated as root)"

# --- seed: projects root/fuzz-1..N with a README, a few issues, and an open merge request in fuzz-1 ---
# Every part is checked on its own, so a run that stopped half way (a lane retried after a failed seed) completes the
# rest: an existing project never hides a missing issue, branch or merge request.
code() { curl -s -o /dev/null -w '%{http_code}' --max-time 30 -H "PRIVATE-TOKEN: $TOKEN" "$BASE/api/v4$1"; }
for n in $(seq 1 "$PROJECTS"); do
  P="root%2Ffuzz-$n"
  if [ "$(code "/projects/$P")" != 200 ]; then
    need "project root/fuzz-$n"
    log "seeding project root/fuzz-$n"
    api POST /projects "{\"name\":\"fuzz-$n\",\"path\":\"fuzz-$n\",\"initialize_with_readme\":true,\"default_branch\":\"main\",\"visibility\":\"private\"}" >/dev/null
  fi
  have=$(api GET "/projects/$P/issues?per_page=100" | python3 -c 'import json,sys;print(len(json.load(sys.stdin)))')
  for j in $(seq $((have + 1)) 3); do
    need "issues of root/fuzz-$n"
    api POST "/projects/$P/issues" "{\"title\":\"seed issue $j\",\"description\":\"seeded by up.sh\"}" >/dev/null
  done
  if [ "$n" = 1 ]; then
    # the new project's repository may take a moment to be readable
    for i in $(seq 1 20); do api GET "/projects/$P/repository/branches/main" >/dev/null 2>&1 && break; sleep 3; done
    if [ "$(code "/projects/$P/repository/branches/seed-change")" != 200 ]; then
      need "branch seed-change of root/fuzz-1"
      api POST "/projects/$P/repository/branches?branch=seed-change&ref=main" >/dev/null
    fi
    if [ "$(code "/projects/$P/repository/files/seed-change.txt?ref=seed-change")" != 200 ]; then
      need "file seed-change.txt of root/fuzz-1"
      api POST "/projects/$P/repository/files/seed-change.txt" \
        '{"branch":"seed-change","content":"seed change","commit_message":"seed: add a file on a branch"}' >/dev/null
    fi
    if [ "$(api GET "/projects/$P/merge_requests?state=opened&source_branch=seed-change" | python3 -c 'import json,sys;print(len(json.load(sys.stdin)))')" = 0 ]; then
      need "the seeded merge request"
      api POST "/projects/$P/merge_requests" \
        '{"source_branch":"seed-change","target_branch":"main","title":"seed merge request"}' >/dev/null
    fi
  fi
done
# branch `ci` of fuzz-1 holds the only .gitlab-ci.yml (pushes to main create no pipelines); the journeys create
# pipelines on it through the API. There are no runners: a pipeline stays pending once sidekiq has processed it.
if ! curl -s -o /dev/null -w '%{http_code}' -H "PRIVATE-TOKEN: $TOKEN" "$BASE/api/v4/projects/root%2Ffuzz-1/repository/files/.gitlab-ci.yml?ref=ci" | grep 200 >/dev/null; then
  need "branch ci of root/fuzz-1"
  log "seeding branch ci of root/fuzz-1"
  curl -s -o /dev/null -H "PRIVATE-TOKEN: $TOKEN" "$BASE/api/v4/projects/root%2Ffuzz-1/repository/branches/ci" -w '%{http_code}' | grep 200 >/dev/null ||
    api POST "/projects/root%2Ffuzz-1/repository/branches?branch=ci&ref=main" >/dev/null
  api POST "/projects/root%2Ffuzz-1/repository/files/.gitlab-ci.yml" \
    '{"branch":"ci","content":"build:\n  script: [\"echo build\"]\n","commit_message":"ci: add a build job"}' >/dev/null
fi
# A restored copy also shows what seeding made with each project: the README in the repository and the open MR.
if [ "$RESTORING" = 1 ]; then
  for n in $(seq 1 "$PROJECTS"); do api GET "/projects/root%2Ffuzz-$n/repository/files/README.md/raw?ref=main" >/dev/null || need "README of root/fuzz-$n"; done
  [ "$(api GET "/projects/root%2Ffuzz-1/merge_requests?state=opened&source_branch=seed-change" |
    python3 -c 'import json,sys;print(len(json.load(sys.stdin)))')" != 0 ] || need "the seeded merge request"
fi
RESTORING=0
if [ "$FRESH_NS" = 1 ] && [ -n "$SNAP" ] && [ ! -d "$SNAP" ] && [ $(($(date +%s) - t0)) -lt 660 ]; then
  log "saving the seeded state as snapshot $(basename "$SNAP" | cut -c1-12)"
  BASE="$BASE" TOKEN="$TOKEN" ./snapshot.sh save "$SNAP" || log "snapshot not saved (the deploy is fine)"
fi
log "up complete; entry $BASE"
