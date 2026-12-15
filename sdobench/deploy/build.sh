#!/usr/bin/env bash
# Build sdobench/shop:<content hash of app/shop> and load it into the kind cluster.
# up.sh computes the same tag, so run this again after changing app/shop.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
source "$HERE/lib.sh"
IMG=sdobench/shop:$(tree_hash "$HERE/../app/shop")
docker build -t "$IMG" "$HERE/../app/shop"
kind load docker-image "$IMG" --name "${KIND_CLUSTER:-sdobench}"
echo "image ready: $IMG"
