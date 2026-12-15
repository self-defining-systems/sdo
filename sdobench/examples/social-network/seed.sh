#!/usr/bin/env bash
# Brings the seeded data back on a running copy (app.yaml `seed:`): users 1..USERS, the follow graph and the seed posts.
# up.sh runs it after the deploy; an operator that re-deploys the app restarts every pod (the Redis and memcached
# stores keep nothing across a restart) and the harness runs it again. Idempotent: it returns at once when the
# journeys' reads already see the seed; otherwise it clears every data store of the app and seeds from scratch
# (register is not idempotent-safe: registering twice duplicates the row).
set -euo pipefail
NAMESPACE="${NAMESPACE:-social-network}"
CLUSTER="${KIND_CLUSTER:-${CLUSTER:-sdobench}}"
CTX="${KUBE_CONTEXT:-kind-$CLUSTER}"
USERS="${USERS:-60}"
FOLLOWS="${FOLLOWS:-8}"      # follows per user
POSTS="${POSTS:-3}"          # seed posts per user
k() { kubectl --context "$CTX" -n "$NAMESPACE" "$@"; }
NODEIP=${SDOBENCH_ENTRY_HOST:-$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$CLUSTER-control-plane")}
NODEPORT=$(k get svc nginx-thrift -o jsonpath='{.spec.ports[0].nodePort}')
BASE="http://$NODEIP:$NODEPORT"

for i in $(seq 1 60); do   # the frontend answers through thrift (user-service reachable)
  c=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$BASE/wrk2-api/user-timeline/read?user_id=1&start=0&stop=1" || true)
  [ "$c" = 200 ] && break; sleep 2
done

seen() {   # the seed is visible: the timelines of a user and of a reader of the fan-out journey hold posts
  curl -s --max-time 10 "$BASE/wrk2-api/user-timeline/read?user_id=5&start=0&stop=10" | grep post_id >/dev/null &&
    curl -s --max-time 10 "$BASE/wrk2-api/home-timeline/read?user_id=5&start=0&stop=10" | grep post_id >/dev/null
}
if k get configmap seed-done >/dev/null 2>&1 && seen; then
  echo "seed: already visible, skipping"
  exit 0
fi

echo "seed: clearing the data stores"
k delete configmap seed-done --ignore-not-found >/dev/null
for d in user-mongodb:user:user social-graph-mongodb:social-graph:social-graph post-storage-mongodb:post:post user-timeline-mongodb:user-timeline:user-timeline; do
  IFS=: read -r dep db col <<<"$d"
  k exec "deploy/$dep" -- mongo --quiet "$db" --eval "db.getCollection(\"$col\").deleteMany({})" >/dev/null || true
done
for dep in social-graph-redis home-timeline-redis user-timeline-redis; do k exec "deploy/$dep" -- redis-cli flushall >/dev/null || true; done
for dep in user-memcached post-storage-memcached url-shorten-memcached media-memcached; do
  k exec "deploy/$dep" -- bash -c 'exec 3<>/dev/tcp/127.0.0.1/11211; printf "flush_all\r\nquit\r\n" >&3; cat <&3' >/dev/null || true
done

reg() { curl -s --max-time 10 -d "first_name=first_$1&last_name=last_$1&username=username_$1&password=password_$1&user_id=$1" "$BASE/wrk2-api/user/register"; }
export BASE; export -f reg
# Registration right after the rollout can silently store nothing (the call answers Success); verify the count
# in user-mongodb and, when short, clear the user and social-graph collections and register again.
for attempt in 1 2 3; do
  echo "seed: registering $USERS users (attempt $attempt)"
  seq 1 "$USERS" | xargs -P 16 -I{} bash -c 'reg {} >/dev/null' || true
  have=$(k exec deploy/user-mongodb -- mongo --quiet user --eval 'print(db.user.count())' 2>/dev/null | tail -1 || true)
  [ "${have:-0}" = "$USERS" ] && break
  echo "seed: only ${have:-0}/$USERS users stored; clearing and retrying"
  k exec deploy/user-mongodb -- mongo --quiet user --eval 'db.user.deleteMany({})' >/dev/null || true
  k exec deploy/social-graph-mongodb -- mongo --quiet social-graph --eval 'db.getCollection("social-graph").deleteMany({})' >/dev/null || true
  k exec deploy/social-graph-redis -- redis-cli flushall >/dev/null || true
  sleep 10
done
echo "seed: follow graph ($FOLLOWS follows/user)"
awk -v n="$USERS" -v f="$FOLLOWS" 'BEGIN{srand(42); for(u=1;u<=n;u++){delete seen; c=0; while(c<f){v=int(rand()*n)+1; if(v!=u && !((u,v) in seen)){seen[u,v]=1; c++; print u, v}}}}' |
  xargs -P 16 -L1 bash -c 'curl -s --max-time 10 -o /dev/null -d "user_name=username_$0&followee_name=username_$1" "$BASE/wrk2-api/user/follow"' || true
# users 2..11 follow user 1: the readers of the fan-out journey
seq 2 11 | xargs -P 4 -I{} curl -s --max-time 10 -o /dev/null -d "user_name=username_{}&followee_name=username_1" "$BASE/wrk2-api/user/follow" || true
echo "seed: posts ($POSTS/user)"
for p in $(seq 1 "$POSTS"); do
  seq 1 "$USERS" | xargs -P 16 -I{} curl -s --max-time 10 -o /dev/null \
    --data-urlencode "username=username_{}" -d "user_id={}&post_type=0" \
    --data-urlencode "text=seed post $p by user {} lorem ipsum" "$BASE/wrk2-api/post/compose" || true
done
k create configmap seed-done --from-literal=users="$USERS" >/dev/null
echo "seed: done"
