#!/usr/bin/env bash
# Make sure the kind nodes hold the socialNetwork images (idempotent): a local <repo>:sdobench if
# present, else the upstream public image pulled and tagged; loaded into nodes that lack it.
set -euo pipefail
export PATH=$HOME/.local/go/bin:$HOME/.local/bin:$PATH
CLUSTER="${KIND_CLUSTER:-${CLUSTER:-sdobench}}"
TAG=sdobench
HERE="$(cd "$(dirname "$0")" && pwd)"
ensure_image() { # repo upstreamtag
  local repo=$1 up_tag=$2
  if ! docker image inspect "$repo:$TAG" >/dev/null 2>&1; then
    docker pull "$repo:$up_tag" && docker tag "$repo:$up_tag" "$repo:$TAG"
  fi
  # nodes that hold it are left alone; a failed kind load falls back to the node's own crictl pull,
  # which only works for an image a registry has (this :sdobench tag exists on the host's docker only)
  "$HERE/../../deploy/ensure-images.sh" "$CLUSTER" "$repo:$TAG"
}
ensure_image deathstarbench/social-network-microservices latest
ensure_image yg397/openresty-thrift xenial
ensure_image yg397/media-frontend xenial
