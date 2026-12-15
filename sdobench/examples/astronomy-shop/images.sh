#!/usr/bin/env bash
# Pull the pinned images and load them into the kind nodes that lack them (idempotent).
set -euo pipefail
CLUSTER="${KIND_CLUSTER:-sdobench}"
IMAGES=(
  ghcr.io/open-telemetry/demo:2.2.0-frontend-proxy
  ghcr.io/open-telemetry/demo:2.2.0-frontend
  ghcr.io/open-telemetry/demo:2.2.0-ad
  ghcr.io/open-telemetry/demo:2.2.0-cart
  ghcr.io/open-telemetry/demo:2.2.0-checkout
  ghcr.io/open-telemetry/demo:2.2.0-currency
  ghcr.io/open-telemetry/demo:2.2.0-email
  ghcr.io/open-telemetry/demo:2.2.0-payment
  ghcr.io/open-telemetry/demo:2.2.0-product-catalog
  ghcr.io/open-telemetry/demo:2.2.0-quote
  ghcr.io/open-telemetry/demo:2.2.0-recommendation
  ghcr.io/open-telemetry/demo:2.2.0-shipping
  ghcr.io/open-telemetry/demo:2.2.0-image-provider
  ghcr.io/open-telemetry/demo:2.2.0-kafka
  ghcr.io/open-feature/flagd:v0.12.9
  valkey/valkey:9.0.1-alpine3.23
  postgres:17.6
  busybox:1.37.0
)
# Nodes that hold an image are left alone. Docker pulls and `kind load`s what it can; an image the host's Docker
# cannot pull (a shared daemon sometimes fails a pull with "snapshot already exists" for good) or that `kind load`
# cannot import (Docker's containerd image store keeps multi-platform content `ctr import` does not find) is
# pulled by the kind nodes' own containerd instead (deploy/ensure-images.sh).
exec "$(dirname "$0")/../../deploy/ensure-images.sh" "$CLUSTER" "${IMAGES[@]}"
