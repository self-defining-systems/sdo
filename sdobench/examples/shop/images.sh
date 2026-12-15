#!/usr/bin/env bash
# Build the shop image (sdobench/shop:<content hash>) and load it into the kind cluster (idempotent).
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
exec "$HERE/../../deploy/build.sh"
