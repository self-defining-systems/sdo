#!/usr/bin/env bash
# Pull the pinned images and load them into the kind nodes that lack them (idempotent).
#
# The eight Blueprint services are published on Docker Hub with a single tag, `latest`, so each is pinned by the
# digest of that image as of 2025-08-22: pulled by digest, checked, and tagged locally as
# blueprint-hotel/<service>:<first 12 hex of the digest> (the tag the manifests use). The tag therefore names the content.
set -euo pipefail
CLUSTER="${KIND_CLUSTER:-sdobench}"
# local tag | upstream repository | digest
SERVICES=(
  "frontend-service 777lefty/docker-frontend-service-container f8f8f2345c60bb2a4af74970a5fa09503d19fcf83cf277fb3aa22c7bb72a5487"
  "geo-service      777lefty/docker-geo-service-container      baabf51dcae4a2f92a7c3b6fd8deff0fe067f59ecdfe76f892da19e8b95a5e1c"
  "profile-service  777lefty/docker-profile-service-container  360ca11f17db4487e396b2e25f711d890501c2209666e1ced2096229e45f1184"
  "rate-service     777lefty/docker-rate-service-container     4bd401cbc2ddcd4b32daa6cfe5af4777aa14d8135652a3888546a273e4b128f4"
  "recomd-service   777lefty/docker-recomd-service-container   834b68108041da4a2ed65b19a13e043f372a9c83505127d3b893a661f0287f93"
  "reserv-service   777lefty/docker-reserv-service-container   f40c8aecd6ac89cb440699a8964f5e488db57855d0cd7a17e616f220775296df"
  "search-service   777lefty/docker-search-service-container   7f8fc1950a72f442c8e743bafa226ad81ad6180bf645fa2f35643aa0db9f327c"
  "user-service     777lefty/docker-user-service-container     051f0d5c94226173a0834706651ab48b7c5e7ae5f3bd5302fb81b1589c604b9a"
)
THIRD_PARTY=(mongo:4.4.6 memcached:1.6.7)
IMAGES=()
for row in "${SERVICES[@]}"; do
  read -r name _ digest <<<"$row"
  IMAGES+=("blueprint-hotel/$name:${digest:0:12}")
done
IMAGES+=("${THIRD_PARTY[@]}")
if [ "${1:-}" = --list ]; then printf '%s\n' "${IMAGES[@]}"; exit 0; fi

for row in "${SERVICES[@]}"; do
  read -r name repo digest <<<"$row"
  local_tag="blueprint-hotel/$name:${digest:0:12}"
  docker image inspect "$local_tag" >/dev/null 2>&1 && continue
  for try in 1 2 3; do docker pull -q "$repo@sha256:$digest" >/dev/null 2>&1 && break || sleep 3; done
  docker image inspect "$repo@sha256:$digest" >/dev/null 2>&1 \
    || { echo "blueprint-hotel: cannot pull $repo@sha256:$digest" >&2; exit 1; }
  docker tag "$repo@sha256:$digest" "$local_tag"
done
# nodes that hold an image are left alone; a failed docker pull or kind load falls back to the node's own crictl pull
# (not for the blueprint-hotel/* tags: they exist only in the host's docker, so a node cannot pull them)
exec "$(dirname "$0")/../../deploy/ensure-images.sh" "$CLUSTER" "${IMAGES[@]}"
