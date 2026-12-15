#!/usr/bin/env bash
# Removes the shop's namespace $NAMESPACE.
set -euo pipefail
NS=${NAMESPACE:?NAMESPACE is required}
HERE=$(cd "$(dirname "$0")" && pwd)
exec "$HERE/../../deploy/down.sh" "$NS"
