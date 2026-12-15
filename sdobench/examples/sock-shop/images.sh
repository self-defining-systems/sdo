#!/usr/bin/env bash
# Pull the pinned images and load them into the kind nodes that lack them (idempotent).
set -euo pipefail
CLUSTER="${KIND_CLUSTER:-sdobench}"
IMAGES=(
  weaveworksdemos/carts:0.4.8
  weaveworksdemos/catalogue:0.3.5
  weaveworksdemos/catalogue-db:0.3.0
  weaveworksdemos/front-end:0.3.12
  weaveworksdemos/orders:0.4.7
  weaveworksdemos/payment:0.4.3
  weaveworksdemos/queue-master:0.3.1
  weaveworksdemos/shipping:0.4.8
  weaveworksdemos/user:0.4.7
  weaveworksdemos/user-db:0.3.0
  mongo:3.4
  redis:5.0-alpine
  rabbitmq:3.6.8-management
)
# nodes that hold an image are left alone; a failed docker pull or kind load falls back to the node's own crictl pull
exec "$(dirname "$0")/../../deploy/ensure-images.sh" "$CLUSTER" "${IMAGES[@]}"
