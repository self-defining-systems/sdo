#!/usr/bin/env bash
# Make sure every schedulable kind node holds every Train Ticket image (idempotent). Nodes that
# already have an image are left alone; otherwise the image is pulled once on the host and loaded
# with kind, so the nodes never pull from the registry themselves (49 images x N nodes would hit
# pull rate limits). When docker cannot pull it or kind cannot load it (a shared host's docker), the
# node pulls it itself with crictl. The control-plane node takes no app pods and is skipped.
set -euo pipefail
cd "$(dirname "$0")"
CLUSTER="${KIND_CLUSTER:-sdobench}"
mapfile -t IMAGES < <(grep -ho 'image: *[^ ]*' manifests/*.yaml | awk '{print $2}' | tr -d "\"'" | sort -u)
[ "${#IMAGES[@]}" -gt 0 ] || { echo "train-ticket: no 'image:' line in $PWD/manifests/*.yaml" >&2; exit 1; }
exec ../../deploy/ensure-images.sh "$CLUSTER" "${IMAGES[@]}"
